package handler_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/handler"
	"golang.org/x/oauth2"
)

func providersHandler(t *testing.T, env handler.OAuthEnv) (*handler.Handler, *sql.DB, string) {
	t.Helper()
	h, database, key := newGoogleHandler(t)
	h.SetOAuthEnv(env)
	h.ReloadCalendarProviders()
	return h, database, key
}

func call(h *handler.Handler, fn http.HandlerFunc, method, path, body, key string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.RequireAuth(fn)(rec, authReq(method, path, body, key))
	return rec
}

func providerNames(t *testing.T, h *handler.Handler, key string) []string {
	t.Helper()
	var resp struct {
		Providers []string `json:"providers"`
	}
	rec := call(h, h.CalendarStatus, http.MethodGet, "/v1/calendar/status", "", key)
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	slices.Sort(resp.Providers)
	return resp.Providers
}

func wantProviders(t *testing.T, h *handler.Handler, key string, want ...string) {
	t.Helper()
	if got := providerNames(t, h, key); !slices.Equal(got, want) {
		t.Errorf("providers = %v; want %v", got, want)
	}
}

func TestMicrosoftSettings(t *testing.T) {
	h, database, key := providersHandler(t, handler.OAuthEnv{})
	patch := func(body string) *httptest.ResponseRecorder {
		return call(h, h.PatchMicrosoftSettings, http.MethodPatch, "/v1/settings/microsoft", body, key)
	}
	stored := func() (id, enc, tenant string) {
		t.Helper()
		if err := database.QueryRow(`SELECT microsoft_client_id, microsoft_client_secret_enc, microsoft_tenant FROM server_settings`).
			Scan(&id, &enc, &tenant); err != nil {
			t.Fatal(err)
		}
		return id, enc, tenant
	}
	wantProviders(t, h, key, "caldav")

	for _, body := range []string{`{"client_id":"app"}`, `{"client_id":"app","client_secret":"s3cret","tenant":"x/../y"}`, `{`} {
		if rec := patch(body); rec.Code != http.StatusBadRequest {
			t.Errorf("PATCH %s = %d; want 400", body, rec.Code)
		}
	}
	wantProviders(t, h, key, "caldav")

	rec := patch(`{"client_id":" app ","client_secret":"s3cret","tenant":""}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "s3cret") || !strings.Contains(rec.Body.String(), `"configured":true`) {
		t.Fatalf("PATCH = %d %s", rec.Code, rec.Body)
	}
	id, enc, tenant := stored()
	if id != "app" || tenant != "common" || enc == "" || strings.Contains(enc, "s3cret") {
		t.Errorf("stored = %q, %q, %q", id, enc, tenant)
	}
	wantProviders(t, h, key, "caldav", "microsoft")

	if rec := patch(`{"client_id":"app","tenant":"contoso.onmicrosoft.com"}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH tenant = %d %s", rec.Code, rec.Body)
	}
	if _, e, tn := stored(); e != enc || tn != "contoso.onmicrosoft.com" {
		t.Error("saving without a secret did not keep it, or lost the tenant")
	}
	loc := call(h, h.ConnectCalendar, http.MethodGet, "/v1/calendar/connect?provider=microsoft", "", key).Header().Get("Location")
	if !strings.Contains(loc, "/contoso.onmicrosoft.com/") || !strings.Contains(loc, "client_id=app") {
		t.Errorf("consent URL = %q; want the saved app and tenant", loc)
	}

	// The bug this replaced: saving Google's settings dropped every other provider.
	if rec := patchGoogleSettings(t, h, `{"client_id":"g","client_secret":"gs"}`, key); rec.Code != http.StatusOK {
		t.Fatalf("google PATCH = %d", rec.Code)
	}
	wantProviders(t, h, key, "caldav", "google", "microsoft")
	patchGoogleSettings(t, h, `{"client_id":""}`, key)
	wantProviders(t, h, key, "caldav", "microsoft")

	if rec := patch(`{"client_id":""}`); rec.Code != http.StatusOK {
		t.Fatalf("clearing = %d", rec.Code)
	}
	if id, enc, _ := stored(); id != "" || enc != "" {
		t.Error("clearing left credentials behind")
	}
	wantProviders(t, h, key, "caldav")
}

func TestMicrosoftSettings_environmentIsTheFallback(t *testing.T) {
	h, _, key := providersHandler(t, handler.OAuthEnv{MicrosoftClientID: "env-app", MicrosoftClientSecret: "env-secret", MicrosoftTenant: "common"})
	clientInUse := func() string {
		u, _ := url.Parse(call(h, h.ConnectCalendar, http.MethodGet, "/v1/calendar/connect?provider=microsoft", "", key).Header().Get("Location"))
		return u.Query().Get("client_id")
	}
	get := call(h, h.GetMicrosoftSettings, http.MethodGet, "/v1/settings/microsoft", "", key).Body.String()
	if !strings.Contains(get, `"from_env":true`) || strings.Contains(get, "env-secret") || clientInUse() != "env-app" {
		t.Errorf("settings = %s, client in use %q", get, clientInUse())
	}
	call(h, h.PatchMicrosoftSettings, http.MethodPatch, "/v1/settings/microsoft", `{"client_id":"db-app","client_secret":"x"}`, key)
	if got := clientInUse(); got != "db-app" {
		t.Errorf("client in use = %q; want the saved one", got)
	}
	call(h, h.PatchMicrosoftSettings, http.MethodPatch, "/v1/settings/microsoft", `{"client_id":""}`, key)
	if got := clientInUse(); got != "env-app" {
		t.Errorf("client in use after clearing = %q; want the environment's", got)
	}
}

