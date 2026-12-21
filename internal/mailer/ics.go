package mailer

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// BuildICS renders an RFC 5545 iCalendar for the booking using the given METHOD:
// "REQUEST" for a confirmation or reschedule, "CANCEL" to withdraw it. The UID is
// stable per booking so a calendar client matches the original REQUEST, its
// reschedule update, and the eventual CANCEL to the same event; d.ICSSequence must
// not decrease across that lifecycle (the handlers feed it updated_at's unix time).
//
// Attached when the host has no Google destination calendar (otherwise Google already
// invites the attendee and a second invite would duplicate it), and always when the
// booking's invites are sent by Calnode — then d.HideHostInInvite swaps the host out of
// ORGANIZER for the instance's sender identity.
func BuildICS(d BookingData, method string) []byte {
	status := "CONFIRMED"
	if method == "CANCEL" {
		status = "CANCELLED"
	}
	method = d.icsMethod(method)
	stamp := time.Now().UTC().Format(icsTimeLayout)

	var b strings.Builder
	writeICSLine(&b, "BEGIN:VCALENDAR")
	writeICSLine(&b, "VERSION:2.0")
	writeICSLine(&b, "PRODID:-//Calnode//Booking//EN")
	writeICSLine(&b, "CALSCALE:GREGORIAN")
	writeICSLine(&b, "METHOD:"+method)
	writeICSLine(&b, "BEGIN:VEVENT")
	writeICSLine(&b, "UID:"+d.BookingID+"@calnode")
	writeICSLine(&b, fmt.Sprintf("SEQUENCE:%d", d.ICSSequence))
	writeICSLine(&b, "DTSTAMP:"+stamp)
	writeICSLine(&b, "DTSTART:"+d.StartAt.UTC().Format(icsTimeLayout))
	writeICSLine(&b, "DTEND:"+d.EndAt.UTC().Format(icsTimeLayout))
	writeICSLine(&b, "SUMMARY:"+escapeICSText(d.EventTypeName))
	desc := d.Tf("email_booking_with", d.HostName)
	if d.ManageURL != "" {
		desc += "\n" + d.T("email_manage_this_booking") + " " + d.ManageURL
	}
	writeICSLine(&b, "DESCRIPTION:"+escapeICSText(desc))
	if d.LocationValue != "" {
		writeICSLine(&b, "LOCATION:"+escapeICSText(d.LocationValue))
	}
	orgName, orgEmail := d.HostName, d.HostEmail
	if d.HideHostInInvite {
		orgName, orgEmail = d.InviteOrganizerName, d.InviteOrganizerEmail
	}
	if orgEmail != "" {
		writeICSLine(&b, "ORGANIZER;CN="+escapeICSParam(orgName)+":mailto:"+orgEmail)
	}
	if d.OrganizerEmail != "" && !d.ICSWithoutAttendee {
		writeICSLine(&b, "ATTENDEE;CN="+escapeICSParam(d.OrganizerName)+";RSVP=TRUE:mailto:"+d.OrganizerEmail)
	}
	writeICSLine(&b, "STATUS:"+status)
	writeICSLine(&b, "END:VEVENT")
	writeICSLine(&b, "END:VCALENDAR")
	return []byte(b.String())
}

const icsTimeLayout = "20060102T150405Z"

// icsAttachment wraps BuildICS as an email attachment with the right calendar
// MIME type (the method param is what makes clients render the invite UI).
func icsAttachment(d BookingData, method string) Attachment {
	return Attachment{
		Filename:    "invite.ics",
		ContentType: "text/calendar; charset=utf-8; method=" + d.icsMethod(method),
		Content:     BuildICS(d, method),
	}
}

// icsMethod is the iTIP method actually sent. A copy without the attendee is a plain
// calendar entry, which is PUBLISH (RFC 5546 §3.2.1): REQUEST and CANCEL are addressed to
// attendees, and a client handed a REQUEST with none may try to invite them itself.
func (d BookingData) icsMethod(method string) string {
	if d.ICSWithoutAttendee {
		return "PUBLISH"
	}
	return method
}

// escapeICSText escapes a value for an iCalendar TEXT field (RFC 5545 §3.3.11).
func escapeICSText(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, ";", `\;`)
	s = strings.ReplaceAll(s, ",", `\,`)
	s = strings.ReplaceAll(s, "\r\n", `\n`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

// escapeICSParam quotes a property-parameter value (e.g. CN) so embedded spaces,
// commas, or colons can't break parsing. Double quotes aren't allowed inside a
// quoted param value, so they're stripped.
func escapeICSParam(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, "") + `"`
}

// writeICSLine appends a content line, folding it to ≤75 octets per RFC 5545 §3.1
// (continuation lines begin with a single space) and terminating with CRLF. Folds on
// octet boundaries but never inside a multi-octet UTF-8 character: names, locations and
// translated strings can hold any text.
func writeICSLine(b *strings.Builder, line string) {
	const max = 75
	rest := line
	for first := true; ; first = false {
		n := max
		if !first {
			b.WriteString(" ")
			n = max - 1 // leading space consumes one octet of the 75-octet budget
		}
		n = icsFoldCut(rest, n)
		b.WriteString(rest[:n])
		b.WriteString("\r\n")
		rest = rest[n:]
		if len(rest) == 0 {
			return
		}
	}
}

// icsFoldCut returns where to cut s so the piece is at most limit octets: limit, backed up
// to the start of a UTF-8 character. The scan stops after utf8.UTFMax-1 octets, as far as a
// valid character can need; text that is not valid UTF-8 can hold a longer run with no
// start byte, and that run is cut at the limit.
func icsFoldCut(s string, limit int) int {
	if len(s) <= limit {
		return len(s)
	}
	n := limit
	for back := 0; back < utf8.UTFMax-1 && !utf8.RuneStart(s[n]); back++ {
		n--
	}
	if !utf8.RuneStart(s[n]) {
		return limit
	}
	return n
}
