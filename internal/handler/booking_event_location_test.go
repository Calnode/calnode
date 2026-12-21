package handler_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
)

// TestBookingHostEventLocation: the host's calendar event carries the event type's fixed
// video link or street address, so the host can join (or find the place) from the calendar.
func TestBookingHostEventLocation(t *testing.T) {
	for _, tc := range []struct {
		name, locType, value string
	}{
		{"video link", "link", "https://meet.example.com/room"},
		{"legacy custom video", "custom_video", "https://meet.example.com/room"},
		{"in person with address", "in_person", "Example Street 1, Example Town"},
		{"in person without address", "in_person", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, db, key, userID := setupWorkspaceWithDB(t)
			slug, _ := seedEventTypeHTTP(t, h, key)
			if _, err := db.Exec(`INSERT INTO calendar_connections (id,user_id,provider,access_token_enc,calendar_id,is_destination) VALUES ('conn',?,'google','test','primary',1)`, userID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE event_types SET location_type = ?, location_value = ? WHERE slug = ?`, tc.locType, tc.value, slug); err != nil {
				t.Fatal(err)
			}
			p := telephoneCalendar{events: make(chan calendar.CreateEventParams, 1)}
			svc := calendar.NewService(db)
			svc.Register(p)
			h.SetCalendar(svc)

			body := fmt.Sprintf(`{"event_type_slug":%q,"start_at":"2026-06-15T09:00:00Z","name":"Test","email":"test@example.com"}`, slug)
			rec := httptest.NewRecorder()
			h.CreateBooking(rec, httptest.NewRequest(http.MethodPost, "/v1/bookings", strings.NewReader(body)))
			if rec.Code != http.StatusCreated {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			select {
			case event := <-p.events:
				if event.Location != tc.value {
					t.Fatalf("calendar event location = %q, want %q", event.Location, tc.value)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("calendar event was not created")
			}
		})
	}
}