// Moving from MICROSOFT_* to the settings must not open sign-in to every tenant.
func TestMicrosoftSettings_keepsTheEnvironmentsTenant(t *testing.T) {
	h, _, key := providersHandler(t, handler.OAuthEnv{MicrosoftClientID: "env-app", MicrosoftClientSecret: "env-secret", MicrosoftTenant: "contoso.example"})
	tenant := func(rec *httptest.ResponseRecorder) string {
		var got struct{ Tenant string }
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		return got.Tenant
	}
	if got := tenant(call(h, h.GetMicrosoftSettings, http.MethodGet, "/v1/settings/microsoft", "", key)); got != "contoso.example" {
		t.Errorf("shown tenant = %q; want the one in use", got)
	}
	if got := tenant(call(h, h.PatchMicrosoftSettings, http.MethodPatch, "/v1/settings/microsoft", `{"client_id":"db-app","client_secret":"x"}`, key)); got != "contoso.example" {
		t.Errorf("tenant after a save that does not mention it = %q", got)
	}
	if got := tenant(call(h, h.PatchMicrosoftSettings, http.MethodPatch, "/v1/settings/microsoft", `{"client_id":"db-app","tenant":"common"}`, key)); got != "common" {
		t.Errorf("tenant = %q; want the one chosen", got)
	}
}

func TestMicrosoftSettings_adminOnly(t *testing.T) {
	h, database, _ := providersHandler(t, handler.OAuthEnv{})
	const key = "non-admin-microsoft-test-key"
	database.Exec(`INSERT INTO users (id, email, name, iana_timezone, is_admin) VALUES ('u-nm','nm@example.com','NM','UTC',0)`)                            //nolint:errcheck
	database.Exec(`INSERT INTO api_keys (id, user_id, name, key_hash, created_at) VALUES ('k-nm','u-nm','test',?,datetime('now'))`, sha256HexForTest(key)) //nolint:errcheck
	if rec := call(h, h.GetMicrosoftSettings, http.MethodGet, "/v1/settings/microsoft", "", key); rec.Code != http.StatusForbidden {
		t.Errorf("GET = %d; want 403", rec.Code)
	}
	if rec := call(h, h.PatchMicrosoftSettings, http.MethodPatch, "/v1/settings/microsoft", `{"client_id":"evil","client_secret":"evil"}`, key); rec.Code != http.StatusForbidden {
		t.Errorf("PATCH = %d; want 403", rec.Code)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Connecting Zoom Calendar goes out through the calendar page and comes back on Zoom's own
// callback; disconnecting Zoom takes the calendar with it.
func TestZoomCalendar_connectAndDisconnect(t *testing.T) {
	h, _, key := providersHandler(t, handler.OAuthEnv{})
	if rec := call(h, h.PatchZoomSettings, http.MethodPatch, "/v1/settings/zoom", `{"client_id":"z","client_secret":"zs"}`, key); rec.Code != http.StatusOK {
		t.Fatalf("zoom settings = %d %s", rec.Code, rec.Body)
	}
	wantProviders(t, h, key, "caldav", "zoom")

	consent, err := url.Parse(call(h, h.ConnectCalendar, http.MethodGet, "/v1/calendar/connect?provider=zoom", "", key).Header().Get("Location"))
	if err != nil || !strings.HasSuffix(consent.Query().Get("redirect_uri"), "/v1/zoom/callback") {
		t.Fatalf("consent URL = %v, %v", consent, err)
	}
	calendarStatus := http.StatusUnauthorized
	stub := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, `{"access_token":"t","token_type":"bearer","refresh_token":"r","expires_in":3600}`
		if strings.Contains(r.URL.Path, "/calendars/") {
			status, body = calendarStatus, `{"items":[{"id":"me@x.test","primary":true,"accessRole":"owner"}]}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	callback := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/v1/zoom/callback?code=c&state="+url.QueryEscape(consent.Query().Get("state")), nil)
		rec := httptest.NewRecorder()
		h.ZoomCallback(rec, req.WithContext(context.WithValue(req.Context(), oauth2.HTTPClient, stub)))
		return rec
	}
	status := func(fn http.HandlerFunc) string {
		return call(h, fn, http.MethodGet, "/v1/status", "", key).Body.String()
	}

	if rec := callback(); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "scopes") {
		t.Errorf("callback without calendar scopes = %d %s; want 400 naming the scopes", rec.Code, rec.Body)
	}
	if !strings.Contains(status(h.ZoomStatus), `"connected":true`) || strings.Contains(status(h.CalendarStatus), "me@x.test") {
		t.Error("missing scopes: want meeting links connected and no calendar")
	}

	calendarStatus = http.StatusOK
	if rec := callback(); rec.Code != http.StatusFound || !strings.HasSuffix(rec.Header().Get("Location"), "/admin/calendar?connected=true") {
		t.Fatalf("callback = %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if !strings.Contains(status(h.CalendarStatus), `"account_email":"me@x.test"`) {
		t.Errorf("calendar status = %s", status(h.CalendarStatus))
	}

	if rec := call(h, h.DisconnectZoom, http.MethodDelete, "/v1/zoom", "", key); rec.Code != http.StatusNoContent {
		t.Fatalf("disconnect = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(status(h.CalendarStatus), "me@x.test") {
		t.Error("Zoom Calendar is still listed after disconnecting Zoom")
	}
}
