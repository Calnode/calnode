package handler_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/calnode/calnode/internal/caldav"
	"github.com/calnode/calnode/internal/calendar"
)

// Yahoo shows an app password as "abcd efgh ijkl mnop" and only accepts it without the
// spaces. For any other server a space may be part of the password.
func TestConnectCalDAV_yahooPasswordSpaces(t *testing.T) {
	h, database, key := newGoogleHandler(t)
	client, err := caldav.New(database, testGCalKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	svc := calendar.NewService(database)
	svc.Register(client)
	h.SetCalendar(svc)

	got := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, got, _ = r.BasicAuth()
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	for preset, want := range map[string]string{"yahoo": "abcdefgh", "fastmail": "abcd efgh"} {
		prev := caldav.Presets[preset]
		caldav.Presets[preset] = srv.URL
		defer func() { caldav.Presets[preset] = prev }()

		h.RequireAuth(h.ConnectCalDAV)(httptest.NewRecorder(), authReq(http.MethodPost, "/v1/calendar/caldav/connect",
			`{"preset":"`+preset+`","username":"me@example.com","app_password":"abcd efgh"}`, key))
		if got != want {
			t.Errorf("%s: password sent = %q; want %q", preset, got, want)
		}
	}
}
