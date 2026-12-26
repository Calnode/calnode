package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/webhook"
	"github.com/calnode/calnode/internal/worker"
)

// deletingProvider is inviteProvider that records the events it is asked to delete, as
// "user calendar event", and fails the first len(errs) of those calls.
type deletingProvider struct {
	*inviteProvider
	mu   sync.Mutex
	errs []error
	seen []string
}

func (p *deletingProvider) CancelEvent(_ context.Context, userID, calendarID, eventID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, userID+" "+calendarID+" "+eventID)
	if len(p.errs) > 0 {
		err := p.errs[0]
		p.errs = p.errs[1:]
		return err
	}
	return nil
}

func (p *deletingProvider) deletions() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

// newReassignFixture has one booking, "evt-1" on the calendar of the host it returns, and
// a second host to give it to.
func newReassignFixture(t *testing.T, errs ...error) (f *inviteFixture, p *deletingProvider, bookingID, hostID string) {
	t.Helper()
	f = newInviteFixture(t, false)
	p = &deletingProvider{inviteProvider: f.cal, errs: errs}
	svc := calendar.NewService(f.h.db)
	svc.Register(p)
	f.h.SetCalendar(svc)
	if err := f.h.db.QueryRow(`SELECT id FROM users`).Scan(&hostID); err != nil {
		t.Fatal(err)
	}
	if rec := f.createEventType(t, "intro", "calendar"); rec.Code != http.StatusCreated {
		t.Fatalf("create event type: %d: %s", rec.Code, rec.Body.String())
	}
	bookingID, _ = f.book(t, "intro")
	for _, q := range []string{
		`INSERT INTO users (id, email, name, iana_timezone) VALUES ('host-2', 'second@host.example', 'Second Host', 'UTC')`,
		`INSERT INTO calendar_connections (id, user_id, provider, access_token_enc, calendar_id, check_conflicts, is_destination, created_at)
		 VALUES ('conn-2', 'host-2', 'google', 'e', 'primary', 1, 1, '2026-01-01T00:00:00Z')`,
	} {
		if _, err := f.h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return f, p, bookingID, hostID
}

// pollJobs runs the jobs of one type once, as the worker would once they are due.
func (f *inviteFixture) pollJobs(t *testing.T, typ string, fn func(context.Context, string) error) {
	t.Helper()
	if _, err := f.h.db.Exec(`UPDATE jobs SET run_at = CASE WHEN type = ? THEN '2020-01-01T00:00:00Z' ELSE '2999-01-01T00:00:00Z' END
		WHERE status = 'pending'`, typ); err != nil {
		t.Fatal(err)
	}
	whs, err := webhook.New(f.h.db, "")
	if err != nil {
		t.Fatal(err)
	}
	w := worker.New(f.h.db, whs, slog.Default())
	w.RegisterHandler(typ, fn)
	w.Poll(t.Context())
}

// The old host's calendar can be out of reach when the booking is reassigned. The event is
// still deleted later: after the move nothing else knows of it.
func TestReassign_oldEventIsDeletedOnALaterAttempt(t *testing.T) {
	f, p, id, hostID := newReassignFixture(t, errors.New("503"), errors.New("503"))
	if rec := f.reassign(t, id, "host-2"); rec.Code != http.StatusOK {
		t.Fatalf("reassign: %d: %s", rec.Code, rec.Body.String())
	}
	f.waitFor(t, "second@host.example", 1)

	for range 4 {
		f.pollJobs(t, "calendar.delete", f.h.JobDeleteCalendarEvent)
	}
	want := hostID + " primary evt-1"
	if got := strings.Join(p.deletions(), ", "); got != want+", "+want+", "+want {
		t.Errorf("deletions = %q, want three attempts for %q", got, want)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM jobs WHERE type = 'calendar.delete' AND status = 'done'`); n != 1 {
		t.Errorf("%d finished deletion jobs, want 1", n)
	}
}

// An event no single account holds cannot be deleted by any retry (see the reconciler).
func TestReassign_unreachableOldEventIsNotRetried(t *testing.T) {
	f, p, id, _ := newReassignFixture(t, unreachable{}, unreachable{})
	if rec := f.reassign(t, id, "host-2"); rec.Code != http.StatusOK {
		t.Fatalf("reassign: %d: %s", rec.Code, rec.Body.String())
	}
	for range 2 {
		f.pollJobs(t, "calendar.delete", f.h.JobDeleteCalendarEvent)
	}
	if got := p.deletions(); len(got) != 1 {
		t.Errorf("%d attempts, want 1", len(got))
	}
}

// Reassigning a booking to the host it already has moves nothing, so the event stays and
// nobody is written to.
func TestReassign_toTheSameHostDoesNothing(t *testing.T) {
	f, p, id, hostID := newReassignFixture(t)
	f.waitFor(t, inviteHostEmail, 1)
	before := len(f.mail.recipients())
	if rec := f.reassign(t, id, hostID); rec.Code != http.StatusOK {
		t.Fatalf("reassign: %d: %s", rec.Code, rec.Body.String())
	}
	time.Sleep(500 * time.Millisecond) // nothing marks the end of doing nothing
	f.pollJobs(t, "calendar.delete", f.h.JobDeleteCalendarEvent)

	if n := len(f.cal.events()); n != 1 {
		t.Errorf("%d events created, want only the first", n)
	}
	if got := p.deletions(); len(got) != 0 {
		t.Errorf("deleted %v, want nothing", got)
	}
	if n := len(f.mail.recipients()); n != before {
		t.Errorf("%d more emails, want none", n-before)
	}
}
