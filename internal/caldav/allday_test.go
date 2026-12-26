package caldav

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/slots"
)

// eventServer is a CalDAV calendar holding one event, given as its DTSTART and later
// lines. Like a real server it only returns the event when it overlaps the REPORT's
// time-range, and it reads a DATE or floating value as UTC, which RFC 4791 section 9.9
// allows when the calendar states no timezone of its own.
func eventServer(t *testing.T, start, end time.Time, lines string) *httptest.Server {
	t.Helper()
	ranges := regexp.MustCompile(`<C:time-range start="(\w+)" end="(\w+)"/>`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m := ranges.FindStringSubmatch(string(body))
		if r.Method != "REPORT" || m == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		from, _ := time.Parse("20060102T150405Z", m[1])
		to, _ := time.Parse("20060102T150405Z", m[2])
		w.WriteHeader(http.StatusMultiStatus)
		inner := ""
		if start.Before(to) && end.After(from) {
			inner = `<d:response><d:href>/cal/ev.ics</d:href><d:propstat><d:prop><c:calendar-data>BEGIN:VCALENDAR
BEGIN:VEVENT
UID:e@x
` + lines + `
END:VEVENT
END:VCALENDAR</c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
		}
		io.WriteString(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">`+inner+`</d:multistatus>`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// An all-day event is a day on the host's calendar, not a UTC day: read as UTC it blocked
// the afternoon before a day off in California and offered the last hour of the day off
// itself, and the mirror of that east of UTC. A floating time is the host's wall
// clock for the same reason.
func TestFreeBusy_allDayAndFloatingEventsAreInTheHostsZone(t *testing.T) {
	utc := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name, zone, lines string
		// The event as the server reads it, to decide whether the time-range matches.
		srvFrom, srvTo time.Time
		// The busy interval expected, in the host's zone.
		wantFrom, wantTo string
	}{
		{"west of UTC", "America/Los_Angeles", "DTSTART;VALUE=DATE:20260310\nDTEND;VALUE=DATE:20260311",
			utc(2026, 3, 10, 0), utc(2026, 3, 11, 0), "2026-03-10 00:00", "2026-03-11 00:00"},
		{"east of UTC", "Asia/Tokyo", "DTSTART;VALUE=DATE:20260310\nDTEND;VALUE=DATE:20260311",
			utc(2026, 3, 10, 0), utc(2026, 3, 11, 0), "2026-03-10 00:00", "2026-03-11 00:00"},
		{"furthest east", "Pacific/Kiritimati", "DTSTART;VALUE=DATE:20260310",
			utc(2026, 3, 10, 0), utc(2026, 3, 11, 0), "2026-03-10 00:00", "2026-03-11 00:00"},
		{"furthest west", "Pacific/Pago_Pago", "DTSTART;VALUE=DATE:20260310",
			utc(2026, 3, 10, 0), utc(2026, 3, 11, 0), "2026-03-10 00:00", "2026-03-11 00:00"},
		// 2026-03-08 has 23 hours in New York and 2026-11-01 has 25.
		{"short day, no end", "America/New_York", "DTSTART;VALUE=DATE:20260308",
			utc(2026, 3, 8, 0), utc(2026, 3, 9, 0), "2026-03-08 00:00", "2026-03-09 00:00"},
		{"long day, no end", "America/New_York", "DTSTART;VALUE=DATE:20261101",
			utc(2026, 11, 1, 0), utc(2026, 11, 2, 0), "2026-11-01 00:00", "2026-11-02 00:00"},
		{"floating time", "America/Los_Angeles", "DTSTART:20260310T160000\nDTEND:20260310T170000",
			utc(2026, 3, 10, 16), utc(2026, 3, 10, 17), "2026-03-10 16:00", "2026-03-10 17:00"},
		// The server may read the event in a zone 25 hours away from the host's.
		{"west host, server furthest east", "Pacific/Pago_Pago", "DTSTART;VALUE=DATE:20260310",
			utc(2026, 3, 9, 10), utc(2026, 3, 10, 10), "2026-03-10 00:00", "2026-03-11 00:00"},
		{"east host, server furthest west", "Pacific/Kiritimati", "DTSTART;VALUE=DATE:20260310",
			utc(2026, 3, 10, 11), utc(2026, 3, 11, 11), "2026-03-10 00:00", "2026-03-11 00:00"},
		// Midnight does not exist on 2027-09-05 in Santiago: the day starts at 01:00.
		{"day without a midnight", "America/Santiago", "DTSTART;VALUE=DATE:20270905",
			utc(2027, 9, 5, 0), utc(2027, 9, 6, 0), "2027-09-05 01:00", "2027-09-06 00:00"},
		{"day before one without a midnight", "America/Santiago", "DTSTART;VALUE=DATE:20270904",
			utc(2027, 9, 4, 0), utc(2027, 9, 5, 0), "2027-09-04 00:00", "2027-09-05 01:00"},
		{"unknown host zone falls back to UTC", "Mars/Olympus", "DTSTART;VALUE=DATE:20260310",
			utc(2026, 3, 10, 0), utc(2026, 3, 11, 0), "2026-03-10 00:00", "2026-03-11 00:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t)
			ctx := context.Background()
			seedUser(t, c.db, "u1")
			if _, err := c.db.Exec(`UPDATE users SET iana_timezone = ? WHERE id = 'u1'`, tc.zone); err != nil {
				t.Fatal(err)
			}
			srv := eventServer(t, tc.srvFrom, tc.srvTo, tc.lines)
			seedConnection(t, c, "u1", srv.URL+"/cal/")

			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				loc = time.UTC
			}
			at := func(s string) time.Time {
				v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			from, to := at(tc.wantFrom), at(tc.wantTo)

			// One hour at a time, the way a booking is re-checked: the hours just inside
			// each end of the event are busy, and the ones just outside are not.
			for _, probe := range []struct {
				name  string
				start time.Time
				busy  bool
			}{
				{"the hour before", from.Add(-time.Hour), false},
				{"the first hour", from, true},
				{"the last hour", to.Add(-time.Hour), true},
				{"the hour after", to, false},
			} {
				got, err := c.FreeBusy(ctx, "u1", probe.start, probe.start.Add(time.Hour))
				if err != nil {
					t.Fatalf("%s: FreeBusy: %v", probe.name, err)
				}
				if !probe.busy {
					if len(got) != 0 {
						t.Errorf("%s is busy: %v", probe.name, got)
					}
					continue
				}
				if want := (slots.Interval{Start: from.UTC(), End: to.UTC()}); len(got) != 1 || got[0] != want {
					t.Errorf("%s: busy %v; want [%v]", probe.name, got, want)
				}
			}
		})
	}
}

// seedConnection stores a CalDAV connection for userID bound to calURL.
func seedConnection(t *testing.T, c *Client, userID, calURL string) {
	t.Helper()
	enc, err := c.encrypt([]byte("app-pw"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.Exec(`
		INSERT INTO calendar_connections
		    (id, user_id, provider, account_email, access_token_enc, calendar_id,
		     check_conflicts, is_destination, created_at)
		VALUES (?, ?, 'caldav', 'u@x.test', ?, ?, 1, 1, '2026-01-01T00:00:00Z')`,
		"conn-"+userID, userID, enc, calURL); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}
