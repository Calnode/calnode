package caldav

import (
	"testing"
	"time"
)

// In a DURATION, days and weeks are calendar time and keep the wall clock across a DST
// change; hours, minutes and seconds are exact (RFC 5545 section 3.3.6).
func TestParseVEvents_durationAcrossDST(t *testing.T) {
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-03-08 has 23 hours in New York and 2026-11-01 has 25.
	for _, tc := range []struct{ start, duration, want string }{
		{"DTSTART:20260307T120000", "P1D", "2026-03-08T12:00:00-04:00"},
		{"DTSTART:20260307T120000", "PT24H", "2026-03-08T13:00:00-04:00"},
		{"DTSTART:20260307T120000", "P1W", "2026-03-14T12:00:00-04:00"},
		{"DTSTART:20260307T120000", "P1DT2H", "2026-03-08T14:00:00-04:00"},
		{"DTSTART:20261031T120000", "P1D", "2026-11-01T12:00:00-05:00"},
		{"DTSTART:20261031T120000", "PT24H", "2026-11-01T11:00:00-05:00"},
		{"DTSTART;TZID=America/Los_Angeles:20260307T120000", "P1D", "2026-03-08T12:00:00-07:00"},
		{"DTSTART;TZID=Asia/Tokyo:20260307T120000", "P1D", "2026-03-08T12:00:00+09:00"},
		{"DTSTART:20260307T170000Z", "P1D", "2026-03-08T17:00:00Z"},
		{"DTSTART;VALUE=DATE:20260308", "P1D", "2026-03-09T00:00:00-04:00"},
	} {
		want, err := time.Parse(time.RFC3339, tc.want)
		if err != nil {
			t.Fatal(err)
		}
		got := parseVEvents("BEGIN:VEVENT\n"+tc.start+"\nDURATION:"+tc.duration+"\nEND:VEVENT", newYork)
		if len(got) != 1 || !got[0].end.Equal(want) {
			t.Errorf("%s for %s ends %v; want %s", tc.start, tc.duration, got, tc.want)
		}
	}
}

// RFC 5545 fixes no order for an event's properties, so DURATION may come before the start
// it counts from. New York goes to summer time on March 8, 2026: that day has 23 hours.
func TestParseVEvents_durationBeforeTheStart(t *testing.T) {
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, start, duration, from, to string }{
		{"timed", "DTSTART;TZID=America/New_York:20260308T013000", "PT1H", "2026-03-08T06:30:00Z", "2026-03-08T07:30:00Z"},
		{"timed, a day", "DTSTART;TZID=America/New_York:20260307T120000", "P1D", "2026-03-07T17:00:00Z", "2026-03-08T16:00:00Z"},
		{"timed, ending in the skipped hour", "DTSTART;TZID=America/New_York:20260307T023000", "P1D", "2026-03-07T07:30:00Z", "2026-03-08T07:30:00Z"},
		{"all day", "DTSTART;VALUE=DATE:20260307", "P2D", "2026-03-07T05:00:00Z", "2026-03-09T04:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for order, lines := range map[string]string{
				"duration first": "DURATION:" + tc.duration + "\n" + tc.start,
				"start first":    tc.start + "\nDURATION:" + tc.duration,
			} {
				got := parseVEvents("BEGIN:VEVENT\n"+lines+"\nEND:VEVENT", newYork)
				if len(got) != 1 {
					t.Fatalf("%s: got %d events; want 1", order, len(got))
				}
				from, to := got[0].start.UTC().Format(time.RFC3339), got[0].end.UTC().Format(time.RFC3339)
				if from != tc.from || to != tc.to {
					t.Errorf("%s: %s to %s; want %s to %s", order, from, to, tc.from, tc.to)
				}
			}
		})
	}
}

// A repeating alarm has a DURATION of its own: the pause between two alerts.
func TestParseVEvents_anAlarmsDurationIsNotTheEvents(t *testing.T) {
	alarm := "BEGIN:VALARM\nTRIGGER:-PT15M\nREPEAT:2\nDURATION:PT5M\nEND:VALARM\n"
	for name, body := range map[string]string{
		"after the end":    "DTSTART:20260601T090000Z\nDTEND:20260601T110000Z\n" + alarm,
		"before the start": alarm + "DTSTART:20260601T090000Z\nDURATION:PT2H\n",
	} {
		got := parseVEvents("BEGIN:VEVENT\n"+body+"END:VEVENT", time.UTC)
		if len(got) != 1 {
			t.Fatalf("%s: got %d events; want 1", name, len(got))
		}
		if length := got[0].end.Sub(got[0].start); length != 2*time.Hour {
			t.Errorf("%s: the event is %v long; want 2h", name, length)
		}
	}
}

// A clock time that the change to summer time skips is read with the UTC offset from before
// the change (RFC 5545 section 3.3.5), on either side of UTC.
func TestParseICSTime_skippedByTheClocks(t *testing.T) {
	for _, tc := range []struct{ zone, value, want string }{
		{"America/New_York", "20260308T013000", "2026-03-08T06:30:00Z"},
		{"America/New_York", "20260308T020000", "2026-03-08T07:00:00Z"},
		{"America/New_York", "20260308T023000", "2026-03-08T07:30:00Z"},
		{"America/New_York", "20260308T030000", "2026-03-08T07:00:00Z"},
		{"Europe/Berlin", "20260329T023000", "2026-03-29T01:30:00Z"},
		{"Australia/Lord_Howe", "20261004T021500", "2026-10-03T15:45:00Z"}, // half an hour
		{"America/Santiago", "20260906T003000", "2026-09-06T04:30:00Z"},    // at midnight
	} {
		got, isDate, ok := parseICSTime(map[string]string{"TZID": tc.zone}, tc.value, time.UTC)
		if !ok || isDate || got.UTC().Format(time.RFC3339) != tc.want {
			t.Errorf("%s %s = %s (date %v, ok %v); want %s", tc.zone, tc.value, got.UTC().Format(time.RFC3339), isDate, ok, tc.want)
		}
	}
}

// A clock time that occurs twice when summer time ends is the first of the two (RFC 5545
// section 3.3.5), on either side of UTC.
func TestParseICSTime_occursTwice(t *testing.T) {
	for _, tc := range []struct{ zone, value, want string }{
		{"Europe/Berlin", "20261025T013000", "2026-10-24T23:30:00Z"},
		{"Europe/Berlin", "20261025T020000", "2026-10-25T00:00:00Z"},
		{"Europe/Berlin", "20261025T023000", "2026-10-25T00:30:00Z"},
		{"Europe/Berlin", "20261025T030000", "2026-10-25T02:00:00Z"},
		{"America/New_York", "20261101T013000", "2026-11-01T05:30:00Z"},
		{"America/New_York", "20261101T020000", "2026-11-01T07:00:00Z"},
		{"Australia/Lord_Howe", "20260405T014500", "2026-04-04T14:45:00Z"}, // half an hour
		{"UTC", "20261025T023000", "2026-10-25T02:30:00Z"},
	} {
		got, _, ok := parseICSTime(map[string]string{"TZID": tc.zone}, tc.value, time.UTC)
		if !ok || got.UTC().Format(time.RFC3339) != tc.want {
			t.Errorf("%s %s = %s (ok %v); want %s", tc.zone, tc.value, got.UTC().Format(time.RFC3339), ok, tc.want)
		}
	}
}
