package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/db"
	"github.com/calnode/calnode/internal/mailer"
)

// answersFixture is a workspace with one event type that has two intake questions, and
// a booking that answered one of them (the optional one is left blank).
type answersFixture struct {
	h       *Handler
	cap     *captureMailer
	apiKey  string
	etID    string
	booking *booking.Booking
}

func newAnswersFixture(t *testing.T, etBody string) answersFixture {
	t.Helper()
	database, err := db.Open("sqlite://:memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := db.Migrate(database); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	h := New(database, slog.Default())
	cap := &captureMailer{}
	h.SetMailer(cap, "https://calnode.example.com")

	rec := httptest.NewRecorder()
	h.Setup(rec, httptest.NewRequest(http.MethodPost, "/v1/setup",
		strings.NewReader(`{"name":"Test Host","email":"host@example.com","timezone":"UTC"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d — %s", rec.Code, rec.Body.String())
	}
	var setup struct {
		APIKey string `json:"api_key"`
		UserID string `json:"user_id"`
	}
	json.Unmarshal(rec.Body.Bytes(), &setup) //nolint:errcheck

	req := httptest.NewRequest(http.MethodPost, "/v1/event-types", strings.NewReader(etBody))
	req.Header.Set("X-API-Key", setup.APIKey)
	rec = httptest.NewRecorder()
	h.RequireAuth(h.CreateEventType)(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create event type: %d — %s", rec.Code, rec.Body.String())
	}
	var et struct {
		ID string `json:"id"`
	}
	json.Unmarshal(rec.Body.Bytes(), &et) //nolint:errcheck

	for _, q := range []string{
		`('q1', ?, 'Company', 'text', 1, 0)`,
		`('q2', ?, 'Anything else?', 'text', 0, 1)`,
	} {
		if _, err := database.Exec(`INSERT INTO event_type_questions (id, event_type_id, label, type, required, position) VALUES `+q, et.ID); err != nil {
			t.Fatalf("seed question: %v", err)
		}
	}

	b, err := h.bookingSvc.Create(context.Background(), booking.CreateParams{
		EventTypeID: et.ID,
		HostIDs:     []string{setup.UserID},
		RoutingMode: "fixed",
		StartAt:     time.Now().Add(48 * time.Hour).UTC(),
		EndAt:       time.Now().Add(48*time.Hour + 30*time.Minute).UTC(),
		Organizer:   booking.Attendee{Name: "Ana Attendee", Email: "ana@example.com", IANATimezone: "UTC"},
		Answers: []booking.Answer{
			{QuestionID: "q1", Value: "Acme Sp. z o.o."},
			{QuestionID: "q2", Value: ""},
		},
	})
	if err != nil {
		t.Fatalf("bookingSvc.Create: %v", err)
	}
	return answersFixture{h: h, cap: cap, apiKey: setup.APIKey, etID: et.ID, booking: b}
}

// dispatch runs the confirmation side effects synchronously, the way CreateBooking
// runs them in a goroutine.
func (f answersFixture) dispatch() {
	f.h.dispatchBookingConfirmation(f.booking, bookingConfirmationInput{
		EventTypeName:     "Discovery call",
		EventTypeSlug:     "discovery",
		OrganizerName:     "Ana Attendee",
		OrganizerEmail:    "ana@example.com",
		OrganizerTimezone: "UTC",
	})
}

const answersETBody = `{"slug":"discovery","name":"Discovery call","duration_minutes":30,"location_type":"phone_outbound","max_future_days":0%s}`

func TestHostEmailAnswers_optedIn_hostGetsThemAttendeeDoesNot(t *testing.T) {
	f := newAnswersFixture(t, strings.Replace(answersETBody, "%s", `,"answers_in_host_email":true`, 1))
	f.dispatch()

	host := f.cap.find("host@example.com")
	if host == nil {
		t.Fatalf("no host email; sent to %v", f.cap.recipients())
	}
	if !strings.Contains(host.Text, "  Company\n    Acme Sp. z o.o.\n") {
		t.Errorf("host email lacks the answer:\n%s", host.Text)
	}
	if !strings.Contains(host.HTML, "Acme Sp. z o.o.") {
		t.Errorf("host HTML lacks the answer")
	}
	// The optional question was left blank, so it is not listed.
	if strings.Contains(host.Text, "Anything else?") {
		t.Errorf("an unanswered question should be left out:\n%s", host.Text)
	}

	att := f.cap.find("ana@example.com")
	if att == nil {
		t.Fatalf("no attendee email; sent to %v", f.cap.recipients())
	}
	if strings.Contains(att.Text, "Acme") || strings.Contains(att.HTML, "Acme") {
		t.Errorf("the attendee's confirmation must not carry the answers:\n%s", att.Text)
	}
	for _, a := range att.Attachments {
		if strings.Contains(string(a.Content), "Acme") {
			t.Errorf("the attendee's .ics must not carry the answers")
		}
	}
}

func TestHostEmailAnswers_offByDefault(t *testing.T) {
	f := newAnswersFixture(t, strings.Replace(answersETBody, "%s", "", 1))
	f.dispatch()

	host := f.cap.find("host@example.com")
	if host == nil {
		t.Fatalf("no host email; sent to %v", f.cap.recipients())
	}
	if strings.Contains(host.Text, "Acme") || strings.Contains(host.Text, "Answers") {
		t.Errorf("without the opt-in the host email must not list answers:\n%s", host.Text)
	}
}

// The flag is readable and writable through the API: off on create unless asked for,
// and a PATCH turns it on and off again.
func TestHostEmailAnswers_flagRoundTripsThroughAPI(t *testing.T) {
	f := newAnswersFixture(t, strings.Replace(answersETBody, "%s", "", 1))

	get := func() bool {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/event-types/discovery", nil)
		req.Header.Set("X-API-Key", f.apiKey)
		req.SetPathValue("slug", "discovery")
		rec := httptest.NewRecorder()
		f.h.RequireAuth(f.h.GetEventType)(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("get: %d — %s", rec.Code, rec.Body.String())
		}
		var et struct {
			AnswersInHostEmail *bool `json:"answers_in_host_email"`
		}
		json.Unmarshal(rec.Body.Bytes(), &et) //nolint:errcheck
		if et.AnswersInHostEmail == nil {
			t.Fatalf("answers_in_host_email missing from the event type JSON: %s", rec.Body.String())
		}
		return *et.AnswersInHostEmail
	}
	patch := func(v string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPatch, "/v1/event-types/discovery",
			strings.NewReader(`{"answers_in_host_email":`+v+`}`))
		req.Header.Set("X-API-Key", f.apiKey)
		req.SetPathValue("slug", "discovery")
		rec := httptest.NewRecorder()
		f.h.RequireAuth(f.h.PatchEventType)(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("patch %s: %d — %s", v, rec.Code, rec.Body.String())
		}
	}

	if get() {
		t.Fatal("answers_in_host_email should default to false")
	}
	patch("true")
	if !get() {
		t.Fatal("PATCH true did not turn it on")
	}
	patch("false")
	if get() {
		t.Fatal("PATCH false did not turn it off")
	}
}

// A reassigned booking's new host is notified with the confirmation template, so they
// get the answers too: they are the one about to meet this attendee.
func TestHostEmailAnswers_reassignedHostGetsThem(t *testing.T) {
	f := newAnswersFixture(t, strings.Replace(answersETBody, "%s", `,"answers_in_host_email":true`, 1))
	if _, err := f.h.db.Exec(`INSERT INTO users (id, email, name, iana_timezone, is_admin, created_at)
		VALUES ('host-2', 'colleague@example.com', 'Colleague', 'UTC', 0, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed second host: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/bookings/"+f.booking.ID+"/reassign",
		strings.NewReader(`{"host_id":"host-2"}`))
	req.SetPathValue("id", f.booking.ID)
	req.Header.Set("X-API-Key", f.apiKey)
	rec := httptest.NewRecorder()
	f.h.RequireAuth(f.h.ReassignBooking)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("reassign: %d — %s", rec.Code, rec.Body.String())
	}

	var msg *mailer.Message
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if msg = f.cap.find("colleague@example.com"); msg != nil {
			break
		}
	}
	if msg == nil {
		t.Fatalf("new host was not notified; sent to %v", f.cap.recipients())
	}
	if !strings.Contains(msg.Text, "Acme Sp. z o.o.") {
		t.Errorf("new host's email lacks the answers:\n%s", msg.Text)
	}
	if att := f.cap.find("ana@example.com"); att != nil && strings.Contains(att.Text, "Acme") {
		t.Errorf("the attendee's reassignment email must not carry the answers")
	}
}

// A checkbox answer reaches the host as Yes/No whatever token the row holds: rows from
// before answers were canonicalised can carry "Yes", "1", "on" or "checked".
func TestHostEmailAnswers_checkboxReadsAsYesNo(t *testing.T) {
	f := newAnswersFixture(t, strings.Replace(answersETBody, "%s", `,"answers_in_host_email":true`, 1))
	db := f.h.db
	if _, err := db.Exec(`INSERT INTO event_type_questions (id, event_type_id, label, type, required, position)
		VALUES ('q3', ?, 'Consent', 'checkbox', 0, 2), ('q4', ?, 'Newsletter', 'checkbox', 0, 3)`, f.etID, f.etID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO booking_answers (id, booking_id, question_id, value)
		VALUES ('a3', ?, 'q3', 'on'), ('a4', ?, 'q4', 'no')`, f.booking.ID, f.booking.ID); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range f.h.hostEmailAnswers(context.Background(), f.etID, f.booking.ID) {
		got[a.Question] = a.Value
	}
	if got["Consent"] != "Yes" || got["Newsletter"] != "No" || got["Company"] != "Acme Sp. z o.o." {
		t.Errorf("answers = %v; want Consent Yes, Newsletter No, Company unchanged", got)
	}
}
