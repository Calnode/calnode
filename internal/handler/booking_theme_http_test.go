package handler_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPublicPagesTakeTheTheme runs ?theme= through the real handlers: the booking and
// manage pages render it on <html>, store it for the next page, and on the default
// accent leave the accent pair to the theme. Without the parameter nothing changes.
func TestPublicPagesTakeTheTheme(t *testing.T) {
	h, database, apiKey, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)
	tok := issueTestToken(t, database, createBookingViaHTTP(t, h, slug, "2026-06-20T09:00:00Z"))

	book := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/book/"+slug+query, nil)
		req.SetPathValue("slug", slug)
		rec := httptest.NewRecorder()
		h.BookPage(rec, req)
		return rec
	}
	manage := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/manage/"+tok+query, nil)
		req.SetPathValue("token", tok)
		rec := httptest.NewRecorder()
		h.ManagePage(rec, req)
		return rec
	}
	for name, get := range map[string]func(string) *httptest.ResponseRecorder{"book": book, "manage": manage} {
		plain := get("")
		if body := plain.Body.String(); strings.Contains(body, "data-calnode-theme") || !strings.Contains(body, `<body style="--booking-accent:#111827;`) {
			t.Errorf("%s without ?theme: markup changed", name)
		}
		if c := plain.Header().Get("Set-Cookie"); strings.Contains(c, "calnode_theme") {
			t.Errorf("%s without ?theme: set %q", name, c)
		}
		dark := get("?theme=dark")
		body := dark.Body.String()
		if !strings.Contains(body, `data-calnode-theme="dark"`) || !strings.Contains(body, "<body>") {
			t.Errorf("%s ?theme=dark: theme not rendered or accent not left to it", name)
		}
		if c := dark.Header().Get("Set-Cookie"); !strings.Contains(c, "calnode_theme=dark") {
			t.Errorf("%s ?theme=dark: cookie %q", name, c)
		}
	}
}
