package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/db"
	"github.com/calnode/calnode/internal/payments"
)

func TestValidRedirectURL(t *testing.T) {
	ok := map[string]string{
		"":                                   "",
		"  ":                                 "",
		"https://example.com/thanks":         "https://example.com/thanks",
		" https://example.com/t?a=1#done ":   "https://example.com/t?a=1#done",
		"https://sub.example.co.uk:8443/x/y": "https://sub.example.co.uk:8443/x/y",
	}
	for in, want := range ok {
		got, valid := validRedirectURL(in)
		if !valid || got != want {
			t.Errorf("validRedirectURL(%q) = %q, %v; want %q, true", in, got, valid, want)
		}
	}
	for _, in := range []string{
		"http://example.com/thanks",             // https only
		"javascript:alert(1)",                   // not a web URL
		"data:text/html,hi",                     //
		"//example.com/thanks",                  // protocol-relative
		"/thanks",                               // relative
		"https:example.com",                     // opaque, no host
		"https://:8080/thanks",                  // port, but no host
		"https://user:pw@example.com/",          // credentials
		"https://trusted.example@evil.example/", // reads as one site, goes to another
		"https://exa mple.com/",                 // whitespace inside
		"https://example.com/\nx",               // control character
		"https://" + strings.Repeat("a", 2000),  // too long
	} {
		if v, valid := validRedirectURL(in); valid {
			t.Errorf("validRedirectURL(%q) accepted it as %q", in, v)
		}
	}
}

// redirectFixture is a workspace with one public event type, "intro".
type redirectFixture struct {
	h      *Handler
	apiKey string
}

