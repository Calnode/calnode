package handler

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
)

// timedProvider is a calendar that remembers when each event is. before runs once, inside the
// first create or update, before the calendar applies it: that is where a booking can move.
type timedProvider struct {
	*inviteProvider
	mu     sync.Mutex
	starts map[string]time.Time
	before func()
}

func (p *timedProvider) runBefore() {
	p.mu.Lock()
	fn := p.before
	p.before = nil
	p.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (p *timedProvider) CreateEvent(_ context.Context, _ string, params calendar.CreateEventParams) (string, string, string, error) {
	p.runBefore()
	p.mu.Lock()
	defer p.mu.Unlock()
	id := fmt.Sprintf("evt-%d", len(p.starts)+1)
	p.starts[id] = params.Start
	return id, "", "primary", nil
}

func (p *timedProvider) UpdateEvent(_ context.Context, _, _, eventID string, start, _ time.Time) error {
	p.runBefore()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.starts[eventID] = start
	return nil
}

// newTimedFixture has one booking with two hosts whose events are still to be created. move
// reschedules it by the given number of days from its first time, side effects included.
func newTimedFixture(t *testing.T) (f *inviteFixture, p *timedProvider, move func(days int)) {
	t.Helper()
	f = newInviteFixture(t, false)
	p = &timedProvider{inviteProvider: f.cal, starts: map[string]time.Time{}}
	svc := calendar.NewService(f.h.db)
	svc.Register(p)
	f.h.SetCalendar(svc)
	seedUnpaid(t, f)
	for _, q := range []string{
		`UPDATE bookings SET payment_status = 'none'`,
		`INSERT INTO users (id, email, name, iana_timezone) VALUES ('host-2', 'second@host.example', 'Second Host', 'UTC')`,
		`INSERT INTO calendar_connections (id, user_id, provider, access_token_enc, calendar_id, check_conflicts, is_destination, created_at)
		 VALUES ('conn-2', 'host-2', 'google', 'e', 'primary', 1, 1, '2026-01-01T00:00:00Z')`,
		`INSERT INTO booking_hosts (id, booking_id, user_id, is_primary) VALUES ('bh-2', 'bk-1', 'host-2', 0)`,
	} {
		if _, err := f.h.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	first, err := f.h.bookingSvc.Get(t.Context(), "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	f.ageBookings(t)
	return f, p, func(days int) {
		start := first.StartAt.AddDate(0, 0, days)
		b, err := f.h.bookingSvc.Reschedule(context.Background(), "bk-1", start, start.Add(30*time.Minute), "")
		if err != nil {
			t.Errorf("reschedule: %v", err)
			return
		}
		f.h.rescheduleSideEffects(*b, "et-1", first.StartAt, first.EndAt)
	}
}

// wantEventsAtBookingTime runs one sweep, which corrects what is flagged, and compares.
func wantEventsAtBookingTime(t *testing.T, f *inviteFixture, p *timedProvider) {
	t.Helper()
	f.h.reconcileCalendar()
	b, err := f.h.bookingSvc.Get(t.Context(), "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.starts) != 2 {
		t.Errorf("%d events, want one for each host", len(p.starts))
	}
	for id, start := range p.starts {
		if !start.Equal(b.StartAt) {
			t.Errorf("%s is at %s, the booking at %s", id, start, b.StartAt)
		}
	}
}

// A booking that moves while its events are being created: the move finds no event yet, so it is
// the creation that has to notice.
func TestCreateHostEvents_bookingMovesMeanwhile(t *testing.T) {
	f, p, move := newTimedFixture(t)
	b, err := f.h.bookingSvc.Get(t.Context(), "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	p.before = func() { move(1) }
	f.h.dispatchBookingConfirmation(b, bookingConfirmationInput{EventTypeName: "Paid", EventTypeSlug: "paid",
		LocationType: "in_person", OrganizerName: "Guest", OrganizerEmail: inviteBookerEmail, OrganizerTimezone: "UTC"})
	wantEventsAtBookingTime(t, f, p)
}

// The same for an event the reconciler creates.
func TestReconcileCreations_bookingMovesMeanwhile(t *testing.T) {
	f, p, move := newTimedFixture(t)
	p.before = func() { move(1) }
	f.h.reconcileCalendar()
	wantEventsAtBookingTime(t, f, p)
}

// Two moves at once: the calendar applies the first one last.
func TestMoveCalendarEvents_bookingMovesMeanwhile(t *testing.T) {
	f, p, move := newTimedFixture(t)
	f.h.reconcileCalendar() // creates the events
	p.before = func() { move(2) }
	move(1)
	wantEventsAtBookingTime(t, f, p)
}

// And a move while the reconciler repeats an earlier one.
func TestReconcileReschedules_bookingMovesMeanwhile(t *testing.T) {
	f, p, move := newTimedFixture(t)
	f.h.reconcileCalendar()
	move(1)
	if _, err := f.h.db.Exec(`UPDATE booking_hosts SET needs_sync = 1`); err != nil {
		t.Fatal(err)
	}
	p.before = func() { move(2) }
	f.h.reconcileCalendar()
	wantEventsAtBookingTime(t, f, p)
}
