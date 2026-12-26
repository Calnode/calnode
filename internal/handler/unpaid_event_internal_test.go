package handler

import (
	"testing"
	"time"
)

// seedUnpaid puts a booking that waits for its payment in the fixture's database, for the host
// it set up, and returns the id of that host.
func seedUnpaid(t *testing.T, f *inviteFixture) (hostID string) {
	t.Helper()
	if err := f.h.db.QueryRow(`SELECT id FROM users`).Scan(&hostID); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO event_types (id, user_id, slug, name, duration_minutes, location_type) VALUES ('et-1', ?, 'paid', 'Paid', 30, 'in_person')`, []any{hostID}},
		{`INSERT INTO bookings (id, event_type_id, host_id, start_at, end_at, status, payment_status, created_at)
		  VALUES ('bk-1', 'et-1', ?, ?, ?, 'confirmed', 'pending', ?)`,
			[]any{hostID, start.Format(time.RFC3339), start.Add(30 * time.Minute).Format(time.RFC3339),
				time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339)}},
		{`INSERT INTO booking_hosts (id, booking_id, user_id, is_primary) VALUES ('bh-1', 'bk-1', ?, 1)`, []any{hostID}},
		{`INSERT INTO booking_attendees (id, booking_id, name, email, iana_timezone, is_organizer)
		  VALUES ('at-1', 'bk-1', 'Guest', 'guest@booker.example', 'UTC', 1)`, nil},
	} {
		if _, err := f.h.db.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q.sql)
		}
	}
	return hostID
}

// The event invites the booker, so a booking nobody has paid for must not get one from the
// reconciler. Once it is paid, the confirmation creates it, and the reconciler leaves it the same
// five minutes for that as it does a free booking.
func TestReconcileCreations_unpaidBookingGetsNoEvent(t *testing.T) {
	f := newInviteFixture(t, false)
	seedUnpaid(t, f)

	f.h.reconcileCalendar()
	if n := len(f.cal.events()); n != 0 {
		t.Fatalf("%d calendar events for a booking that is not paid, want none", n)
	}

	// Paid just now: updated_at moves with every change (migration 00075).
	if _, err := f.h.db.Exec(`UPDATE bookings SET payment_status = 'paid' WHERE id = 'bk-1'`); err != nil {
		t.Fatal(err)
	}
	f.h.reconcileCalendar()
	if n := len(f.cal.events()); n != 0 {
		t.Fatalf("%d calendar events while the confirmation is creating it, want none", n)
	}

	// Paid ten minutes ago, and the confirmation's own attempt failed.
	for _, q := range []string{
		`DROP TRIGGER bookings_touch_updated_at`,
		`UPDATE bookings SET updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-10 minutes')`,
	} {
		if _, err := f.h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	f.h.reconcileCalendar()
	if n := len(f.cal.events()); n != 1 {
		t.Errorf("%d calendar events for a paid booking without one, want 1", n)
	}
}

// A host who has the event already, from an earlier version that created it before the payment,
// keeps that one.
func TestDispatch_keepsTheEventAHostAlreadyHas(t *testing.T) {
	f := newInviteFixture(t, false)
	seedUnpaid(t, f)
	if _, err := f.h.db.Exec(`UPDATE booking_hosts SET external_event_id = 'evt-early', external_calendar_id = 'primary', external_provider = 'google'`); err != nil {
		t.Fatal(err)
	}

	f.h.confirmPaidBooking(t.Context(), "bk-1", "pi_1", 5000, "eur")
	f.waitFor(t, inviteBookerEmail, 1) // the confirmation goes out after the calendar

	if n := len(f.cal.events()); n != 0 {
		t.Errorf("the payment created %d more events, want none", n)
	}
	var eventID string
	if err := f.h.db.QueryRow(`SELECT external_event_id FROM booking_hosts`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	if eventID != "evt-early" {
		t.Errorf("event id = %q, want the first one", eventID)
	}
}
