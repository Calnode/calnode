package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/calendar"
)

// eventually waits for cond, which background side effects make true.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Errorf("%s: did not happen", what)
}

// newStallFixture has a confirmed booking of two hosts, each with an event, and short time
// limits for the calendar and for the emails.
func newStallFixture(t *testing.T) (*inviteFixture, *deletingProvider, *booking.Booking) {
	t.Helper()
	origCal, origMail := dispatchCalendarBudget, dispatchMailBudget
	dispatchCalendarBudget, dispatchMailBudget = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { dispatchCalendarBudget, dispatchMailBudget = origCal, origMail })

	f, p, id, hostID := newReassignFixture(t)
	seedLifecycleWebhook(t, f, hostID)
	if _, err := f.h.db.Exec(`INSERT INTO booking_hosts (id, booking_id, user_id, is_primary, external_event_id, external_calendar_id, external_provider)
		VALUES ('bh-2', ?, 'host-2', 0, 'evt-second', 'primary', 'google')`, id); err != nil {
		t.Fatal(err)
	}
	f.waitFor(t, inviteHostEmail, 1)
	b, err := f.h.bookingSvc.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return f, p, b
}

func (f *inviteFixture) webhookQueued(event string) func() bool {
	return func() bool {
		var n int
		_ = f.h.db.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries WHERE event = ?`, event).Scan(&n)
		return n == 1
	}
}

// A mail server that does not answer used to take the time of everything after the email.
func TestReschedule_stalledMailLosesNothingElse(t *testing.T) {
	f, _, b := newStallFixture(t)
	f.h.SetMailer(stallMailer{}, "https://book.team.example")
	newStart := b.StartAt.AddDate(0, 0, 1)
	moved, err := f.h.bookingSvc.Reschedule(t.Context(), b.ID, newStart, newStart.Add(30*time.Minute), "")
	if err != nil {
		t.Fatal(err)
	}
	go f.h.rescheduleSideEffects(*moved, b.EventTypeID, b.StartAt, b.EndAt)

	eventually(t, "booking.rescheduled", f.webhookQueued("booking.rescheduled"))
	eventually(t, "the reminder for the new time", func() bool {
		var n int
		_ = f.h.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE type = 'reminder.send' AND run_at = ?`,
			newStart.Add(-24*time.Hour).Format(time.RFC3339)).Scan(&n)
		return n == 1
	})
}

func TestCancel_stalledMailLosesNothingElse(t *testing.T) {
	f, p, b := newStallFixture(t)
	f.h.SetMailer(stallMailer{}, "https://book.team.example")
	if err := f.h.bookingSvc.CancelByID(t.Context(), b.ID, "changed plans"); err != nil {
		t.Fatal(err)
	}
	go f.h.cancelSideEffects(*b)

	eventually(t, "deleting both hosts' events", func() bool { return len(p.deletions()) == 2 })
	eventually(t, "booking.cancelled", f.webhookQueued("booking.cancelled"))
}

func TestReassign_stalledMailLosesNothingElse(t *testing.T) {
	f, _, b := newStallFixture(t)
	for _, q := range []string{
		`DELETE FROM booking_hosts WHERE id = 'bh-2'`,
		`UPDATE webhooks SET user_id = 'host-2'`, // a webhook hears of its owner's bookings
	} {
		if _, err := f.h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	f.h.SetMailer(stallMailer{}, "https://book.team.example")
	if rec := f.reassign(t, b.ID, "host-2"); rec.Code != http.StatusOK {
		t.Fatalf("reassign: %d: %s", rec.Code, rec.Body.String())
	}
	eventually(t, "booking.rescheduled", f.webhookQueued("booking.rescheduled"))
}

// stallProvider is a calendar server that does not answer.
type stallProvider struct{ *inviteProvider }

func (stallProvider) UpdateEvent(ctx context.Context, _, _, _ string, _, _ time.Time) error {
	<-ctx.Done()
	return ctx.Err()
}
func (stallProvider) CancelEvent(ctx context.Context, _, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// Nor may a calendar that does not answer take the time of the emails, or of the flag that has
// the reconciler repeat the move.
func TestReschedule_stalledCalendarStillEmails(t *testing.T) {
	f, _, b := newStallFixture(t)
	svc := calendar.NewService(f.h.db)
	svc.Register(stallProvider{f.cal})
	f.h.SetCalendar(svc)
	newStart := b.StartAt.AddDate(0, 0, 1)
	moved, err := f.h.bookingSvc.Reschedule(t.Context(), b.ID, newStart, newStart.Add(30*time.Minute), "")
	if err != nil {
		t.Fatal(err)
	}
	sent := len(f.mail.recipients())
	go f.h.rescheduleSideEffects(*moved, b.EventTypeID, b.StartAt, b.EndAt)

	eventually(t, "emails to the booker and the host", func() bool { return len(f.mail.recipients()) == sent+2 })
	eventually(t, "flagging both events", func() bool {
		var n int
		_ = f.h.db.QueryRow(`SELECT COUNT(*) FROM booking_hosts WHERE needs_sync = 1`).Scan(&n)
		return n == 2
	})
}

func TestCancel_stalledCalendarStillEmails(t *testing.T) {
	f, _, b := newStallFixture(t)
	svc := calendar.NewService(f.h.db)
	svc.Register(stallProvider{f.cal})
	f.h.SetCalendar(svc)
	if err := f.h.bookingSvc.CancelByID(t.Context(), b.ID, "changed plans"); err != nil {
		t.Fatal(err)
	}
	sent := len(f.mail.recipients())
	go f.h.cancelSideEffects(*b)
	eventually(t, "emails to the booker and both hosts", func() bool { return len(f.mail.recipients()) == sent+3 })
	eventually(t, "booking.cancelled", f.webhookQueued("booking.cancelled"))
}
