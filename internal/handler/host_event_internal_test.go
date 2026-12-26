package handler

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
)

// slowProvider answers a create only after the caller's time is up, as a calendar server can:
// the event exists, and the caller has no time left to write that down.
type slowProvider struct{ *deletingProvider }

func (p slowProvider) CreateEvent(ctx context.Context, userID string, params calendar.CreateEventParams) (string, string, string, error) {
	<-ctx.Done()
	return p.deletingProvider.CreateEvent(ctx, userID, params)
}

// The id of an event is saved even when creating it took all the time there was. It used to be
// lost, and the next sweep created the event again.
func TestDispatch_savesAnEventThatTookAllTheTime(t *testing.T) {
	orig := dispatchCalendarBudget
	dispatchCalendarBudget = 200 * time.Millisecond
	t.Cleanup(func() { dispatchCalendarBudget = orig })

	f := newInviteFixture(t, false)
	svc := calendar.NewService(f.h.db)
	svc.Register(slowProvider{&deletingProvider{inviteProvider: f.cal}})
	f.h.SetCalendar(svc)
	if rec := f.createEventType(t, "intro", "calendar"); rec.Code != http.StatusCreated {
		t.Fatalf("create event type: %d: %s", rec.Code, rec.Body.String())
	}
	f.book(t, "intro")

	if n := f.count(t, `SELECT COUNT(*) FROM booking_hosts bh JOIN bookings b ON b.id = bh.booking_id
		WHERE bh.external_event_id = 'evt-1' AND bh.external_calendar_id = 'primary' AND b.external_event_id = 'evt-1'`); n != 1 {
		t.Errorf("the event is not saved on the booking and its host")
	}
}

// If one of the two rows cannot be written, neither is, and the event is deleted again. The next
// sweep then creates it once, instead of a second time.
func TestReconcileCreations_unsavedEventIsDeleted(t *testing.T) {
	for _, table := range []string{"bookings", "booking_hosts"} {
		t.Run(table, func(t *testing.T) {
			f, p, _, hostID := newReassignFixture(t)
			for _, q := range []string{
				`UPDATE booking_hosts SET external_event_id = NULL`,
				`UPDATE bookings SET external_event_id = NULL, created_at = '2026-01-01T00:00:00Z'`,
				fmt.Sprintf(`CREATE TRIGGER no_event BEFORE UPDATE OF external_event_id ON %s
					BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`, table),
			} {
				if _, err := f.h.db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}

			f.h.reconcileCalendar()
			if got := p.deletions(); len(got) != 1 || got[0] != hostID+" primary evt-2" {
				t.Errorf("deleted %v, want the event that could not be saved", got)
			}
			if n := f.count(t, `SELECT (SELECT COUNT(*) FROM booking_hosts WHERE COALESCE(external_event_id, '') != '')
				+ (SELECT COUNT(*) FROM bookings WHERE COALESCE(external_event_id, '') != '')`); n != 0 {
				t.Errorf("the deleted event is still saved in %d of the two places", n)
			}

			if _, err := f.h.db.Exec(`DROP TRIGGER no_event`); err != nil {
				t.Fatal(err)
			}
			f.h.reconcileCalendar()
			f.h.reconcileCalendar()
			if left := len(f.cal.events()) - len(p.deletions()); left != 2 { // evt-1, forgotten by the setup, and one more
				t.Errorf("%d events on the calendar, want 2", left)
			}
		})
	}
}
