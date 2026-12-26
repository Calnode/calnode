package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// seedLifecycleWebhook subscribes the host to every event a moved booking could raise.
func seedLifecycleWebhook(t *testing.T, f *inviteFixture, hostID string) {
	t.Helper()
	if _, err := f.h.db.Exec(`INSERT INTO webhooks (id, user_id, url, events, secret_enc, is_active)
		VALUES ('wh-1', ?, 'https://hooks.example.com', '["booking.created","booking.rescheduled","booking.cancelled"]', 'x', 1)`, hostID); err != nil {
		t.Fatal(err)
	}
}

func (f *inviteFixture) count(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := f.h.db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// wantNothingSaid fails if anybody was told about bk-1.
func wantNothingSaid(t *testing.T, f *inviteFixture) {
	t.Helper()
	if got := f.mail.recipients(); len(got) != 0 {
		t.Errorf("emails went to %v, want none before the payment", got)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM webhook_deliveries`); n != 0 {
		t.Errorf("%d webhooks, want none before the payment", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM jobs WHERE type = 'reminder.send'`); n != 0 {
		t.Errorf("%d reminders queued, want none before the payment", n)
	}
}

// A booking that waits for its payment has not been confirmed to anybody. Moving it says
// nothing; the payment then sends the confirmation, for the time the booking has by then.
func TestReschedule_unpaidBookingTellsNobody(t *testing.T) {
	f := newInviteFixture(t, false)
	hostID := seedUnpaid(t, f)
	seedLifecycleWebhook(t, f, hostID)

	b, err := f.h.bookingSvc.Get(t.Context(), "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	newStart := b.StartAt.Add(24 * time.Hour)
	updated, err := f.h.bookingSvc.Reschedule(t.Context(), "bk-1", newStart, newStart.Add(30*time.Minute), "")
	if err != nil {
		t.Fatal(err)
	}
	f.h.rescheduleSideEffects(*updated, "et-1", b.StartAt, b.EndAt)
	wantNothingSaid(t, f)

	f.h.confirmPaidBooking(t.Context(), "bk-1", "pi_1", 5000, "eur")
	msg := f.waitFor(t, inviteBookerEmail, 1)
	if ics := icsOf(msg); ics != "" && !strings.Contains(ics, newStart.Format("20060102T150405")) {
		t.Errorf("the confirmation is not for the new time:\n%s", ics)
	}
	if ev := f.cal.events(); len(ev) != 1 || !ev[0].Start.Equal(newStart) {
		t.Errorf("calendar events = %+v, want one at %s", ev, newStart)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM webhook_deliveries WHERE event = 'booking.created'`); n != 1 {
		t.Errorf("booking.created sent %d times after the payment, want once", n)
	}
}

// The same for giving it to another host.
func TestReassign_unpaidBookingTellsNobody(t *testing.T) {
	f := newInviteFixture(t, false)
	seedUnpaid(t, f)
	for _, q := range []string{
		`INSERT INTO users (id, email, name, iana_timezone) VALUES ('host-2', 'second@host.example', 'Second Host', 'UTC')`,
		`INSERT INTO calendar_connections (id, user_id, provider, access_token_enc, calendar_id, check_conflicts, is_destination, created_at)
		 VALUES ('conn-2', 'host-2', 'google', 'e', 'primary', 1, 1, '2026-01-01T00:00:00Z')`,
	} {
		if _, err := f.h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	seedLifecycleWebhook(t, f, "host-2") // a webhook hears of its owner's bookings
	if rec := f.reassign(t, "bk-1", "host-2"); rec.Code != http.StatusOK {
		t.Fatalf("reassign: %d: %s", rec.Code, rec.Body.String())
	}
	// The side effects run in the background, and nothing marks the end of doing nothing.
	time.Sleep(500 * time.Millisecond)
	wantNothingSaid(t, f)
	if n := len(f.cal.events()); n != 0 {
		t.Errorf("%d calendar events before the payment, want none", n)
	}

	f.h.confirmPaidBooking(t.Context(), "bk-1", "pi_1", 5000, "eur")
	f.waitFor(t, "second@host.example", 1)
	if n := len(f.cal.events()); n != 1 {
		t.Errorf("%d calendar events after the payment, want 1", n)
	}
}

func (f *inviteFixture) reassign(t *testing.T, bookingID, hostID string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("id", bookingID)
		f.h.ReassignBooking(w, r)
	}, http.MethodPost, "/v1/bookings/"+bookingID+"/reassign", `{"host_id":"`+hostID+`"}`)
}
