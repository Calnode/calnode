package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func locationBody(locType, locValue string) string {
	b, _ := json.Marshal(map[string]string{"location_type": locType, "location_value": locValue})
	return string(b)
}

// The "[random]" placeholder gives every booking its own room, so it is only allowed
// where it can mean that: a generic video link, in the URL path.
func TestPatchEventType_roomPlaceholderAccepted(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)

	for _, tc := range []struct{ name, locType, value string }{
		{"jitsi style, link", "link", "https://meet.jit.si/consult-[random]"},
		{"whole path segment", "link", "https://meet.jit.si/[random]"},
		{"custom_video", "custom_video", "https://meet.example.com/rooms/[random]/join"},
		{"a fixed URL still works", "link", "https://meet.jit.si/my-personal-room"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := patchET(t, h, apiKey, slug, locationBody(tc.locType, tc.value))
			if code != http.StatusOK {
				t.Fatalf("%s %q: %d - %v; want 200", tc.locType, tc.value, code, body)
			}
			// The template is stored as written; it is resolved per booking, not here.
			if got := body["location_value"]; got != tc.value {
				t.Errorf("location_value = %v; want it stored verbatim (%q)", got, tc.value)
			}
		})
	}
}

func TestPatchEventType_roomPlaceholderRejected(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)

	for _, tc := range []struct{ name, locType, value string }{
		// The placeholder must never reach the host: a generated host name would hand the
		// booking to a domain the owner did not choose.
		{"in the host", "link", "https://[random].example.com/room"},
		{"as the whole host", "link", "https://[random]/room"},
		{"in a subdomain label", "link", "https://room-[random].jit.si/x"},
		{"in userinfo", "link", "https://[random]@meet.jit.si/room"},
		{"in the query", "link", "https://meet.jit.si/room?id=[random]"},
		{"in the fragment", "link", "https://meet.jit.si/room#[random]"},
		{"no path at all", "link", "https://meet.jit.si[random]"},
		{"plain http", "link", "http://meet.jit.si/[random]"},
		// These mint their own rooms; a placeholder there is meaningless.
		{"zoom", "zoom", "https://acme.zoom.us/j/[random]"},
		{"google meet", "google_meet", "https://meet.google.com/[random]"},
		{"teams", "teams", "https://teams.microsoft.com/l/meetup-join/[random]"},
		{"livekit", "livekit", "https://example.com/[random]"},
		{"in person", "in_person", "Room [random]"},
		{"phone", "phone", "+49 [random]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code, body := patchET(t, h, apiKey, slug, locationBody(tc.locType, tc.value)); code != http.StatusBadRequest {
				t.Errorf("%s %q: %d - %v; want 400", tc.locType, tc.value, code, body)
			}
		})
	}
}

// End to end through the public booking endpoint: each booking of an event type whose
// video link carries [random] gets its own room, and the stored location is the
// concrete URL, never the template.
func TestCreateBooking_roomPlaceholderGivesEachBookingItsOwnRoom(t *testing.T) {
	h, db, key, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, key)

	const template = "https://meet.jit.si/consult-[random]"
	if code, body := patchET(t, h, key, slug, locationBody("link", template)); code != http.StatusOK {
		t.Fatalf("save the template: %d - %v", code, body)
	}

	book := func(startAt, email string) string {
		t.Helper()
		reqBody := `{"event_type_slug":"` + slug + `","start_at":"` + startAt + `","name":"Test","email":"` + email + `"}`
		rec := httptest.NewRecorder()
		h.CreateBooking(rec, httptest.NewRequest(http.MethodPost, "/v1/bookings", strings.NewReader(reqBody)))
		if rec.Code != http.StatusCreated {
			t.Fatalf("book %s: %d %s", startAt, rec.Code, rec.Body)
		}
		var resp struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ID == "" {
			t.Fatalf("no booking id in %s", rec.Body)
		}
		var stored string
		if err := db.QueryRow(`SELECT location_value FROM bookings WHERE id = ?`, resp.ID).Scan(&stored); err != nil {
			t.Fatalf("read stored location: %v", err)
		}
		return stored
	}

	first := book("2026-06-15T09:00:00Z", "a@example.com")
	second := book("2026-06-15T11:00:00Z", "b@example.com")

	re := regexp.MustCompile(`^https://meet\.jit\.si/consult-[0-9a-f]{16}$`)
	for _, got := range []string{first, second} {
		if !re.MatchString(got) {
			t.Errorf("stored location %q; want https://meet.jit.si/consult-<16 hex chars>", got)
		}
	}
	if first == second {
		t.Errorf("both bookings share one room: %q", first)
	}

	// The event type itself still holds the template, so the next booking gets a new room.
	var et string
	if err := db.QueryRow(`SELECT location_value FROM event_types WHERE slug = ?`, slug).Scan(&et); err != nil {
		t.Fatal(err)
	}
	if et != template {
		t.Errorf("event type location_value = %q; want the template %q", et, template)
	}
}
