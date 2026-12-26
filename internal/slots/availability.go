package slots

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// AvailabilityRule is a recurring weekly rule in the host's local wall-clock time.
// DayOfWeek follows Go's time.Weekday: 0=Sunday … 6=Saturday.
type AvailabilityRule struct {
	DayOfWeek time.Weekday
	StartTime string // "HH:MM"
	EndTime   string // "HH:MM"
}

// Validate reports whether both times can be read. A rule that fails it makes resolveDay
// return an error for every date on its weekday.
func (r AvailabilityRule) Validate() error {
	_, err := wallClockInterval(time.UTC, time.Time{}, r.StartTime, r.EndTime)
	return err
}

// AvailabilityOverride replaces weekly rules for a specific local date.
// When IsAvailable is false the entire day is blocked.
// When true, StartTime/EndTime define custom hours for that day.
type AvailabilityOverride struct {
	// Date is the host-local calendar date this override applies to.
	// Only Year/Month/Day are significant; time component is ignored.
	Date        time.Time
	IsAvailable bool
	StartTime   string // "HH:MM"; only used when IsAvailable
	EndTime     string // "HH:MM"; only used when IsAvailable
}

// ResolveDayWindows is resolveDay exported for callers outside this package that need
// to check a single candidate interval against a host's configured hours without
// running the full Generate pipeline (e.g. validating a booking-creation request's
// start_at actually falls within the host's availability, independent of the
// external-calendar free/busy fetch Generate also does).
func ResolveDayWindows(loc *time.Location, date time.Time, rules []AvailabilityRule, overrides []AvailabilityOverride) ([]Interval, error) {
	return resolveDay(loc, date, rules, overrides)
}

// resolveDay returns the UTC availability windows for a single host on a single
// calendar date, handling date-specific overrides and resolving wall-clock rules
// to UTC per-date so DST transitions are correct (§6.3).
//
// date should be a UTC midnight representing the calendar date to evaluate.
func resolveDay(loc *time.Location, date time.Time, rules []AvailabilityRule, overrides []AvailabilityOverride) ([]Interval, error) {
	// A date override takes priority over weekly rules. A date may carry several
	// custom-hours blocks (#95); a blocking override wins over customs on the same
	// date (write-time exclusivity keeps that combination rare, but resolve-time
	// priority keeps it deterministic regardless).
	var windows []Interval
	matched := false
	for _, ov := range overrides {
		if !sameLocalDate(ov.Date, date, loc) {
			continue
		}
		matched = true
		if !ov.IsAvailable {
			return nil, nil // full day blocked
		}
		iv, err := wallClockInterval(loc, date, ov.StartTime, ov.EndTime)
		if err != nil {
			return nil, fmt.Errorf("override on %s: %w", date.Format("2006-01-02"), err)
		}
		if !iv.IsEmpty() {
			windows = append(windows, iv)
		}
	}
	if matched {
		return windows, nil
	}

	// No override: apply all matching weekly rules.
	// Use the UTC weekday of the iteration date, which matches the UTC date
	// components passed to parseWallClock.  Both must agree: the weekday pick
	// and the date.Year/Month/Day used to build the wall-clock time must
	// refer to the same calendar date.
	localWeekday := date.Weekday()

	for _, r := range rules {
		if r.DayOfWeek != localWeekday {
			continue
		}
		iv, err := wallClockInterval(loc, date, r.StartTime, r.EndTime)
		if err != nil {
			return nil, fmt.Errorf("rule %v %s-%s: %w", r.DayOfWeek, r.StartTime, r.EndTime, err)
		}
		if !iv.IsEmpty() {
			windows = append(windows, iv)
		}
	}
	return windows, nil
}

// wallClockInterval converts two "HH:MM" strings on a specific date in loc to
// a UTC Interval.  This is the per-date DST resolution step (§6.3): the same
// wall-clock time maps to different UTC instants across a DST boundary.
func wallClockInterval(loc *time.Location, date time.Time, startHHMM, endHHMM string) (Interval, error) {
	start, err := parseWallClock(loc, date, startHHMM)
	if err != nil {
		return Interval{}, fmt.Errorf("start: %w", err)
	}
	end, err := parseWallClock(loc, date, endHHMM)
	if err != nil {
		return Interval{}, fmt.Errorf("end: %w", err)
	}
	return Interval{Start: start, End: end}, nil
}

// StartOfDay returns the moment the calendar date begins in loc.  That is midnight,
// or the moment the clocks change where they skip it.
func StartOfDay(loc *time.Location, year int, month time.Month, day int) time.Time {
	return wallClock(loc, year, month, day, 0, 0)
}

// wallClock is time.Date, except that a moment the clocks skip becomes the one at
// which they change.  time.Date answers those with a time on either side of the
// gap, so the change is the end or the start of the zone it answered in.
func wallClock(loc *time.Location, year int, month time.Month, day, hour, min int) time.Time {
	t := time.Date(year, month, day, hour, min, 0, 0, loc)
	_, offset := t.Zone()
	shown := t.Add(time.Duration(offset) * time.Second)
	asked := time.Date(year, month, day, hour, min, 0, 0, time.UTC)
	start, end := t.ZoneBounds()
	switch {
	case shown.Before(asked):
		return end
	case shown.After(asked):
		return start
	}
	return t
}

// parseWallClock converts "HH:MM" on a given calendar date in loc to a UTC
// time.Time.  wallClock handles the DST transition: it creates the correct UTC
// instant for that wall-clock moment.
func parseWallClock(loc *time.Location, date time.Time, hhmm string) (time.Time, error) {
	parts := strings.SplitN(hhmm, ":", 2)
	if len(parts) != 2 {
		return time.Time{}, fmt.Errorf("invalid time %q: want HH:MM", hhmm)
	}
	hour, err := strconv.Atoi(parts[0])
	if err != nil || hour < 0 || hour > 23 {
		return time.Time{}, fmt.Errorf("invalid hour in %q", hhmm)
	}
	min, err := strconv.Atoi(parts[1])
	if err != nil || min < 0 || min > 59 {
		return time.Time{}, fmt.Errorf("invalid minute in %q", hhmm)
	}
	// Use the UTC year/month/day of the iteration date, but interpret the
	// hour:min in the host's timezone.  This is exactly what §6.3 requires:
	// per-date UTC resolution.
	return wallClock(loc, date.Year(), date.Month(), date.Day(), hour, min).UTC(), nil
}

// sameLocalDate reports whether two times fall on the same calendar date
// when viewed in loc.  Used to match availability overrides.
func sameLocalDate(a, b time.Time, loc *time.Location) bool {
	ay, am, ad := a.In(loc).Date()
	by, bm, bd := b.In(loc).Date()
	return ay == by && am == bm && ad == bd
}
