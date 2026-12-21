package booking_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/booking"
)

var hex16 = regexp.MustCompile(`^[0-9a-f]{16}$`)

func TestResolveRoomPlaceholder(t *testing.T) {
	t.Run("link gets a 16-hex token in place of the placeholder", func(t *testing.T) {
		got := booking.ResolveRoomPlaceholder("link", "https://meet.jit.si/consult-[random]")
		tok, ok := strings.CutPrefix(got, "https://meet.jit.si/consult-")
		if !ok || !hex16.MatchString(tok) {
			t.Fatalf("got %q; want https://meet.jit.si/consult-<16 hex chars>", got)
		}
	})

	t.Run("custom_video behaves like link", func(t *testing.T) {
		got := booking.ResolveRoomPlaceholder("custom_video", "https://meet.jit.si/[random]")
		if strings.Contains(got, booking.RoomPlaceholder) {
			t.Fatalf("placeholder left in %q", got)
		}
	})

	t.Run("every call yields a different token", func(t *testing.T) {
		seen := map[string]bool{}
		for range 200 {
			got := booking.ResolveRoomPlaceholder("link", "https://meet.jit.si/[random]")
			if seen[got] {
				t.Fatalf("duplicate room %q", got)
			}
			seen[got] = true
		}
	})

	t.Run("repeated placeholders in one URL share one token", func(t *testing.T) {
		got := booking.ResolveRoomPlaceholder("link", "https://x.example/[random]/[random]")
		parts := strings.Split(strings.TrimPrefix(got, "https://x.example/"), "/")
		if len(parts) != 2 || parts[0] != parts[1] || !hex16.MatchString(parts[0]) {
			t.Fatalf("got %q; want the same 16-hex token twice", got)
		}
	})

	t.Run("a URL without the placeholder is returned unchanged", func(t *testing.T) {
		const fixed = "https://meet.jit.si/my-personal-room"
		if got := booking.ResolveRoomPlaceholder("link", fixed); got != fixed {
			t.Fatalf("got %q; want %q", got, fixed)
		}
	})

	t.Run("location types that mint their own room are left alone", func(t *testing.T) {
		for _, lt := range []string{"zoom", "google_meet", "teams", "livekit", "phone", "in_person"} {
			const v = "https://example.com/[random]"
			if got := booking.ResolveRoomPlaceholder(lt, v); got != v {
				t.Errorf("%s: got %q; want it untouched", lt, got)
			}
		}
	})
}

// A booking stores the resolved URL, and rescheduling keeps it. The second half is the
// regression guard: nothing may re-derive the link from the event type later, or a
// reschedule would silently move the attendee to a different room than the one in the
// confirmation email they already hold.
func TestCreate_resolvesRoomPlaceholderOnceAndRescheduleKeepsIt(t *testing.T) {
	database := newTestDB(t)
	svc := booking.New(database)
	ctx := context.Background()
	hostID := seedHost(t, database)
	etID := seedEventType(t, database, hostID)

	create := func(hour int, email string) *booking.Booking {
		t.Helper()
		b, err := svc.Create(ctx, booking.CreateParams{
			EventTypeID:   etID,
			HostIDs:       []string{hostID},
			StartAt:       slot(hour, 0),
			EndAt:         slot(hour, 30),
			LocationType:  "link",
			LocationValue: "https://meet.jit.si/consult-[random]",
			Organizer:     booking.Attendee{Name: "A", Email: email, IANATimezone: "UTC"},
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		return b
	}

	first := create(9, "a@example.com")
	second := create(11, "b@example.com")

	for _, b := range []*booking.Booking{first, second} {
		if strings.Contains(b.LocationValue, booking.RoomPlaceholder) {
			t.Fatalf("returned booking still holds the placeholder: %q", b.LocationValue)
		}
		stored, err := svc.Get(ctx, b.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if stored.LocationValue != b.LocationValue {
			t.Errorf("stored %q != returned %q", stored.LocationValue, b.LocationValue)
		}
	}
	if first.LocationValue == second.LocationValue {
		t.Fatalf("two bookings share one room: %q", first.LocationValue)
	}

	moved, err := svc.Reschedule(ctx, first.ID, slot(14, 0), slot(14, 30), "")
	if err != nil {
		t.Fatalf("Reschedule: %v", err)
	}
	if moved.LocationValue != first.LocationValue {
		t.Errorf("reschedule changed the room: %q -> %q", first.LocationValue, moved.LocationValue)
	}
	stored, err := svc.Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("Get after reschedule: %v", err)
	}
	if stored.LocationValue != first.LocationValue {
		t.Errorf("stored room changed after reschedule: %q -> %q", first.LocationValue, stored.LocationValue)
	}
}

func TestCreate_fixedVideoLinkIsStoredUnchanged(t *testing.T) {
	database := newTestDB(t)
	svc := booking.New(database)
	hostID := seedHost(t, database)
	etID := seedEventType(t, database, hostID)

	const fixed = "https://meet.jit.si/my-personal-room"
	b, err := svc.Create(context.Background(), booking.CreateParams{
		EventTypeID:   etID,
		HostIDs:       []string{hostID},
		StartAt:       slot(9, 0),
		EndAt:         slot(9, 30),
		LocationType:  "link",
		LocationValue: fixed,
		Organizer:     booking.Attendee{Name: "A", Email: "a@example.com", IANATimezone: "UTC"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if b.LocationValue != fixed {
		t.Errorf("LocationValue = %q; want %q", b.LocationValue, fixed)
	}
}
