package handler_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/slots"
)

// offeredAt reports whether the response offers a slot starting at the instant at.
func offeredAt(t *testing.T, body slotsBody, at time.Time) bool {
	t.Helper()
	for _, s := range body.Slots {
		start, err := time.Parse(time.RFC3339, s.Start)
		if err != nil {
			t.Fatalf("slot start %q: %v", s.Start, err)
		}
		if start.Equal(at) {
			return true
		}
	}
	return false
}

func TestEventType_refusesANegativeBuffer(t *testing.T) {
	h, _, apiKey, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)
	for _, field := range []string{"buffer_before_minutes", "buffer_after_minutes"} {
		rec := httptest.NewRecorder()
		h.RequireAuth(h.CreateEventType)(rec, authReq(http.MethodPost, "/v1/event-types",
			`{"slug":"negative-`+field+`","name":"X","duration_minutes":30,"`+field+`":-15}`, apiKey))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("create with a negative %s: status = %d; want 400", field, rec.Code)
		}

		req := authReq(http.MethodPatch, "/v1/event-types/"+slug, `{"`+field+`":-15}`, apiKey)
		req.SetPathValue("slug", slug)
		rec = httptest.NewRecorder()
		h.RequireAuth(h.PatchEventType)(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("patch with a negative %s: status = %d; want 400", field, rec.Code)
		}
	}
}

// The editor sends the whole form on every save, so a negative buffer stored before they
// were refused must not block a change to another field. Only a new one is refused.
func TestPatchEventType_storedNegativeBufferDoesNotBlockOtherFields(t *testing.T) {
	h, database, apiKey, _ := setupWorkspaceWithDB(t)
	slug, etID := seedEventTypeHTTP(t, h, apiKey)
	calendarCheckExec(t, database, `UPDATE event_types SET buffer_before_minutes = -10, buffer_after_minutes = -5 WHERE id = ?`, etID)

	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"name":"Renamed","buffer_before_minutes":-10,"buffer_after_minutes":-5}`, http.StatusOK},
		{`{"name":"Other","buffer_before_minutes":-5,"buffer_after_minutes":-5}`, http.StatusBadRequest},
		{`{"name":"Other","buffer_before_minutes":-10,"buffer_after_minutes":-10}`, http.StatusBadRequest},
	} {
		req := authReq(http.MethodPatch, "/v1/event-types/"+slug, tc.body, apiKey)
		req.SetPathValue("slug", slug)
		rec := httptest.NewRecorder()
		h.RequireAuth(h.PatchEventType)(rec, req)
		if rec.Code != tc.want {
			t.Errorf("patch %s: status = %d; want %d - %s", tc.body, rec.Code, tc.want, rec.Body.String())
		}
	}

	var name string
	if err := database.QueryRow(`SELECT name FROM event_types WHERE id = ?`, etID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Renamed" {
		t.Errorf("name = %q; want Renamed", name)
	}
}

// A copy is written without a request to refuse, so it gets no buffer instead.
func TestDuplicateEventType_doesNotCopyANegativeBuffer(t *testing.T) {
	h, database, apiKey, _ := setupWorkspaceWithDB(t)
	slug, etID := seedEventTypeHTTP(t, h, apiKey)
	calendarCheckExec(t, database, `UPDATE event_types SET buffer_before_minutes = -10, buffer_after_minutes = 15 WHERE id = ?`, etID)

	if rec := duplicate(t, h, apiKey, slug); rec.Code != http.StatusCreated {
		t.Fatalf("duplicate: status = %d - %s", rec.Code, rec.Body.String())
	}
	var before, after int
	if err := database.QueryRow(`SELECT buffer_before_minutes, buffer_after_minutes FROM event_types WHERE id <> ?`, etID).
		Scan(&before, &after); err != nil {
		t.Fatal(err)
	}
	if before != 0 || after != 15 {
		t.Errorf("buffers of the copy = %d and %d; want 0 and 15", before, after)
	}
}

// A negative buffer stored before they were refused counts as none. It shrank every busy
// time by that much, so the end of a meeting in the host's calendar could be booked over.
func TestStoredNegativeBuffer_doesNotFreeBusyTime(t *testing.T) {
	h, database, apiKey, owner := setupWorkspaceWithDB(t)
	slug, etID := seedEventTypeHTTP(t, h, apiKey)
	calendarCheckExec(t, database, `UPDATE event_types SET buffer_before_minutes = -10, buffer_after_minutes = -10 WHERE id = ?`, etID)

	day := time.Now().UTC().AddDate(0, 0, 10).Truncate(24 * time.Hour)
	ten := day.Add(10 * time.Hour) // the meeting runs from ten minutes before to ten minutes after
	svc := calendar.NewService(database)
	svc.Register(&conflictCalendar{name: "google", busy: map[string][]slots.Interval{
		owner: {{Start: ten.Add(-10 * time.Minute), End: ten.Add(10 * time.Minute)}},
	}})
	h.SetCalendar(svc)

	ds := day.Format("2006-01-02")
	body := getSlots(t, h, slug, "?from="+ds+"&to="+ds+"&tz=UTC")
	if offeredAt(t, body, ten) {
		t.Error("10:00 is offered although a meeting runs until 10:10")
	}
	if !offeredAt(t, body, ten.Add(30*time.Minute)) {
		t.Error("10:30 is not offered, so this proves nothing")
	}
	if rec := calendarCheckRequest(h, slug, ten); rec.Code != http.StatusConflict {
		t.Errorf("booking over the meeting: status = %d; want 409 - %s", rec.Code, rec.Body.String())
	}
}
