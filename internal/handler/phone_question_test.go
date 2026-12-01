package handler_test

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/handler"
)

// postQuestion POSTs a question and returns the recorder.
func postQuestion(t *testing.T, h *handler.Handler, slug, apiKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := authReq(http.MethodPost, "/v1/event-types/"+slug+"/questions", body, apiKey)
	req.SetPathValue("slug", slug)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateQuestion)(rec, req)
	return rec
}

type phoneQuestion struct {
	ID                 string `json:"id"`
	Type               string `json:"type"`
	DefaultCountryCode string `json:"default_country_code"`
}

// The question API accepts the phone type with a default country code, normalises the
// code, refuses one that isn't a calling code, and drops it when the type changes.
func TestPhoneQuestion_createAndUpdate(t *testing.T) {
	h, _, apiKey, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)

	rec := postQuestion(t, h, slug, apiKey, `{"label":"Phone","type":"phone","required":true,"default_country_code":"48"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create phone question: %d — %s", rec.Code, rec.Body.String())
	}
	var q phoneQuestion
	json.Unmarshal(rec.Body.Bytes(), &q) //nolint:errcheck
	if q.Type != "phone" || q.DefaultCountryCode != "+48" {
		t.Fatalf("created %+v; want type phone and +48", q)
	}

	if rec := postQuestion(t, h, slug, apiKey, `{"label":"Bad","type":"phone","default_country_code":"PL"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a non-numeric country code should be 400, got %d", rec.Code)
	}
	// A code on another type is ignored rather than stored.
	rec = postQuestion(t, h, slug, apiKey, `{"label":"Company","type":"text","default_country_code":"+48"}`)
	var txt phoneQuestion
	json.Unmarshal(rec.Body.Bytes(), &txt) //nolint:errcheck
	if rec.Code != http.StatusCreated || txt.DefaultCountryCode != "" {
		t.Errorf("text question: %d, code %q; want 201 and no code", rec.Code, txt.DefaultCountryCode)
	}

	patch := func(body string) phoneQuestion {
		t.Helper()
		req := authReq(http.MethodPatch, "/v1/event-types/"+slug+"/questions/"+q.ID, body, apiKey)
		req.SetPathValue("slug", slug)
		req.SetPathValue("id", q.ID)
		rec := httptest.NewRecorder()
		h.RequireAuth(h.UpdateQuestion)(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("patch %s: %d — %s", body, rec.Code, rec.Body.String())
		}
		var out phoneQuestion
		json.Unmarshal(rec.Body.Bytes(), &out) //nolint:errcheck
		return out
	}
	if got := patch(`{"default_country_code":"+44"}`); got.DefaultCountryCode != "+44" {
		t.Errorf("patch code: got %q", got.DefaultCountryCode)
	}
	if got := patch(`{"type":"text"}`); got.Type != "text" || got.DefaultCountryCode != "" {
		t.Errorf("switching to text should drop the code: %+v", got)
	}
}

