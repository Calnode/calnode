package handler_test

import (
	"net/http"
	"testing"

	"github.com/calnode/calnode/internal/handler"
)

// Saving or clearing Google's settings used to replace the calendar service with one that
// only knew Google (or nothing), so Microsoft and CalDAV were no longer checked for conflicts
// until a restart.
func TestReloadCalendarProviders_savingGoogleKeepsTheOthers(t *testing.T) {
	h, database, key := providersHandler(t, handler.OAuthEnv{MicrosoftClientID: "ms", MicrosoftClientSecret: "s", MicrosoftTenant: "common"})
	wantProviders(t, h, key, "caldav", "microsoft")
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
		wantProviders(t, h, key, step.want...)
	}

	// A stored secret that cannot be decrypted is an error, and leaves what runs alone.
	patchGoogleSettings(t, h, `{"client_id":"g","client_secret":"gs"}`, key)
	if _, err := database.Exec(`UPDATE server_settings SET google_client_secret_enc = 'broken' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if rec := patchGoogleSettings(t, h, `{"client_id":"g2"}`, key); rec.Code != http.StatusInternalServerError {
		t.Errorf("unreadable secret: status = %d, want 500", rec.Code)
	}
	wantProviders(t, h, key, "caldav", "google", "microsoft")
	if rec := patchGoogleSettings(t, h, `{"client_id":"g2","client_secret":"new"}`, key); rec.Code != http.StatusOK {
		t.Errorf("entering the secret again: status = %d, want 200", rec.Code)
	}
}
