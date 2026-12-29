package zoom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
)

// zoomCalendar returns a provider for user u, connected with account, whose API calls get
// answer(method, path+query, body).
func zoomCalendar(t *testing.T, account string, answer func(method, uri string, body map[string]any) (int, string)) *Calendar {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q; want the meeting-link token", got)
		}
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		status, out := answer(r.Method, r.URL.RequestURI(), body)
		w.WriteHeader(status)
		io.WriteString(w, out) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t)
	c.apiBase = srv.URL
	seedUser(t, c.db, "u")
	connectZoom(t, c.db, "u", "tok")
	cal := NewCalendar(c)
	if account != "" {
		if err := cal.saveConnection(context.Background(), "u", account); err != nil {
			t.Fatal(err)
		}
	}
	return cal
}

func TestCalendar_listFollowsPages(t *testing.T) {
	cal := zoomCalendar(t, "me@x.test", func(_, uri string, _ map[string]any) (int, string) {
		switch uri {
		case "/calendars/users/me/calendarList":
			return 200, `{"items":[{"id":"me@x.test","summary":"Me","primary":true,"accessRole":"owner"}],"nextPageToken":"p 2"}`
		case "/calendars/users/me/calendarList?pageToken=p+2":
			return 200, `{"items":[{"id":"team","accessRole":"reader"}]}`
		}
		return 404, uri
	})
	got, err := cal.ListCalendars(context.Background(), "u", "")
	if err != nil || len(got) != 2 {
		t.Fatalf("ListCalendars = %v, %v; want two calendars", got, err)
	}
	if !got[0].Primary || !got[0].Writable || got[1].Writable || got[1].Name != "team" {
		t.Errorf("calendars = %+v", got)
	}
}

func TestCalendar_freeBusy(t *testing.T) {
	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		status  int
		answer  string
		want    int
		wantErr bool
	}{
		"busy":             {200, `{"calendars":[{"id":"me@x.test","busy":[{"start":"2026-06-01T10:00:00+02:00","end":"2026-06-01T11:00:00+02:00"}]}]}`, 1, false},
		"free":             {200, `{"calendars":[{"id":"me@x.test","busy":[]}]}`, 0, false},
		"calendar error":   {200, `{"calendars":[{"id":"me@x.test","errors":[{"reason":"notFound"}]}]}`, 0, true},
		"calendar missing": {200, `{"calendars":[]}`, 0, true},
		"half an interval": {200, `{"calendars":[{"id":"me@x.test","busy":[{"start":"2026-06-01T10:00:00Z"}]}]}`, 0, true},
		"refused":          {401, `{"message":"scopes"}`, 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			cal := zoomCalendar(t, "me@x.test", func(string, string, map[string]any) (int, string) { return tc.status, tc.answer })
			got, err := cal.FreeBusy(context.Background(), "u", from, from.Add(24*time.Hour))
			if (err != nil) != tc.wantErr || len(got) != tc.want {
				t.Fatalf("FreeBusy = %v, %v", got, err)
			}
			if len(got) == 1 && !got[0].Start.Equal(from.Add(8*time.Hour)) {
				t.Errorf("start = %v; want 08:00 UTC", got[0].Start)
			}
		})
	}
}

// Losing the shared tokens must not read as an empty calendar.
func TestCalendar_freeBusyWithoutTokensIsAnError(t *testing.T) {
	cal := zoomCalendar(t, "me@x.test", func(string, string, map[string]any) (int, string) { return 200, `{}` })
	if err := cal.Client.Disconnect(context.Background(), "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := cal.FreeBusy(context.Background(), "u", time.Now(), time.Now().Add(time.Hour)); err == nil {
		t.Error("FreeBusy without a Zoom token = nil error; want one")
	}
}