// A booking's phone answer is stored in E.164 with the attendee's input alongside, an
// explicit foreign prefix is kept, and a number that can't be normalised is refused.
func TestPhoneQuestion_answerIsNormalised(t *testing.T) {
	h, database, apiKey, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)
	seedFullAvailabilityDB(t, database, ownerIDOf(t, database))
	rec := postQuestion(t, h, slug, apiKey, `{"label":"Your phone","type":"phone","required":true,"default_country_code":"+48"}`)
	var q phoneQuestion
	json.Unmarshal(rec.Body.Bytes(), &q) //nolint:errcheck

	answer := func(v string) string { return fmt.Sprintf(`[{"question_id":%q,"value":%q}]`, q.ID, v) }
	for i, c := range []struct{ sent, value, raw string }{
		{"600 100 200", "+48600100200", "600 100 200"},
		{"0048 600-100-200", "+48600100200", "0048 600-100-200"},
		{"+44 20 7946 0958", "+442079460958", "+44 20 7946 0958"},
		{"+48600100200", "+48600100200", ""}, // already E.164: nothing to keep alongside
	} {
		rec := bookWithAnswer(t, h, slug, fmt.Sprintf("2027-05-%02dT10:00:00Z", i+3), fmt.Sprintf("p%d@example.com", i), answer(c.sent))
		if rec.Code != http.StatusCreated {
			t.Fatalf("sent %q: %d — %s", c.sent, rec.Code, rec.Body.String())
		}
		var b struct {
			ID string `json:"id"`
		}
		json.Unmarshal(rec.Body.Bytes(), &b) //nolint:errcheck

		// Read back through the answers endpoint, as an integration would.
		req := authReq(http.MethodGet, "/v1/bookings/"+b.ID+"/answers", "", apiKey)
		req.SetPathValue("id", b.ID)
		got := httptest.NewRecorder()
		h.RequireAuth(h.GetBookingAnswers)(got, req)
		var out struct {
			Items []struct {
				Type     string `json:"type"`
				Value    string `json:"value"`
				RawValue string `json:"raw_value"`
			} `json:"items"`
		}
		json.Unmarshal(got.Body.Bytes(), &out) //nolint:errcheck
		if len(out.Items) != 1 || out.Items[0].Type != "phone" || out.Items[0].Value != c.value || out.Items[0].RawValue != c.raw {
			t.Errorf("sent %q: answers = %+v; want value %q, raw %q", c.sent, out.Items, c.value, c.raw)
		}
	}

	for i, bad := range []string{"call me", "600 100 200 x12", "+48 12"} {
		rec := bookWithAnswer(t, h, slug, fmt.Sprintf("2027-06-%02dT10:00:00Z", i+3), fmt.Sprintf("bad%d@example.com", i), answer(bad))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Your phone") {
			t.Errorf("sent %q: %d — %s; want 400 naming the question", bad, rec.Code, rec.Body.String())
		}
		// The question has a default code, so asking for one would not help.
		if strings.Contains(rec.Body.String(), "country code") {
			t.Errorf("sent %q: %s; the country code is already applied, the message must not ask for it", bad, rec.Body.String())
		}
	}
	if rec := bookWithAnswer(t, h, slug, "2027-07-05T10:00:00Z", "blank@example.com", answer("  ")); rec.Code != http.StatusBadRequest {
		t.Errorf("a required phone question left blank should be 400, got %d", rec.Code)
	}
}

// Without a default country code a national-format number has nothing to be normalised
// against, so it is refused rather than stored as typed; an international one is fine.
func TestPhoneQuestion_noDefaultCountryNeedsPrefix(t *testing.T) {
	h, database, apiKey, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)
	seedFullAvailabilityDB(t, database, ownerIDOf(t, database))
	rec := postQuestion(t, h, slug, apiKey, `{"label":"Phone","type":"phone"}`)
	var q phoneQuestion
	json.Unmarshal(rec.Body.Bytes(), &q) //nolint:errcheck

	if rec := bookWithAnswer(t, h, slug, "2027-05-03T10:00:00Z", "a@example.com",
		fmt.Sprintf(`[{"question_id":%q,"value":"600 100 200"}]`, q.ID)); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "country code") {
		t.Errorf("national number without a default: %d — %s; want 400 asking for the country code", rec.Code, rec.Body.String())
	}
	if rec := bookWithAnswer(t, h, slug, "2027-05-03T11:00:00Z", "b@example.com",
		fmt.Sprintf(`[{"question_id":%q,"value":"+48 600 100 200"}]`, q.ID)); rec.Code != http.StatusCreated {
		t.Errorf("international number: %d — %s", rec.Code, rec.Body.String())
	}
	// Optional and left out: books, with no answer stored.
	if rec := bookWithAnswer(t, h, slug, "2027-05-03T12:00:00Z", "c@example.com", `[]`); rec.Code != http.StatusCreated {
		t.Errorf("optional phone left out: %d — %s", rec.Code, rec.Body.String())
	}
}

// Both booking surfaces with a form render a phone question as a tel input (#260). The
// manage page has no intake form, so it has nothing to add.
func TestPhoneQuestion_renderedAsTelInput(t *testing.T) {
	h, _, apiKey, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)
	postQuestion(t, h, slug, apiKey, `{"label":"Phone","type":"phone","default_country_code":"+48"}`)

	req := httptest.NewRequest(http.MethodGet, "/book/"+slug, nil)
	req.SetPathValue("slug", slug)
	rec := httptest.NewRecorder()
	h.BookPage(rec, req)
	// html/template writes the + of "+48" as &#43; in an attribute; the browser shows +48.
	page := html.UnescapeString(rec.Body.String())
	for _, want := range []string{`type="tel"`, `autocomplete="tel"`, `placeholder="+48 …"`} {
		if !strings.Contains(page, want) {
			t.Errorf("book.html phone question lacks %s", want)
		}
	}

	rec = httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	js := rec.Body.String()
	for _, want := range []string{
		"q.type === 'phone'",
		"type: 'tel', inputmode: 'tel', autocomplete: 'tel'",
		"q.default_country_code + ' …'",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("embed.js lacks %q - the widget would render a phone question as free text", want)
		}
	}
}
