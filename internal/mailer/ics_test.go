package mailer

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBuildICS_request(t *testing.T) {
	d := testBookingData()
	d.ICSSequence = 0
	got := string(BuildICS(d, "REQUEST"))

	for _, want := range []string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "METHOD:REQUEST",
		"BEGIN:VEVENT", "UID:01J4TEST@calnode", "SEQUENCE:0",
		"DTSTART:20260615T090000Z", "DTEND:20260615T093000Z",
		"SUMMARY:30-Minute Call", "STATUS:CONFIRMED",
		"ORGANIZER;CN=\"Alice Host\":mailto:host@example.com",
		"ATTENDEE;CN=\"Bob Booker\";RSVP=TRUE:mailto:bob@example.com",
		"END:VEVENT", "END:VCALENDAR",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("ICS missing %q\n---\n%s", want, got)
		}
	}
	if !strings.HasSuffix(got, "END:VCALENDAR\r\n") {
		t.Error("ICS must use CRLF line endings")
	}
}

func TestBuildICS_cancel(t *testing.T) {
	d := testBookingData()
	got := string(BuildICS(d, "CANCEL"))
	if !strings.Contains(got, "METHOD:CANCEL") {
		t.Error("cancel ICS missing METHOD:CANCEL")
	}
	if !strings.Contains(got, "STATUS:CANCELLED") {
		t.Error("cancel ICS missing STATUS:CANCELLED")
	}
}

// A Calnode-sent invite exists to keep the host's address off the booker's calendar, so a
// missing sender identity must drop ORGANIZER, never quietly fall back to the host.
func TestBuildICS_hideHostNeverFallsBackToHost(t *testing.T) {
	d := testBookingData()
	d.HideHostInInvite = true
	d.InviteOrganizerName, d.InviteOrganizerEmail = "Team", "bookings@team.example"
	got := string(BuildICS(d, "REQUEST"))
	if !strings.Contains(got, `ORGANIZER;CN="Team":mailto:bookings@team.example`) {
		t.Errorf("ORGANIZER is not the instance sender:\n%s", got)
	}

	d.InviteOrganizerName, d.InviteOrganizerEmail = "", ""
	got = string(BuildICS(d, "REQUEST"))
	if strings.Contains(got, "ORGANIZER") || strings.Contains(got, d.HostEmail) {
		t.Errorf("with no sender identity the invite fell back to the host:\n%s", got)
	}
}

// A host's own copy of a Calnode-invited booking must never list the booker: a calendar
// client holding them as a guest could re-invite them from the host's own account.
func TestICSAttachment_withoutAttendeeIsPublish(t *testing.T) {
	d := testBookingData()
	d.ICSWithoutAttendee = true
	for _, method := range []string{"REQUEST", "CANCEL"} {
		a := icsAttachment(d, method)
		got := string(a.Content)
		if strings.Contains(got, "ATTENDEE") || strings.Contains(got, d.OrganizerEmail) {
			t.Errorf("%s: host copy lists the booker:\n%s", method, got)
		}
		if !strings.Contains(got, "METHOD:PUBLISH") || !strings.HasSuffix(a.ContentType, "method=PUBLISH") {
			t.Errorf("%s: attendee-less copy not sent as PUBLISH (content type %q):\n%s", method, a.ContentType, got)
		}
	}
	if got := string(BuildICS(d, "CANCEL")); !strings.Contains(got, "STATUS:CANCELLED") {
		t.Errorf("a cancelled host copy lost STATUS:CANCELLED:\n%s", got)
	}
}

func TestBuildICS_escapesText(t *testing.T) {
	d := testBookingData()
	d.EventTypeName = "Strategy, Planning; Q3"
	got := string(BuildICS(d, "REQUEST"))
	if !strings.Contains(got, `SUMMARY:Strategy\, Planning\; Q3`) {
		t.Errorf("commas/semicolons not escaped in SUMMARY:\n%s", got)
	}
}

