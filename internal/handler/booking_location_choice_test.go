package handler_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
)

// TestBookingLocationChoice covers the explicit video / phone choice on an online event
// type with allow_phone_call (#263). "phone" with a missing or invalid number is refused,
// never downgraded to a Meet; "video" never fails, even with a stray number; "phone" where
// no phone call is offered is refused; an unknown value is refused. A Google calendar that
// could mint a Meet link is connected on purpose, so a silent fallback to video shows up.
func TestBookingLocationChoice(t *testing.T) {
	const meet = "google_meet"
	for _, tc := range []struct {
		name, choice, phone string
		allowPhone          bool
		status              int
		// want is the stored booking location: "tel:..." for a phone call, "" for the Meet.
		want string
	}{
		{"phone", "phone", "+48 600 100 200", true, http.StatusCreated, "tel:+48 600 100 200"},
		{"phone, missing number", "phone", "", true, http.StatusBadRequest, ""},
		{"phone, blank number", "phone", "   ", true, http.StatusBadRequest, ""},
		{"phone, invalid number", "phone", "call me", true, http.StatusBadRequest, ""},
		{"phone, too long", "phone", "+48 " + strings.Repeat("1", 40), true, http.StatusBadRequest, ""},
		{"video", "video", "", true, http.StatusCreated, ""},
		{"video, stray number dropped", "video", "+48 600 100 200", true, http.StatusCreated, ""},
		{"unknown value", "carrier pigeon", "+48 600 100 200", true, http.StatusBadRequest, ""},
		{"phone, phone call not offered", "phone", "+48 600 100 200", false, http.StatusBadRequest, ""},
		{"video, phone call not offered", "video", "", false, http.StatusCreated, ""},
		// No location_choice: today's inference, unchanged.
		{"legacy, number", "", "+48 600 100 200", true, http.StatusCreated, "tel:+48 600 100 200"},
		{"legacy, no number", "", "", true, http.StatusCreated, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, db, key, userID := setupWorkspaceWithDB(t)
			slug, _ := seedEventTypeHTTP(t, h, key)
			if _, err := db.Exec(`INSERT INTO calendar_connections (id,user_id,provider,access_token_enc,calendar_id,is_destination) VALUES ('conn',?,'google','test','primary',1)`, userID); err != nil {
				t.Fatal(err)
			}
			// Straight in the database, as in TestBookingTelephoneChoice: the API would also
			// want a registered calendar provider before it accepts a Meet location.
			if _, err := db.Exec(`UPDATE event_types SET location_type = ?, allow_phone_call = ? WHERE slug = ?`, meet, tc.allowPhone, slug); err != nil {
				t.Fatal(err)
			}
			p := telephoneCalendar{events: make(chan calendar.CreateEventParams, 1)}
			svc := calendar.NewService(db)
			svc.Register(p)
			h.SetCalendar(svc)

			body := fmt.Sprintf(`{"event_type_slug":%q,"start_at":"2026-06-15T09:00:00Z","name":"Test","email":"test@example.com","phone":%q,"location_choice":%q}`, slug, tc.phone, tc.choice)
			rec := httptest.NewRecorder()
			h.CreateBooking(rec, httptest.NewRequest(http.MethodPost, "/v1/bookings", strings.NewReader(body)))
			if rec.Code != tc.status {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if tc.status != http.StatusCreated {
				var count int
				if err := db.QueryRow(`SELECT COUNT(*) FROM bookings`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Fatal("a refused request created a booking")
				}
				return
			}

			var response struct {
				ID           string `json:"id"`
				LocationType string `json:"location_type"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			wantType := meet
			if tc.want != "" {
				wantType = "phone"
			}
			var locType, locValue string
			if err := db.QueryRow(`SELECT location_type, COALESCE(location_value,'') FROM bookings WHERE id = ?`, response.ID).Scan(&locType, &locValue); err != nil {
				t.Fatal(err)
			}
			if response.LocationType != wantType || locType != wantType || locValue != tc.want {
				t.Fatalf("booking location: response %q, stored %q %q; want %q %q", response.LocationType, locType, locValue, wantType, tc.want)
			}
			select {
			case event := <-p.events:
				if event.AddMeet != (tc.want == "") || event.Location != tc.want {
					t.Fatalf("calendar AddMeet=%v location=%q; want Meet=%v location %q", event.AddMeet, event.Location, tc.want == "", tc.want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("calendar event was not created")
			}
		})
	}
}

// TestBookingLocationChoice_phoneOutboundIgnoresIt: the "we'll call you" type is always a
// phone call and always needs the number, so location_choice changes nothing there, not
// even an unknown value.
func TestBookingLocationChoice_phoneOutboundIgnoresIt(t *testing.T) {
	for _, tc := range []struct {
		choice, phone string
		status        int
	}{
		{"video", "+48 600 100 200", http.StatusCreated},
		{"carrier pigeon", "+48 600 100 200", http.StatusCreated},
		{"video", "", http.StatusBadRequest},
	} {
		t.Run(tc.choice+"/"+tc.phone, func(t *testing.T) {
			h, db, key, _ := setupWorkspaceWithDB(t)
			slug, _ := seedEventTypeHTTP(t, h, key)
			if code, out := patchET(t, h, key, slug, `{"location_type":"phone_outbound"}`); code != http.StatusOK {
				t.Fatalf("set phone_outbound: %d %v", code, out)
			}
			body := fmt.Sprintf(`{"event_type_slug":%q,"start_at":"2026-06-15T09:00:00Z","name":"Test","email":"test@example.com","phone":%q,"location_choice":%q}`, slug, tc.phone, tc.choice)
			rec := httptest.NewRecorder()
			h.CreateBooking(rec, httptest.NewRequest(http.MethodPost, "/v1/bookings", strings.NewReader(body)))
			if rec.Code != tc.status {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if tc.status != http.StatusCreated {
				return
			}
			var locType, locValue string
			if err := db.QueryRow(`SELECT location_type, location_value FROM bookings`).Scan(&locType, &locValue); err != nil {
				t.Fatal(err)
			}
			if locType != "phone" || locValue != "tel:"+tc.phone {
				t.Fatalf("stored %q %q; want phone tel:%s", locType, locValue, tc.phone)
			}
		})
	}
}

// TestBookPage_locationChoice: the booking page offers the explicit choice on an
// allow_phone_call type, with video picked and the number field off until phone is chosen.
func TestBookPage_locationChoice(t *testing.T) {
	h, db, key, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, key)
	if _, err := db.Exec(`UPDATE event_types SET location_type = 'google_meet', allow_phone_call = 1 WHERE slug = ?`, slug); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/book/"+slug, nil)
	req.SetPathValue("slug", slug)
	rec := httptest.NewRecorder()
	h.BookPage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("BookPage: %d", rec.Code)
	}
	page := rec.Body.String()
	for _, want := range []string{
		`name="location_choice" type="radio" value="video" checked`,
		`name="location_choice" type="radio" value="phone"`,
		`id="f-phone-field"`,
		`location_choice: locationChoice()`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("booking page is missing %q", want)
		}
	}
	if !strings.Contains(page, `autocomplete="tel" disabled>`) {
		t.Error("the number field should start disabled, so video sends no number")
	}
}

// TestBookingLocationChoice_onlineLocations: the phone choice is offered on every online
// location, fixed video links included, and nowhere else.
func TestBookingLocationChoice_onlineLocations(t *testing.T) {
	const room = "https://meet.example.com/room"
	const phone = "+48 600 100 200"
	for _, tc := range []struct {
		locType string
		offered bool
	}{
		{"google_meet", true}, {"teams", true}, {"zoom", true}, {"livekit", true},
		{"link", true}, {"custom_video", true},
		{"in_person", false}, {"phone", false},
	} {
		for _, choice := range []string{"phone", "video"} {
			t.Run(tc.locType+"/"+choice, func(t *testing.T) {
				h, db, key, _ := setupWorkspaceWithDB(t)
				slug, _ := seedEventTypeHTTP(t, h, key)
				if _, err := db.Exec(`UPDATE event_types SET location_type = ?, location_value = ?, allow_phone_call = 1 WHERE slug = ?`, tc.locType, room, slug); err != nil {
					t.Fatal(err)
				}

				req := httptest.NewRequest(http.MethodGet, "/v1/event-types/"+slug+"/public", nil)
				req.SetPathValue("slug", slug)
				rec := httptest.NewRecorder()
				h.PublicEventType(rec, req)
				var public struct {
					AllowPhoneCall bool `json:"allow_phone_call"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &public); err != nil {
					t.Fatal(err)
				}
				if public.AllowPhoneCall != tc.offered {
					t.Fatalf("public allow_phone_call = %v, want %v", public.AllowPhoneCall, tc.offered)
				}

				number := ""
				if choice == "phone" {
					number = phone
				}
				body := fmt.Sprintf(`{"event_type_slug":%q,"start_at":"2026-06-15T09:00:00Z","name":"Test","email":"test@example.com","phone":%q,"location_choice":%q}`, slug, number, choice)
				rec = httptest.NewRecorder()
				h.CreateBooking(rec, httptest.NewRequest(http.MethodPost, "/v1/bookings", strings.NewReader(body)))
				want := http.StatusCreated
				if choice == "phone" && !tc.offered {
					want = http.StatusBadRequest
				}
				if rec.Code != want {
					t.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body)
				}
				if want != http.StatusCreated {
					return
				}
				var locType, locValue string
				if err := db.QueryRow(`SELECT location_type, COALESCE(location_value,'') FROM bookings`).Scan(&locType, &locValue); err != nil {
					t.Fatal(err)
				}
				if choice == "phone" {
					if locType != "phone" || locValue != "tel:"+phone {
						t.Fatalf("stored %q %q; want phone tel:%s", locType, locValue, phone)
					}
					return
				}
				if locType != tc.locType {
					t.Fatalf("stored type %q, want %q", locType, tc.locType)
				}
				if (tc.locType == "link" || tc.locType == "custom_video") && locValue != room {
					t.Fatalf("stored value %q, want the video link", locValue)
				}
			})
		}
	}
}
