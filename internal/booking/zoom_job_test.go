package booking_test

import (
	"context"
	"testing"

	"github.com/calnode/calnode/internal/booking"
)

// Every way to cancel a booking has the worker delete its Zoom meeting, and only if it has one.
func TestCancel_queuesTheDeletionOfTheZoomMeeting(t *testing.T) {
	ctx := context.Background()
	ways := map[string]func(*booking.Service, *booking.Booking) error{
		"by its host": func(s *booking.Service, b *booking.Booking) error { return s.Cancel(ctx, b.HostID, b.ID, "") },
		"by an admin": func(s *booking.Service, b *booking.Booking) error { return s.CancelByID(ctx, b.ID, "") },
		"by its link": func(s *booking.Service, b *booking.Booking) error {
			token, err := s.IssueManageToken(ctx, b.ID)
			if err != nil {
				return err
			}
			_, err = s.CancelByToken(ctx, token, "")
			return err
		},
	}
	for name, cancel := range ways {
		for _, meetingID := range []string{"83746522", ""} {
			t.Run(name+" "+meetingID, func(t *testing.T) {
				database := newTestDB(t)
				svc := booking.New(database)
				host := seedHost(t, database)
				b := createAt(t, svc, seedEventType(t, database, host), host, 9)
				if _, err := database.Exec(`UPDATE bookings SET zoom_meeting_id = ?`, meetingID); err != nil {
					t.Fatal(err)
				}
				if err := cancel(svc, b); err != nil {
					t.Fatal(err)
				}
				want := 0
				if meetingID != "" {
					want = 1
				}
				var jobs int
				if err := database.QueryRow(`SELECT COUNT(*) FROM jobs WHERE type = 'zoom.delete' AND json_extract(payload, '$.booking_id') = ?`,
					b.ID).Scan(&jobs); err != nil {
					t.Fatal(err)
				}
				if jobs != want {
					t.Errorf("%d deletion jobs, want %d", jobs, want)
				}
			})
		}
	}
}