func TestBuildICS_foldsLongLines(t *testing.T) {
	d := testBookingData()
	d.LocationValue = "https://meet.example.com/" + strings.Repeat("x", 200)
	got := string(BuildICS(d, "REQUEST"))
	for _, line := range strings.Split(got, "\r\n") {
		// Continuation lines start with a space; every physical line must be ≤75 octets.
		if len(line) > 75 {
			t.Errorf("unfolded line exceeds 75 octets (%d): %q", len(line), line)
		}
	}
	// And it must still rejoin to contain the full URL when unfolded.
	unfolded := strings.ReplaceAll(got, "\r\n ", "")
	if !strings.Contains(unfolded, d.LocationValue) {
		t.Error("folded LOCATION does not unfold back to the original URL")
	}
}

func TestSendConfirmationToAttendee_attachesICSWhenFlagged(t *testing.T) {
	cap := &captureMailer{}
	d := testBookingData()
	d.AttachICS = true
	if err := SendConfirmationToAttendee(context.Background(), cap, d); err != nil {
		t.Fatalf("send: %v", err)
	}
	msg := cap.all()[0]
	if len(msg.Attachments) != 1 {
		t.Fatalf("got %d attachments; want 1", len(msg.Attachments))
	}
	a := msg.Attachments[0]
	if a.Filename != "invite.ics" {
		t.Errorf("attachment filename = %q; want invite.ics", a.Filename)
	}
	if !strings.Contains(a.ContentType, "text/calendar") || !strings.Contains(a.ContentType, "method=REQUEST") {
		t.Errorf("attachment content-type = %q; want text/calendar method=REQUEST", a.ContentType)
	}
}

func TestSendConfirmationToAttendee_noICSByDefault(t *testing.T) {
	cap := &captureMailer{}
	if err := SendConfirmationToAttendee(context.Background(), cap, testBookingData()); err != nil {
		t.Fatalf("send: %v", err)
	}
	if n := len(cap.all()[0].Attachments); n != 0 {
		t.Errorf("got %d attachments; want 0 when AttachICS is false", n)
	}
}

func TestSendConfirmationToHost_attachesICSWhenFlagged(t *testing.T) {
	cap := &captureMailer{}
	d := testBookingData()
	d.AttachICS = true
	if err := SendConfirmationToHost(context.Background(), cap, d); err != nil {
		t.Fatalf("send: %v", err)
	}
	msg := cap.all()[0]
	if len(msg.Attachments) != 1 || msg.Attachments[0].Filename != "invite.ics" {
		t.Fatalf("host email should carry the invite.ics attachment; got %d", len(msg.Attachments))
	}
}

func TestBuildRaw_multipartWithICS(t *testing.T) {
	s := smtpForTest()
	d := testBookingData()
	d.AttachICS = true
	raw := string(mustBuildRaw(t, s, Message{
		To:          []string{"bob@example.com"},
		Subject:     "Booking confirmed",
		Text:        "body text",
		Attachments: []Attachment{icsAttachment(d, "REQUEST")},
	}))

	if !strings.Contains(raw, "Content-Type: multipart/mixed; boundary=") {
		t.Error("missing multipart/mixed content type")
	}
	if !strings.Contains(raw, "Content-Type: text/calendar; charset=utf-8; method=REQUEST") {
		t.Error("missing text/calendar part")
	}
	if !strings.Contains(raw, `Content-Disposition: attachment; filename="invite.ics"`) {
		t.Error("missing attachment disposition")
	}
	if !strings.Contains(raw, "body text") {
		t.Error("missing text body part")
	}
}

// icsLines folds line with writeICSLine and returns the physical lines, CRLF removed.
func icsLines(t *testing.T, line string) []string {
	t.Helper()
	var b strings.Builder
	writeICSLine(&b, line)
	out := b.String()
	if !strings.HasSuffix(out, "\r\n") {
		t.Fatalf("content line does not end in CRLF: %q", out)
	}
	return strings.Split(strings.TrimSuffix(out, "\r\n"), "\r\n")
}