func newRedirectFixture(t *testing.T) redirectFixture {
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
	rec := httptest.NewRecorder()
	h.Setup(rec, httptest.NewRequest(http.MethodPost, "/v1/setup",
		strings.NewReader(`{"name":"Test Host","email":"host@example.com","timezone":"UTC"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d — %s", rec.Code, rec.Body.String())
	}
	var setup struct {
		APIKey string `json:"api_key"`
	}
	json.Unmarshal(rec.Body.Bytes(), &setup) //nolint:errcheck
	f := redirectFixture{h: h, apiKey: setup.APIKey}
	if rec := f.call(t, h.CreateEventType, http.MethodPost, "/v1/event-types", "",
		`{"slug":"intro","name":"Intro","duration_minutes":30,"location_type":"phone","location_value":"+48 600 100 200"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create event type: %d — %s", rec.Code, rec.Body.String())
	}
	return f
}

func (f redirectFixture) call(t *testing.T, fn http.HandlerFunc, method, path, slug, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-API-Key", f.apiKey)
	if slug != "" {
		req.SetPathValue("slug", slug)
	}
	rec := httptest.NewRecorder()
	f.h.RequireAuth(fn)(rec, req)
	return rec
}

func (f redirectFixture) patch(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	return f.call(t, f.h.PatchEventType, http.MethodPatch, "/v1/event-types/intro", "intro", body)
}

func (f redirectFixture) get(t *testing.T) (redirect *string, withID bool) {
	t.Helper()
	rec := f.call(t, f.h.GetEventType, http.MethodGet, "/v1/event-types/intro", "intro", "")
	var et struct {
		RedirectURL *string `json:"redirect_url"`
		WithID      bool    `json:"redirect_with_booking_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &et); err != nil {
		t.Fatalf("decode: %v — %s", err, rec.Body.String())
	}
	return et.RedirectURL, et.WithID
}

func TestRedirectURL_savedOnlyWhenValid(t *testing.T) {
	f := newRedirectFixture(t)
	if r, _ := f.get(t); r != nil {
		t.Fatalf("a new event type has no redirect; got %q", *r)
	}

	if rec := f.patch(t, `{"redirect_url":"http://example.com/thanks"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("http:// should be refused with 400, got %d", rec.Code)
	}
	if rec := f.patch(t, `{"redirect_url":"https://a.example@evil.example/"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("credentials should be refused with 400, got %d", rec.Code)
	}
	if r, _ := f.get(t); r != nil {
		t.Fatalf("a refused PATCH must leave nothing behind; got %q", *r)
	}

	if rec := f.patch(t, `{"redirect_url":" https://example.com/thanks ","redirect_with_booking_id":true}`); rec.Code != http.StatusOK {
		t.Fatalf("valid PATCH: %d — %s", rec.Code, rec.Body.String())
	}
	if r, withID := f.get(t); r == nil || *r != "https://example.com/thanks" || !withID {
		t.Fatalf("got %v, %v; want the trimmed URL and the flag on", r, withID)
	}

	if rec := f.patch(t, `{"redirect_url":""}`); rec.Code != http.StatusOK {
		t.Fatalf("clearing PATCH: %d", rec.Code)
	}
	if r, _ := f.get(t); r != nil {
		t.Fatalf(`"" should clear the redirect; got %q`, *r)
	}

	// A stored value that no longer passes (a hand-written row) must not make the event
	// type unsaveable: the editor re-submits it with every unrelated change.
	if _, err := f.h.db.Exec(`UPDATE event_types SET redirect_url = 'http://legacy.example/' WHERE slug = 'intro'`); err != nil {
		t.Fatal(err)
	}
	if rec := f.patch(t, `{"name":"Intro call","redirect_url":"http://legacy.example/"}`); rec.Code != http.StatusOK {
		t.Fatalf("an unchanged legacy redirect blocked an unrelated edit: %d — %s", rec.Code, rec.Body.String())
	}
	if rec := f.patch(t, `{"redirect_url":"http://other.example/"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("changing it to another invalid value should still be 400, got %d", rec.Code)
	}
	if rec := f.patch(t, `{"redirect_url":""}`); rec.Code != http.StatusOK {
		t.Fatalf("clearing the legacy redirect: %d", rec.Code)
	}

	// Create validates too.
	if rec := f.call(t, f.h.CreateEventType, http.MethodPost, "/v1/event-types", "",
		`{"slug":"other","name":"Other","duration_minutes":30,"location_type":"phone","location_value":"+48 600 100 200","redirect_url":"javascript:alert(1)"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("create with a bad redirect should be 400, got %d", rec.Code)
	}
}

// The booking page and the widget's /public payload carry the redirect, and a stored
// value that fails validation (a row written by hand, or before a rule was tightened)
// is served as no redirect at all.
func TestRedirectURL_servedToPageAndWidget(t *testing.T) {
	f := newRedirectFixture(t)

	page := func() string {
		req := httptest.NewRequest(http.MethodGet, "/book/intro", nil)
		req.SetPathValue("slug", "intro")
		rec := httptest.NewRecorder()
		f.h.BookPage(rec, req)
		return rec.Body.String()
	}
	public := func() map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/v1/event-types/intro/public", nil)
		req.SetPathValue("slug", "intro")
		rec := httptest.NewRecorder()
		f.h.PublicEventType(rec, req)
		var m map[string]any
		json.Unmarshal(rec.Body.Bytes(), &m) //nolint:errcheck
		return m
	}

	if p := page(); !redirectConst(p, `""`) {
		t.Errorf("no redirect should render an empty REDIRECT_URL")
	}
	if m := public(); m["redirect_url"] != "" || m["redirect_with_booking_id"] != false {
		t.Errorf("public payload without a redirect: %v / %v", m["redirect_url"], m["redirect_with_booking_id"])
	}

	f.patch(t, `{"redirect_url":"https://example.com/thanks?src=cal","redirect_with_booking_id":true}`)
	p := page()
	if !redirectConst(p, `"https://example.com/thanks?src=cal"`) {
		t.Errorf("page should carry the redirect as a JS string; script excerpt: %s", excerpt(p, "REDIRECT_URL"))
	}
	if !withIDConst(p, "true") {
		t.Errorf("page should carry the booking_id flag")
	}
	if m := public(); m["redirect_url"] != "https://example.com/thanks?src=cal" || m["redirect_with_booking_id"] != true {
		t.Errorf("public payload: %v / %v", m["redirect_url"], m["redirect_with_booking_id"])
	}

	if _, err := f.h.db.Exec(`UPDATE event_types SET redirect_url = 'http://legacy.example/' WHERE slug = 'intro'`); err != nil {
		t.Fatal(err)
	}
	if p := page(); !redirectConst(p, `""`) || !withIDConst(p, "false") {
		t.Errorf("an invalid stored redirect must be served as none; got %s", excerpt(p, "REDIRECT_URL"))
	}
	if m := public(); m["redirect_url"] != "" {
		t.Errorf("an invalid stored redirect must not reach the widget; got %v", m["redirect_url"])
	}
}

// redirectConst and withIDConst match the page's two redirect constants whatever
// whitespace html/template puts around the values.
func redirectConst(page, jsValue string) bool {
	return regexp.MustCompile(`const REDIRECT_URL\s*=\s*` + regexp.QuoteMeta(jsValue) + `\s*;`).MatchString(page)
}

func withIDConst(page, v string) bool {
	return regexp.MustCompile(`const REDIRECT_WITH_ID\s*=\s*` + v + `\s*;`).MatchString(page)
}

func excerpt(s, near string) string {
	i := strings.Index(s, near)
	if i < 0 {
		return "(" + near + " not found)"
	}
	end := i + 160
	if end > len(s) {
		end = len(s)
	}
	return s[i:end]
}

// captureCheckout is a payments.Provider that records the checkout request.
type captureCheckout struct {
	payments.Provider
	req payments.CheckoutRequest
}

func (c *captureCheckout) Name() string { return "stripe" }
func (c *captureCheckout) CreateCheckout(_ context.Context, req payments.CheckoutRequest) (*payments.CheckoutSession, error) {
	c.req = req
	return &payments.CheckoutSession{ID: "cs_test", URL: "https://checkout.example/cs_test"}, nil
}

// On the return from Checkout the page cannot otherwise know which booking it was, so the
// success URL carries booking_id for the redirect's optional ?booking_id= (#268).
func TestBookingCheckout_successURLCarriesBookingID(t *testing.T) {
	f := newRedirectFixture(t)
	f.h.SetMailer(nil, "https://cal.example")
	p := &captureCheckout{}
	if _, err := f.h.startBookingCheckout(context.Background(), p, "b-123", 5000, "eur", "Intro", "intro", "ana@example.com", true); err != nil {
		t.Fatalf("startBookingCheckout: %v", err)
	}
	want := "/book/intro?paid=1&booking_id=b-123&session_id={CHECKOUT_SESSION_ID}"
	if !strings.HasSuffix(p.req.SuccessURL, want) {
		t.Errorf("SuccessURL = %q; want it to end with %q", p.req.SuccessURL, want)
	}
}

// The widget lives on someone else's page: a configured redirect is offered as a
// "Continue" that opens a new tab, never followed in place, and it is re-checked by the
// widget's own mirror of redirectTarget first.
func TestEmbedJS_redirectOpensNewTab(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()
	for _, want := range []string{
		"function redirectTarget(raw, bookingId, withId) {",
		"u.protocol !== 'https:' || !u.hostname || u.username || u.password",
		"redirectTarget(info.redirect_url, this.state.bookingId, info.redirect_with_booking_id)",
		"window.open(target, '_blank', 'noopener')",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("embed.js no longer contains %q", want)
		}
	}
	if strings.Contains(body, "location.assign(target)") || strings.Contains(body, "location.href = target") {
		t.Error("the widget must never navigate the host page to the redirect")
	}
}

// A booking made in the assistant chat ends the page and the widget like one made
// through the form (#268): book.html's chat script announces it to the page script, whose
// listener the behaviour harness covers ("redirect-assistant"), and the widget's chat
// switches to the confirmation view, where its Continue lives.
func TestAssistantBooking_reachesTheFinalState(t *testing.T) {
	if !strings.Contains(bookTmplSrc, "if (booking) document.dispatchEvent(new CustomEvent('calnode:assistant-booked', { detail: booking }));") {
		t.Error("book.html's assistant chat no longer announces its booking to the page script")
	}
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()
	for _, want := range []string{
		"this.state.slot = { start: booking.start_at };",
		"this.state.bookingId = booking.id;",
		"this.state.view = 'confirm';",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("embed.js chat booking no longer contains %q", want)
		}
	}
}
