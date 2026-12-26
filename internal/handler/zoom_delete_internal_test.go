package handler

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/secret"
	"github.com/calnode/calnode/internal/zoom"
)

// fakeZoom answers the calls to Zoom's API: a create with meeting 83746522, a delete with the
// next of statuses, then 204.
type fakeZoom struct {
	mu       sync.Mutex
	statuses []int
	deletes  []string
	onCreate func()
}

func (z *fakeZoom) RoundTrip(r *http.Request) (*http.Response, error) {
	answer := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	if r.Method == http.MethodPost {
		if z.onCreate != nil {
			z.onCreate()
		}
		return answer(http.StatusCreated, `{"id":83746522,"join_url":"https://zoom.us/j/83746522"}`)
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	z.deletes = append(z.deletes, r.Method+" "+r.URL.Path)
	status := http.StatusNoContent
	if len(z.statuses) > 0 {
		status, z.statuses = z.statuses[0], z.statuses[1:]
	}
	return answer(status, "")
}

func (z *fakeZoom) deletions() []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	return append([]string(nil), z.deletes...)
}

// newZoomFixture has booking bk-1 at a host who connected Zoom, whose API is z.
func newZoomFixture(t *testing.T, z *fakeZoom) *inviteFixture {
	t.Helper()
	// The Zoom client takes its transport from here.
	orig := http.DefaultTransport
	http.DefaultTransport = z
	t.Cleanup(func() { http.DefaultTransport = orig })

	f := newInviteFixture(t, false)
	hostID := seedUnpaid(t, f)
	key := strings.Repeat("ab", 32)
	zc, err := zoom.New(f.h.db, "client", "secret", "http://localhost/zoom/callback", key)
	if err != nil {
		t.Fatal(err)
	}
	f.h.SetZoom(zc)
	k, err := secret.ParseKey(key)
	if err != nil {
		t.Fatal(err)
	}
	token, err := secret.Encrypt(k, "access")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.db.Exec(`UPDATE bookings SET payment_status = 'none'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.db.Exec(`INSERT INTO zoom_connections (user_id, access_token_enc, expiry_at) VALUES (?, ?, '2999-01-01T00:00:00Z')`, hostID, token); err != nil {
		t.Fatal(err)
	}
	return f
}

// Zoom can be out of reach when a booking is cancelled. The meeting is still deleted later, and
// its id cleared once it is gone.
func TestCancel_zoomMeetingIsDeletedOnALaterAttempt(t *testing.T) {
	z := &fakeZoom{statuses: []int{500, 500}}
	f := newZoomFixture(t, z)
	if _, err := f.h.db.Exec(`UPDATE bookings SET zoom_meeting_id = '83746522'`); err != nil {
		t.Fatal(err)
	}
	if err := f.h.bookingSvc.CancelByID(t.Context(), "bk-1", "changed plans"); err != nil {
		t.Fatal(err)
	}
	b, err := f.h.bookingSvc.Get(t.Context(), "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	f.h.cancelSideEffects(*b)

	for range 4 {
		f.pollJobs(t, "zoom.delete", f.h.JobDeleteZoomMeeting)
	}
	const del = "DELETE /v2/meetings/83746522"
	if got := strings.Join(z.deletions(), ", "); got != del+", "+del+", "+del {
		t.Errorf("calls = %q, want three attempts to delete the meeting", got)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM bookings WHERE zoom_meeting_id != ''`); n != 0 {
		t.Error("the id of the deleted meeting is still on the booking")
	}
}

// A booking can be cancelled while its meeting is being created. That cancellation finds no
// meeting, so the creation has to have it deleted.
func TestCancel_whileTheZoomMeetingIsCreated(t *testing.T) {
	z := &fakeZoom{}
	f := newZoomFixture(t, z)
	b, err := f.h.bookingSvc.Get(t.Context(), "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	z.onCreate = func() {
		if err := f.h.bookingSvc.CancelByID(t.Context(), "bk-1", "changed plans"); err != nil {
			t.Error(err)
			return
		}
		f.h.cancelSideEffects(*b)
	}
	f.h.dispatchBookingConfirmation(b, bookingConfirmationInput{EventTypeName: "Paid", EventTypeSlug: "paid",
		LocationType: "zoom", OrganizerName: "Guest", OrganizerEmail: inviteBookerEmail, OrganizerTimezone: "UTC"})

	f.pollJobs(t, "zoom.delete", f.h.JobDeleteZoomMeeting)
	if got := z.deletions(); len(got) != 1 {
		t.Errorf("calls = %v, want the meeting deleted once", got)
	}
}

// The booking can even be deleted by then. No row is left to keep the meeting's id, so the job
// has to know it.
func TestDelete_whileTheZoomMeetingIsCreated(t *testing.T) {
	z := &fakeZoom{statuses: []int{500}}
	f := newZoomFixture(t, z)
	b, err := f.h.bookingSvc.Get(t.Context(), "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	z.onCreate = func() {
		if err := f.h.bookingSvc.CancelByID(t.Context(), "bk-1", "changed plans"); err != nil {
			t.Error(err)
		}
		if err := f.h.bookingSvc.Delete(t.Context(), "bk-1", time.Now().UTC()); err != nil {
			t.Error(err)
		}
	}
	f.h.dispatchBookingConfirmation(b, bookingConfirmationInput{EventTypeName: "Paid", EventTypeSlug: "paid",
		LocationType: "zoom", OrganizerName: "Guest", OrganizerEmail: inviteBookerEmail, OrganizerTimezone: "UTC"})

	for range 3 {
		f.pollJobs(t, "zoom.delete", f.h.JobDeleteZoomMeeting)
	}
	const del = "DELETE /v2/meetings/83746522"
	if got := strings.Join(z.deletions(), ", "); got != del+", "+del {
		t.Errorf("calls = %q, want two attempts to delete the meeting", got)
	}
}
