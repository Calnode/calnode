package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/calnode/calnode/internal/handler"
)

// Saving or clearing Google's settings used to replace the calendar service with one that
// only knew Google (or nothing), so Microsoft and CalDAV were no longer checked for conflicts
// until a restart.
func TestReloadCalendarProviders_savingGoogleKeepsTheOthers(t *testing.T) {
	h, _, key := newGoogleHandler(t)
	h.SetOAuthEnv(handler.OAuthEnv{MicrosoftClientID: "ms", MicrosoftClientSecret: "s", MicrosoftTenant: "common"})
	h.ReloadCalendarProviders()

	want := func(step string, names ...string) {
		t.Helper()
		var resp struct {
			Providers []string `json:"providers"`
		}
		rec := httptest.NewRecorder()
		h.RequireAuth(h.CalendarStatus)(rec, authReq(http.MethodGet, "/v1/calendar/status", "", key))
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		slices.Sort(resp.Providers)
		if !slices.Equal(resp.Providers, names) {
			t.Errorf("%s: providers = %v; want %v", step, resp.Providers, names)
		}
	}
	want("boot", "caldav", "microsoft")
	for _, step := range []struct {
		body string
		want []string
	}{
		{`{"client_id":"g","client_secret":"gs"}`, []string{"caldav", "google", "microsoft"}},
		{`{"client_id":"g2"}`, []string{"caldav", "google", "microsoft"}}, // keeps the stored secret
		{`{"client_id":""}`, []string{"caldav", "microsoft"}},
	} {
		if rec := patchGoogleSettings(t, h, step.body, key); rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d %s", step.body, rec.Code, rec.Body)
		}
		want(step.body, step.want...)
	}
}
