package caldav

import (
	"strings"
	"time"
)

// icsEvent is the minimal slice of a VEVENT we need for conflict checking.
type icsEvent struct {
	start, end  time.Time
	transparent bool // TRANSP:TRANSPARENT — does not block time
	cancelled   bool // STATUS:CANCELLED
}

// parseVEvents extracts the VEVENT components from a VCALENDAR body, pulling DTSTART/DTEND
// (or DURATION) into concrete times. It is deliberately small: it does NOT expand RRULEs —
// FreeBusy asks the server to expand recurrence (CalDAV <C:expand>), so the events handed
// here are already concrete instances. Unparseable events are skipped. loc is the zone of the
// values that name none (see parseICSTime).
func parseVEvents(data string, loc *time.Location) []icsEvent {
	lines := unfold(data)
	var out []icsEvent
	var cur *icsEvent
	var startDate bool
	// DURATION counts from DTSTART, which may come after it, so it is kept until the end.
	var days int
	var exact time.Duration
	var hasDuration bool
	// A component inside the event, such as a VALARM, has properties of its own.
	var nested int
	for _, ln := range lines {
		name, params, value := splitLine(ln)
		upper := strings.ToUpper(name)
		switch upper {
		case "BEGIN":
			if strings.EqualFold(value, "VEVENT") {
				cur = &icsEvent{}
				startDate, hasDuration = false, false
				days, exact, nested = 0, 0, 0
			} else if cur != nil {
				nested++
			}
		case "END":
			if strings.EqualFold(value, "VEVENT") && cur != nil {
				if cur.end.IsZero() && !cur.start.IsZero() {
					// Without a duration either: all-day → the next midnight, timed → same as start.
					if startDate && !hasDuration {
						days = 1
					}
					y, m, d := cur.start.Date()
					hour, min, sec := cur.start.Clock()
					if startDate { // not 0 on a day whose midnight the clocks skip
						hour = 0
					}
					cur.end = localTime(y, m, d+days, hour, min, sec, cur.start.Location()).Add(exact)
				}
				out = append(out, *cur)
				cur = nil
			} else if nested > 0 {
				nested--
			}
		default:
			if cur == nil || nested > 0 {
				continue
			}
			switch upper {
			case "DTSTART":
				if t, isDate, ok := parseICSTime(params, value, loc); ok {
					cur.start = t
					startDate = isDate
				}
			case "DTEND":
				if t, _, ok := parseICSTime(params, value, loc); ok {
					cur.end = t
				}
			case "DURATION":
				if d, e, ok := parseICSDuration(value); ok {
					days, exact, hasDuration = d, e, true
				}
			case "TRANSP":
				cur.transparent = strings.EqualFold(strings.TrimSpace(value), "TRANSPARENT")
			case "STATUS":
				cur.cancelled = strings.EqualFold(strings.TrimSpace(value), "CANCELLED")
			}
		}
	}
	return out
}

// localTime is time.Date, except for a clock time that a DST change skips or repeats, where
// time.Date picks either answer. RFC 5545 section 3.3.5 reads a skipped one with the UTC
// offset from before the gap, so 02:30 on the day New York skips 02:00 to 03:00 is 03:30, and
// takes the first of the two when the clock time occurs twice.
func localTime(year int, month time.Month, day, hour, min, sec int, loc *time.Location) time.Time {
	t := time.Date(year, month, day, hour, min, sec, 0, loc)
	wall := time.Date(year, month, day, hour, min, sec, 0, time.UTC)
	_, offset := t.Zone()
	// A result that shows an earlier clock time than asked for lies before the gap, so its
	// offset is the one to use.
	if before := wall.Add(-time.Duration(offset) * time.Second); before.After(t) {
		return before.In(loc)
	}
	// Read with the offset from before the last change, a repeated clock time lies before it.
	if change, _ := t.ZoneBounds(); !change.IsZero() {
		_, offset := change.Add(-time.Second).Zone()
		if first := wall.Add(-time.Duration(offset) * time.Second); first.Before(change) {
			return first.In(loc)
		}
	}
	return t
}

