package caldav

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/calnode/calnode/internal/slots"
)

// calendarQuery is the REPORT body: fetch the calendar-data for every VEVENT overlapping the
// window, asking the server to EXPAND recurrences into concrete instances (<C:expand>) so we
// never have to interpret RRULE client-side.
const calendarQueryTmpl = `<?xml version="1.0" encoding="utf-8"?>
<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">
  <D:prop>
    <C:calendar-data>
      <C:expand start="%[1]s" end="%[2]s"/>
    </C:calendar-data>
  </D:prop>
  <C:filter>
    <C:comp-filter name="VCALENDAR">
      <C:comp-filter name="VEVENT">
        <C:time-range start="%[1]s" end="%[2]s"/>
      </C:comp-filter>
    </C:comp-filter>
  </C:filter>
</C:calendar-query>`

// FreeBusy returns the union of busy intervals across every CalDAV account the user has
// connected with check_conflicts = 1. Each account is queried with a CalDAV calendar-query
// REPORT; transparent and cancelled events don't block.
func (c *Client) FreeBusy(ctx context.Context, userID string, from, to time.Time) ([]slots.Interval, error) {
	conns, err := c.conflictConns(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(conns) == 0 {
		return nil, nil
	}
	loc, err := c.userLocation(ctx, userID)
	if err != nil {
		return nil, err
	}
	// Wider than asked. The server matches all-day and floating events against the range in a
	// zone of its own choosing (RFC 4791 section 9.9), up to 26 hours from the host's.
	// freeBusyForConn drops what turns out not to overlap.
	body := fmt.Sprintf(calendarQueryTmpl, icsUTC(from.Add(-26*time.Hour)), icsUTC(to.Add(26*time.Hour)))
	window := slots.Interval{Start: from, End: to}
	var out []slots.Interval
	for _, cn := range conns {
		iv, err := c.freeBusyForConn(ctx, cn, body, window, loc)
		if err != nil {
			return nil, err
		}
		out = append(out, iv...)
	}
	return out, nil
}

// userLocation is the user's timezone, which all-day and floating events are read in. An
// unknown zone counts as UTC, as it does for the user's working hours.
func (c *Client) userLocation(ctx context.Context, userID string) (*time.Location, error) {
	var zone string
	if err := c.db.QueryRowContext(ctx,
		`SELECT iana_timezone FROM users WHERE id = ?`, userID).Scan(&zone); err != nil {
		return nil, fmt.Errorf("caldav: load user timezone: %w", err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.UTC, nil
	}
	return loc, nil
}

// freeBusyForConn runs the REPORT against one calendar collection and parses the busy
// intervals that overlap window.
func (c *Client) freeBusyForConn(ctx context.Context, cn conn, body string, window slots.Interval, loc *time.Location) ([]slots.Interval, error) {
	status, b, _, err := c.do(ctx, "REPORT", cn.calURL, cn.username, cn.password, "1", body)
	if err != nil {
		return nil, err
	}
	if status != http.StatusMultiStatus && status != http.StatusOK {
		// calURL included: without it, a 404 (e.g. a stale collection or a
		// case-mismatched username mapping to a different principal) is
		// diagnosable only by replaying the request by hand.
		return nil, fmt.Errorf("caldav: REPORT %s returned status %d", cn.calURL, status)
	}
	var ms msMultistatus
	if err := xml.Unmarshal(b, &ms); err != nil {
		return nil, fmt.Errorf("caldav: parse REPORT response from %s: %w", cn.calURL, err)
	}
	var out []slots.Interval
	for _, r := range ms.Responses {
		data := strings.TrimSpace(r.okProp().CalendarData)
		if data == "" {
			continue
		}
		for _, ev := range parseVEvents(data, loc) {
			if ev.transparent || ev.cancelled || ev.start.IsZero() || !ev.end.After(ev.start) {
				continue
			}
			if !ev.start.Before(window.End) || !ev.end.After(window.Start) {
				continue
			}
			out = append(out, slots.Interval{Start: ev.start.UTC(), End: ev.end.UTC()})
		}
	}
	return out, nil
}

// icsUTC formats a time as an iCalendar UTC timestamp (20060102T150405Z).
func icsUTC(t time.Time) string {
	return t.UTC().Format("20060102T150405Z")
}
