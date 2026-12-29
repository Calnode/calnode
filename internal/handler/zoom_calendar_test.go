package handler_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/handler"
	"golang.org/x/oauth2"
)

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
