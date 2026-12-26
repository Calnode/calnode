package handler_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every sign-in looks an account up by the lowercased, trimmed address, so the owner's has to
// be stored that way.
func TestSetup_storesTheEmailAsSignInLooksItUp(t *testing.T) {
	h, database := newTestHandlerDB(t)
	rec := httptest.NewRecorder()
	h.Setup(rec, httptest.NewRequest(http.MethodPost, "/v1/setup",
		strings.NewReader(`{"name":"Alice","email":" Alice@Example.COM ","timezone":"UTC"}`)))
	mustStatus(t, rec, http.StatusCreated, "setup")

	var email string
	if err := database.QueryRow(`SELECT email FROM users WHERE is_owner = 1`).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if email != "alice@example.com" {
		t.Errorf("owner email stored as %q; want alice@example.com", email)
	}
}
