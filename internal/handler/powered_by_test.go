package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The "Powered by Calnode" link is shown unless the operator switches it off, and a
// branding PATCH that does not mention the switch leaves it as it was.
func TestHidePoweredBy(t *testing.T) {
	h, database, key, userID := setupWorkspaceWithDB(t)
	if _, err := database.Exec(`UPDATE users SET handle = 'host' WHERE id = ?`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO teams (id, name, slug) VALUES ('t1', 'Design', 'design')`); err != nil {
		t.Fatal(err)
	}
	slug, etID := seedEventTypeHTTP(t, h, key)
	seedBooking(t, database, "powered-booking", etID, userID, "2026-06-20T09:00:00Z", "2026-06-20T09:30:00Z", "confirmed")
	token := issueTestToken(t, database, "powered-booking")

	patch := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.RequireAuth(h.PatchBranding)(rec, authReq(http.MethodPatch, "/v1/settings/branding", body, key))
		if rec.Code != http.StatusOK {
			t.Fatalf("patch %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	get := func(serve http.HandlerFunc, path, pathKey, pathValue string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetPathValue(pathKey, pathValue)
		serve(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %.200s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	check := func(hidden bool) {
		t.Helper()
		pages := map[string]string{
			"person":  get(h.PersonPage, "/u/host", "handle", "host"),
			"team":    get(h.TeamPage, "/team/design", "slug", "design"),
			"booking": get(h.BookPage, "/book/"+slug, "slug", slug),
			"manage":  get(h.ManagePage, "/manage/"+token, "token", token),
		}
		for name, body := range pages {
			if !strings.Contains(body, "</html>") {
				t.Errorf("%s: incomplete page", name)
			}
			if got := strings.Contains(body, `href="https://calnode.com"`); got == hidden {
				t.Errorf("%s: link present = %v with hide_powered_by = %v", name, got, hidden)
			}
		}
		var public struct {
			Hide *bool `json:"hide_powered_by"`
		}
		body := get(h.PublicEventType, "/v1/event-types/"+slug+"/public", "slug", slug)
		if err := json.Unmarshal([]byte(body), &public); err != nil {
			t.Fatal(err)
		}
		if public.Hide == nil || *public.Hide != hidden {
			t.Errorf("public event type: hide_powered_by = %v; want %v", public.Hide, hidden)
		}
	}

	check(false)
	patch(`{"hide_powered_by":true}`)
	check(true)
	patch(`{"business_name":"Acme"}`)
	check(true)
	patch(`{"hide_powered_by":false}`)
	check(false)
}