// unfold joins RFC 5545 folded lines (a continuation line starts with a space or tab) and
// returns the logical lines.
func unfold(data string) []string {
	raw := strings.Split(strings.ReplaceAll(data, "\r\n", "\n"), "\n")
	var out []string
	for _, ln := range raw {
		if ln == "" {
			continue
		}
		if (ln[0] == ' ' || ln[0] == '\t') && len(out) > 0 {
			out[len(out)-1] += ln[1:]
			continue
		}
		out = append(out, ln)
	}
	return out
}

// splitLine splits a content line into (name, params, value): "DTSTART;TZID=X:200..." →
// ("DTSTART", {"TZID":"X"}, "200...").
func splitLine(ln string) (name string, params map[string]string, value string) {
	colon := strings.IndexByte(ln, ':')
	if colon < 0 {
		return ln, nil, ""
	}
	head, value := ln[:colon], ln[colon+1:]
	parts := strings.Split(head, ";")
	name = parts[0]
	params = map[string]string{}
	for _, p := range parts[1:] {
		if eq := strings.IndexByte(p, '='); eq >= 0 {
			params[strings.ToUpper(p[:eq])] = strings.Trim(p[eq+1:], `"`)
		}
	}
	return name, params, value
}

// parseICSTime parses an iCalendar date/date-time value, honouring VALUE=DATE and TZID.
// Returns (time, isDateOnly, ok). A date and a floating time (no Z, no TZID) mean the
// calendar's local day and wall clock, not UTC, so they are read in loc; so is a time whose
// TZID is not a zone we know. The result stays in the zone it was read in, so that days can
// be added to it.
func parseICSTime(params map[string]string, value string, loc *time.Location) (time.Time, bool, bool) {
	value = strings.TrimSpace(value)
	if strings.EqualFold(params["VALUE"], "DATE") || (len(value) == 8 && !strings.Contains(value, "T")) {
		t, err := time.Parse("20060102", value)
		if err != nil {
			return time.Time{}, false, false
		}
		return localTime(t.Year(), t.Month(), t.Day(), 0, 0, 0, loc), true, true
	}
	if strings.HasSuffix(value, "Z") {
		t, err := time.Parse("20060102T150405Z", value)
		if err != nil {
			return time.Time{}, false, false
		}
		return t.UTC(), false, true
	}
	// Local time, possibly with a TZID.
	if tz := params["TZID"]; tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	t, err := time.Parse("20060102T150405", value)
	if err != nil {
		return time.Time{}, false, false
	}
	return localTime(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), loc), false, true
}

// parseICSDuration parses an RFC 5545 duration like "PT1H30M", "P1D", "-PT15M". Weeks and
// days are calendar time, not always 24 hours long (DST), and are returned as days, apart
// from the exact hours, minutes and seconds (section 3.3.6).
func parseICSDuration(v string) (days int, exact time.Duration, ok bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, 0, false
	}
	neg := false
	if v[0] == '-' {
		neg = true
		v = v[1:]
	} else if v[0] == '+' {
		v = v[1:]
	}
	if len(v) == 0 || v[0] != 'P' {
		return 0, 0, false
	}
	v = v[1:]
	inTime := false
	num := ""
	for _, r := range v {
		switch {
		case r == 'T':
			inTime = true
		case r >= '0' && r <= '9':
			num += string(r)
		default:
			n := atoi(num)
			num = ""
			switch r {
			case 'W':
				days += 7 * n
			case 'D':
				days += n
			case 'H':
				exact += time.Duration(n) * time.Hour
			case 'M':
				if inTime {
					exact += time.Duration(n) * time.Minute
				}
			case 'S':
				exact += time.Duration(n) * time.Second
			default:
				return 0, 0, false
			}
		}
	}
	if neg {
		days, exact = -days, -exact
	}
	return days, exact, true
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return n
		}
		n = n*10 + int(r-'0')
	}
	return n
}
