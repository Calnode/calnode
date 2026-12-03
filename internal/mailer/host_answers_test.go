package mailer

import (
	"context"
	"strings"
	"testing"
)

// The host's new-booking email lists the intake answers when the handler supplies them
// (event_types.answers_in_host_email, #264), in both the text and the HTML part.
func TestSendConfirmationToHost_listsAnswers(t *testing.T) {
	d := testBookingData()
	d.HostAnswers = []Answer{
		{Question: "Company", Value: "Acme <Ltd>"},
		{Question: "What would you like to cover?", Value: "Pricing\nOnboarding"},
	}
	cap := &captureMailer{}
	if err := SendConfirmationToHost(context.Background(), cap, d); err != nil {
		t.Fatalf("send: %v", err)
	}
	msgs := cap.all()
	if len(msgs) != 1 {
		t.Fatalf("got %d messages; want 1", len(msgs))
	}
	m := msgs[0]

	for _, want := range []string{
		"Answers:\n",
		"  Company\n    Acme <Ltd>\n",
		// A multi-line answer stays indented under its question.
		"  What would you like to cover?\n    Pricing\n    Onboarding\n",
	} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text part lacks %q:\n%s", want, m.Text)
		}
	}
	if !strings.Contains(m.Text, "Onboarding\n\nBooking reference:") {
		t.Errorf("answers block should end with one blank line before the reference:\n%s", m.Text)
	}

	if !strings.Contains(m.HTML, ">Answers</p>") || !strings.Contains(m.HTML, "What would you like to cover?") {
		t.Errorf("HTML part lacks the answers block:\n%s", m.HTML)
	}
	// Answers are attendee input: the HTML part must escape them.
	if strings.Contains(m.HTML, "Acme <Ltd>") || !strings.Contains(m.HTML, "Acme &lt;Ltd&gt;") {
		t.Errorf("HTML part did not escape the answer:\n%s", m.HTML)
	}
}

// Without answers the host email is unchanged: no empty "Answers" heading.
func TestSendConfirmationToHost_noAnswersNoBlock(t *testing.T) {
	cap := &captureMailer{}
	if err := SendConfirmationToHost(context.Background(), cap, testBookingData()); err != nil {
		t.Fatalf("send: %v", err)
	}
	m := cap.all()[0]
	if strings.Contains(m.Text, "Answers") || strings.Contains(m.HTML, "Answers") {
		t.Errorf("an email without answers must not show the block:\n%s", m.Text)
	}
	if !strings.Contains(m.Text, "Location: https://meet.example.com/abc\n\nBooking reference:") {
		t.Errorf("text layout changed for an email without answers:\n%s", m.Text)
	}
}

// HostAnswers is host-only. Even if it were set on the data an attendee email is
// rendered from, no attendee template reads it.
func TestAttendeeEmails_neverRenderHostAnswers(t *testing.T) {
	d := testBookingData()
	d.HostAnswers = []Answer{{Question: "Phone", Value: "+48600100200"}}
	for _, typ := range []string{"confirmation", "cancellation", "reschedule", "reminder"} {
		_, text, html, ok := RenderBody(typ, d)
		if !ok {
			t.Fatalf("RenderBody(%q) not ok", typ)
		}
		if strings.Contains(text, "+48600100200") || strings.Contains(html, "+48600100200") {
			t.Errorf("%s email to the attendee contains a host-only answer", typ)
		}
	}
}
