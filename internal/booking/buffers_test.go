package booking_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/booking"
)

// setBuffers gives an event type its buffers, in minutes.
func setBuffers(t *testing.T, database *sql.DB, etID string, before, after int) {
	t.Helper()
	if _, err := database.Exec(
		`UPDATE event_types SET buffer_before_minutes = ?, buffer_after_minutes = ? WHERE id = ?`,
		before, after, etID); err != nil {
		t.Fatalf("set buffers: %v", err)
	}
}

// attendee is the person a test booking is for.
func attendee(email string) booking.Attendee {
	return booking.Attendee{Name: "Guest", Email: email, IANATimezone: "UTC"}
}

// create books one 30-minute slot at h:m for hosts and returns the outcome.
func create(svc *booking.Service, etID string, hosts []string, h, m int, email string) (*booking.Booking, error) {
	return svc.Create(context.Background(), booking.CreateParams{
		EventTypeID: etID, HostIDs: hosts,
		StartAt: slot(h, m), EndAt: slot(h, m).Add(30 * time.Minute), Organizer: attendee(email),
	})
}

// The slots page widens every busy interval by the event type's buffers, before the
// booking's start and after its end. Commit time has to reach the same answer in both
// directions, or a stale page or a direct API call books a start the page hides.
func TestCreate_enforcesBuffersAgainstExistingBookings(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after int
		h, m          int
		wantErr       error
	}{
		// The existing booking is 10:00-10:30.
		{"no buffers, back to back after", 0, 0, 10, 30, nil},
		{"no buffers, back to back before", 0, 0, 9, 30, nil},
		{"inside the after buffer", 0, 30, 10, 30, booking.ErrDoubleBooked},
		{"last start inside the after buffer", 0, 30, 10, 59, booking.ErrDoubleBooked},
		{"exactly at the end of the after buffer", 0, 30, 11, 0, nil},
		{"the after buffer does not reach backwards", 0, 30, 9, 30, nil},
		{"inside the before buffer", 30, 0, 9, 30, booking.ErrDoubleBooked},
		{"exactly clear of the before buffer", 30, 0, 9, 0, nil},
		{"the before buffer does not reach forwards", 30, 0, 10, 30, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := newTestDB(t)
			svc := booking.New(database)
			host := seedHost(t, database)
			etID := seedEventType(t, database, host)
			setBuffers(t, database, etID, tc.before, tc.after)
			if _, err := create(svc, etID, []string{host}, 10, 0, "a@example.com"); err != nil {
				t.Fatalf("first booking: %v", err)
			}
			if _, err := create(svc, etID, []string{host}, tc.h, tc.m, "b@example.com"); !errors.Is(err, tc.wantErr) {
				t.Errorf("booking at %02d:%02d: %v; want %v", tc.h, tc.m, err, tc.wantErr)
			}
		})
	}
}

// The buffers that count are those of the event type being booked, whatever the existing
// booking was for: that is the one set of buffers the slots page applies.
func TestCreate_usesTheBuffersOfTheEventTypeBeingBooked(t *testing.T) {
	database := newTestDB(t)
	svc := booking.New(database)
	host := seedHost(t, database)
	buffered, plain := seedEventType(t, database, host), seedEventType(t, database, host)
	setBuffers(t, database, buffered, 0, 30)

	if _, err := create(svc, plain, []string{host}, 10, 0, "a@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := create(svc, buffered, []string{host}, 10, 30, "b@example.com"); !errors.Is(err, booking.ErrDoubleBooked) {
		t.Errorf("buffered type right after another type's booking: %v; want ErrDoubleBooked", err)
	}
	if _, err := create(svc, buffered, []string{host}, 14, 0, "c@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := create(svc, plain, []string{host}, 14, 30, "d@example.com"); err != nil {
		t.Errorf("unbuffered type right after a buffered booking: %v; want it accepted", err)
	}
}