// A fold never splits a multi-octet UTF-8 character (RFC 5545 §3.1), at the first fold or a
// continuation fold, and unfolding gives the line back.
func TestWriteICSLine_neverSplitsAUTF8Character(t *testing.T) {
	cases := map[string]string{
		// "é" is 2 octets: octets 75 and 76 of the line, astride the first fold.
		"two-octet at the first fold": "SUMMARY:" + strings.Repeat("a", 66) + "é" + "tail",
		// "€" is 3 octets, starting at octet 74.
		"three-octet at the first fold": "SUMMARY:" + strings.Repeat("a", 65) + "€" + "tail",
		// A 4-octet emoji astride the first fold, then one astride the next fold.
		"four-octet at two folds": "DESCRIPTION:" + strings.Repeat("a", 61) + "🎉" + strings.Repeat("c", 69) + "🎉" + "tail",
		// 76 octets ending in "é": the fold falls between its two octets.
		"76 octets, last character astride the limit": "SUMMARY:" + strings.Repeat("a", 66) + "é",
		"all multi-octet": "SUMMARY:" + strings.Repeat("Réunion à Montréal, ", 12),
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			parts := icsLines(t, line)
			if len(parts) < 2 {
				t.Fatalf("a %d-octet line was not folded", len(line))
			}
			for i, p := range parts {
				if len(p) > 75 {
					t.Errorf("line %d is %d octets, over the RFC 5545 limit of 75", i, len(p))
				}
				if !utf8.ValidString(p) {
					t.Errorf("line %d splits a UTF-8 character: %q", i, p)
				}
				if i > 0 && !strings.HasPrefix(p, " ") {
					t.Errorf("continuation line %d does not begin with a space: %q", i, p)
				}
			}
			if un := joinICSLines(parts); un != line {
				t.Errorf("unfolded line differs:\n got %q\nwant %q", un, line)
			}
		})
	}
}

// A line of exactly 75 octets is written whole, even when it ends in a multi-octet character.
func TestWriteICSLine_exactLimitIsNotFolded(t *testing.T) {
	for _, line := range []string{
		"SUMMARY:" + strings.Repeat("a", 67),
		"SUMMARY:" + strings.Repeat("a", 65) + "é",
		"SUMMARY:" + strings.Repeat("a", 63) + "🎉",
	} {
		if len(line) != 75 {
			t.Fatalf("test line is %d octets, want 75", len(line))
		}
		if parts := icsLines(t, line); len(parts) != 1 || parts[0] != line {
			t.Errorf("75-octet line was changed: %q", parts)
		}
	}
}

// Text that is not valid UTF-8 can hold a run of continuation bytes with no start byte across
// a fold point, or begin with one. Folding still makes progress, keeps every line within 75
// octets and unfolds to the same bytes.
func TestWriteICSLine_invalidUTF8StillFolds(t *testing.T) {
	cases := map[string]string{
		"run across a fold":  "DESCRIPTION:" + strings.Repeat("\x80", 200),
		"run at the start":   strings.Repeat("\x80", 200),
		"run after a letter": "SUMMARY:" + strings.Repeat("a", 60) + strings.Repeat("\x80", 80) + "tail",
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			parts := icsLines(t, line)
			for i, p := range parts {
				if len(p) > 75 {
					t.Errorf("line %d is %d octets, over the RFC 5545 limit of 75", i, len(p))
				}
			}
			if un := joinICSLines(parts); un != line {
				t.Errorf("unfolded line differs:\n got %q\nwant %q", un, line)
			}
		})
	}
}

// joinICSLines joins physical lines back into the content line (RFC 5545 §3.1: drop each
// continuation line's leading space).
func joinICSLines(parts []string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			p = strings.TrimPrefix(p, " ")
		}
		b.WriteString(p)
	}
	return b.String()
}
