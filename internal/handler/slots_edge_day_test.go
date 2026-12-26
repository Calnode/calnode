package handler_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/slots"
)

// setHostZone moves the workspace's host to zone.
func setHostZone(t *testing.T, database *sql.DB, userID, zone string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatalf("load %s: %v", zone, err)
	}
	calendarCheckExec(t, database, `UPDATE users SET iana_timezone = ? WHERE id = ?`, zone, userID)
	return loc
}

// A host's local day can start or end up to 14 hours away from the UTC day of the same
// date. External free/busy has to be read for the host's day, or the slots page offers a
// time the host's calendar blocks and the booking is then refused.
func TestGetSlots_externalBusyOnTheHostsEdgeHours(t *testing.T) {
	for _, tc := range []struct {
		name, zone    string
		hour          int // the event is at hour:00-hour:30, host time, on the requested day
		before, after int
		probe         time.Duration // start probed, relative to the event's start
	}{
		{"morning, far east", "Pacific/Auckland", 9, 0, 0, 0},
		{"first hour, furthest east", "Pacific/Kiritimati", 0, 0, 0, 0},
		{"late afternoon, far west", "America/Los_Angeles", 16, 0, 0, 0},
		{"last hour, furthest west", "Pacific/Pago_Pago", 23, 0, 0, 0},
		// The event is on the day before the one asked for, and its after buffer reaches
		// into it; and the same at the other end with the before buffer.
		{"after buffer from the previous day", "Pacific/Auckland", -1, 0, 60, time.Hour},
		{"before buffer from the next day", "America/Los_Angeles", 24, 60, 0, -time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, database, key, owner := setupWorkspaceWithDB(t)
			slug, etID := seedEventTypeHTTP(t, h, key)
			loc := setHostZone(t, database, owner, tc.zone)
			calendarCheckExec(t, database, `UPDATE event_types SET buffer_before_minutes = ?, buffer_after_minutes = ? WHERE id = ?`, tc.before, tc.after, etID)

			day := time.Now().In(loc).AddDate(0, 0, 10)
			event := time.Date(day.Year(), day.Month(), day.Day(), tc.hour, 0, 0, 0, loc)
			provider := &conflictCalendar{name: "google", busy: map[string][]slots.Interval{}}
			svc := calendar.NewService(database)
			svc.Register(provider)
			h.SetCalendar(svc)

			ds := day.Format("2006-01-02")
			query := "?from=" + ds + "&to=" + ds + "&tz=" + tc.zone
			probe := event.Add(tc.probe)
			if !offeredAt(t, getSlots(t, h, slug, query), probe) {
				t.Fatalf("%s is not offered with an empty calendar, so this proves nothing", probe)
			}
			provider.busy[owner] = []slots.Interval{{Start: event, End: event.Add(30 * time.Minute)}}
			if offeredAt(t, getSlots(t, h, slug, query), probe) {
				t.Errorf("%s is offered although the calendar event at %s blocks it", probe, event)
			}
		})
	}
}