func TestCalendar_events(t *testing.T) {
	var calls []string
	var last map[string]any
	status := 200
	cal := zoomCalendar(t, "me@x.test", func(method, uri string, body map[string]any) (int, string) {
		calls, last = append(calls, method+" "+uri), body
		return status, `{"id":"ev/1"}`
	})
	ctx := context.Background()
	start := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	id, join, calID, err := cal.CreateEvent(ctx, "u", calendar.CreateEventParams{Summary: "Intro", Start: start, End: start.Add(time.Hour),
		OrganizerEmail: "guest@x.test", OrganizerName: "Guest", Location: "https://zoom.us/j/1"})
	if err != nil || id != "ev/1" || join != "" || calID != "me@x.test" {
		t.Fatalf("CreateEvent = %q, %q, %q, %v", id, join, calID, err)
	}
	guests, _ := last["attendees"].([]any)
	if last["summary"] != "Intro" || last["location"] != "https://zoom.us/j/1" || len(guests) != 1 {
		t.Errorf("event = %v", last)
	}
	if err := cal.UpdateEvent(ctx, "u", calID, id, start, start.Add(time.Hour)); err != nil {
		t.Errorf("UpdateEvent: %v", err)
	}
	status = 404 // already deleted in Zoom
	if err := cal.CancelEvent(ctx, "u", calID, id); err != nil {
		t.Errorf("CancelEvent of a missing event: %v", err)
	}
	if err := cal.UpdateEvent(ctx, "u", calID, id, start, start.Add(time.Hour)); err == nil {
		t.Error("UpdateEvent of a missing event = nil; want an error")
	}
	want := "POST /calendars/me@x.test/events?sendUpdates=all\n" +
		"PATCH /calendars/me@x.test/events/ev%2F1?sendUpdates=all\n" +
		"DELETE /calendars/me@x.test/events/ev%2F1?sendUpdates=all\n" +
		"PATCH /calendars/me@x.test/events/ev%2F1?sendUpdates=all"
	if got := strings.Join(calls, "\n"); got != want {
		t.Errorf("calls:\n%s\nwant:\n%s", got, want)
	}
}

// Another Zoom account replaces the first (its tokens are gone) and keeps being the
// destination; the calendar alone can be disconnected without losing meeting links.
func TestCalendar_oneAccountPerUser(t *testing.T) {
	ctx := context.Background()
	cal := zoomCalendar(t, "old@x.test", func(string, string, map[string]any) (int, string) { return 200, `{}` })
	if err := cal.saveConnection(ctx, "u", "new@x.test"); err != nil {
		t.Fatal(err)
	}
	conns, err := calendar.NewService(cal.db).Connections(ctx, "u")
	if err != nil || len(conns) != 1 || conns[0].AccountEmail != "new@x.test" || !conns[0].IsDestination {
		t.Fatalf("connections = %+v, %v", conns, err)
	}
	if err := cal.Disconnect(ctx, "u"); err != nil {
		t.Fatal(err)
	}
	if ok, err := cal.Connected(ctx, "u"); ok || err != nil {
		t.Errorf("calendar Connected = %v, %v after disconnecting", ok, err)
	}
	if ok, err := cal.Client.Connected(ctx, "u"); !ok || err != nil {
		t.Errorf("meeting links Connected = %v, %v; want kept", ok, err)
	}
}

func TestCalendar_exchange(t *testing.T) {
	list, status := `{"items":[{"id":"me@x.test","primary":true,"accessRole":"owner"}]}`, 200
	cal := zoomCalendar(t, "", func(string, string, map[string]any) (int, string) {
		return status, list
	})
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"access_token":"tok","token_type":"bearer","refresh_token":"r","expires_in":3600}`) //nolint:errcheck
	}))
	defer tokens.Close()
	cal.config.Endpoint.TokenURL = tokens.URL
	ctx := context.Background()
	if err := cal.Exchange(ctx, "u", "code", ""); err != nil {
		t.Fatal(err)
	}
	if ok, _ := cal.HasDestination(ctx, "u"); !ok {
		t.Error("the first calendar is not the destination")
	}
	refusal := `{"code":4711,"message":"Invalid access token, does not contain scopes"}`
	for code, noAccess := range map[int]bool{400: true, 401: true, 403: true, 429: false, 500: false, 503: false} {
		status, list = code, refusal
		if err := cal.Exchange(ctx, "u", "code", ""); err == nil || errors.Is(err, ErrNoCalendarAccess) != noAccess {
			t.Errorf("Exchange on status %d = %v; want ErrNoCalendarAccess: %v", code, err, noAccess)
		}
	}
}