// Every seat is checked with the buffers: a rotation pick skips a host inside one, a fixed
// host blocks, a collective blocks on any host, and an optional host is left off.
func TestCreate_buffersApplyToEverySeat(t *testing.T) {
	database := newTestDB(t)
	svc := booking.New(database)
	ctx := context.Background()
	a, b, c := seedHost(t, database), seedHost(t, database), seedHost(t, database)
	etID := seedEventType(t, database, a)
	setBuffers(t, database, etID, 0, 30)
	if _, err := create(svc, etID, []string{a}, 10, 0, "a@example.com"); err != nil {
		t.Fatal(err)
	}
	at := func(p booking.CreateParams) booking.CreateParams {
		p.EventTypeID, p.StartAt, p.EndAt = etID, slot(10, 30), slot(11, 0)
		p.Organizer = attendee("b@example.com")
		return p
	}

	if _, err := svc.Create(ctx, at(booking.CreateParams{HostIDs: []string{b, a}, RoutingMode: "collective"})); !errors.Is(err, booking.ErrDoubleBooked) {
		t.Errorf("collective with one host inside the buffer: %v", err)
	}
	if _, err := svc.Create(ctx, at(booking.CreateParams{HostIDs: []string{b}, RequiredHosts: []string{a}, RoutingMode: "round_robin"})); !errors.Is(err, booking.ErrDoubleBooked) {
		t.Errorf("round robin with its fixed host inside the buffer: %v", err)
	}
	got, err := svc.Create(ctx, at(booking.CreateParams{HostIDs: []string{a, b}, RoutingMode: "round_robin", RRStrategy: "priority"}))
	if err != nil || got.HostID != b {
		t.Fatalf("round robin picked %v (%v); want the host outside the buffer", got, err)
	}
	got, err = svc.Create(ctx, at(booking.CreateParams{HostIDs: []string{c}, OptionalHosts: []string{a}}))
	if err != nil {
		t.Fatalf("booking with an optional host inside the buffer: %v", err)
	}
	var seats int
	if err := database.QueryRow(`SELECT COUNT(*) FROM booking_hosts WHERE booking_id = ?`, got.ID).Scan(&seats); err != nil || seats != 1 {
		t.Errorf("seats = %d (%v); want 1, the optional host left off", seats, err)
	}
}

func TestRescheduleAndReassign_enforceBuffers(t *testing.T) {
	database := newTestDB(t)
	svc := booking.New(database)
	ctx := context.Background()
	host, other := seedHost(t, database), seedHost(t, database)
	etID := seedEventType(t, database, host)
	setBuffers(t, database, etID, 0, 30)
	must := func(b *booking.Booking, err error) *booking.Booking {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	must(create(svc, etID, []string{host}, 10, 0, "a@example.com"))
	moving := must(create(svc, etID, []string{host}, 14, 0, "b@example.com"))

	if _, err := svc.Reschedule(ctx, moving.ID, slot(10, 30), slot(11, 0), ""); !errors.Is(err, booking.ErrDoubleBooked) {
		t.Errorf("reschedule into the buffer: %v; want ErrDoubleBooked", err)
	}
	// Its own old time is not a conflict: a move of less than the buffer is fine.
	if _, err := svc.Reschedule(ctx, moving.ID, slot(14, 15), slot(14, 45), ""); err != nil {
		t.Errorf("reschedule within the booking's own buffer: %v", err)
	}
	if _, err := svc.Reschedule(ctx, moving.ID, slot(11, 0), slot(11, 30), ""); err != nil {
		t.Errorf("reschedule to the end of the buffer: %v", err)
	}

	near := must(create(svc, etID, []string{other}, 10, 30, "c@example.com"))
	if _, err := svc.ReassignHost(ctx, near.ID, host); !errors.Is(err, booking.ErrDoubleBooked) {
		t.Errorf("reassign to a host inside the buffer: %v; want ErrDoubleBooked", err)
	}
	far := must(create(svc, etID, []string{other}, 16, 0, "d@example.com"))
	if _, err := svc.ReassignHost(ctx, far.ID, host); err != nil {
		t.Errorf("reassign to a host clear of the buffer: %v", err)
	}
}

// A negative buffer stored before the API refused them must not shrink the span checked,
// which let two bookings of one host overlap.
func TestCreate_aStoredNegativeBufferCountsAsNone(t *testing.T) {
	database := newTestDB(t)
	svc := booking.New(database)
	host := seedHost(t, database)
	etID := seedEventType(t, database, host)
	setBuffers(t, database, etID, -30, -30)
	if _, err := create(svc, etID, []string{host}, 10, 0, "a@example.com"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []int{0, 15} {
		if _, err := create(svc, etID, []string{host}, 10, m, "b@example.com"); !errors.Is(err, booking.ErrDoubleBooked) {
			t.Errorf("overlapping booking at 10:%02d: %v; want ErrDoubleBooked", m, err)
		}
	}
	if _, err := create(svc, etID, []string{host}, 10, 30, "c@example.com"); err != nil {
		t.Errorf("back to back booking: %v", err)
	}
}
