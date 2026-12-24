package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/mailer"
	"github.com/calnode/calnode/internal/secret"
)

func TestRSVPRoute(t *testing.T) {
	for _, c := range []struct {
		provider            string
		resendKey, fallback bool
		want                string
	}{
		{"", true, false, receivesResend}, // from before there was a choice
		{"", false, false, mailer.ReceivesMailbox},
		{"resend", true, true, receivesResend},
		{"smtp", true, false, mailer.ReceivesMailbox},
		{"postmark", false, true, mailer.ReceivesWebhook},
		{"stalwart", false, true, mailer.ReceivesMailbox},
		{"brevo", true, false, ""},
		{"brevo", false, true, mailer.ReceivesMailbox},
		{"no-such-service", false, false, ""},
	} {
		if got := rsvpRoute(c.provider, c.resendKey, c.fallback); got != c.want {
			t.Errorf("rsvpRoute(%q, %v, %v) = %q; want %q", c.provider, c.resendKey, c.fallback, got, c.want)
		}
	}
}

// bookedReply books an invite with the current settings and returns its reply address.
func (f *inviteFixture) bookedReply(t *testing.T) (id, replyAddr string) {
	t.Helper()
	if rec := f.createEventType(t, "intro", booking.InviteByCalnode); rec.Code != http.StatusCreated {
		t.Fatalf("create event type: %d — %s", rec.Code, rec.Body.String())
	}
	id, msg := f.book(t, "intro")
	replyAddr = organizerLine.FindStringSubmatch(icsOf(msg))[1]
	if !isReplyAddressFor(replyAddr, rsvpInbox) {
		t.Fatalf("invite is organized by %q, not a reply address", replyAddr)
	}
	return id, replyAddr
}

func TestRSVP_throughAnEmailServicesWebhook(t *testing.T) {
	f := newInviteFixture(t, true)
	if _, err := f.h.db.Exec(`UPDATE server_settings SET rsvp_address = ?, email_provider = 'ses' WHERE id = 1`, rsvpInbox); err != nil {
		t.Fatal(err)
	}
	id, replyAddr := f.bookedReply(t)
	f.h.SetMailer(f.mail, "http://localhost:3000")
	if got := f.h.rsvpAddress(context.Background()); got != "" {
		t.Errorf("RSVP tracking is on (%s) where no service can deliver", got)
	}
	f.h.SetMailer(f.mail, "https://book.team.example")

	post := func(service, key, dmarc, from string) *httptest.ResponseRecorder {
		t.Helper()
		email, _ := json.Marshal(map[string]any{
			"content": base64.StdEncoding.EncodeToString(replyMessage(id+"@calnode", from, "ACCEPTED")),
			"receipt": map[string]any{"recipients": []string{replyAddr}, "dmarcVerdict": map[string]string{"status": dmarc}},
		})
		body, _ := json.Marshal(map[string]string{"Type": "Notification", "Message": string(email)})
		req := httptest.NewRequest(http.MethodPost, "/v1/email/inbound/"+service+"?key="+key, strings.NewReader(string(body)))
		req.SetPathValue("service", service)
		rec := httptest.NewRecorder()
		f.h.InboundEmailService(rec, req)
		return rec
	}
	key := f.h.rsvpInboundKey("ses")

	for _, c := range []struct {
		service, key, dmarc, from string
		want                      int
	}{
		{"ses", "wrong", "PASS", inviteBookerEmail, http.StatusUnauthorized},
		{"ses", "", "PASS", inviteBookerEmail, http.StatusUnauthorized},
		{"ses", f.h.rsvpInboundKey("postmark"), "PASS", inviteBookerEmail, http.StatusUnauthorized},
		{"brevo", f.h.rsvpInboundKey("brevo"), "PASS", inviteBookerEmail, http.StatusUnauthorized}, // cannot receive
		{"ses", key, "FAIL", inviteBookerEmail, http.StatusOK},                                     // spoofed From
		{"ses", key, "PASS", "colleague@elsewhere.example", http.StatusOK},                         // not the booker
	} {
		if rec := post(c.service, c.key, c.dmarc, c.from); rec.Code != c.want {
			t.Errorf("%+v: %d — %s", c, rec.Code, rec.Body.String())
		}
		if got := f.rsvpStatus(t, id); got != "needs-action" {
			t.Fatalf("%+v was recorded as %q", c, got)
		}
	}
	if rec := post("ses", key, "PASS", inviteBookerEmail); rec.Code != http.StatusOK || f.rsvpStatus(t, id) != "accepted" {
		t.Errorf("the booker's answer: %d — %s, status %q", rec.Code, rec.Body.String(), f.rsvpStatus(t, id))
	}
}

func TestRSVP_throughTheMailbox(t *testing.T) {
	f := newInviteFixture(t, true)
	pass, err := secret.Encrypt(f.h.encKey, "smtp-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.db.Exec(`UPDATE server_settings SET rsvp_address = ?, email_provider = 'smtp',
		smtp_host = 'smtp.team.example', smtp_user = 'bookings@team.example', smtp_pass_enc = ? WHERE id = 1`,
		rsvpInbox, pass); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var inbox []mailer.ReceivedEmail
	var loginErr error
	prev := pollMailbox
	t.Cleanup(func() { pollMailbox = prev })
	pollMailbox = func(m mailer.Mailbox, _ context.Context, cursor string, wanted func([]string) bool, handle func(mailer.ReceivedEmail) error) (string, error) {
		if want := (mailer.Mailbox{Host: "imap.team.example", User: "bookings@team.example", Pass: "smtp-password"}); m != want {
			t.Errorf("mailbox = %+v; want what follows from SMTP", m)
		}
		if loginErr != nil {
			return cursor, loginErr
		}
		for _, msg := range inbox {
			if wanted(msg.Recipients) {
				if err := handle(msg); err != nil {
					return cursor, err
				}
			}
		}
		return m.Host + " " + m.User + " 1 1", nil
	}
	check := func() *httptest.ResponseRecorder {
		return f.do(t, f.h.CheckRSVPMailbox, http.MethodPost, "/v1/settings/email/rsvp-mailbox", "")
	}

	loginErr = errors.New("bad password")
	if rec := check(); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "bad password") {
		t.Errorf("failed login: %d — %s", rec.Code, rec.Body.String())
	}
	if got := f.h.rsvpAddress(ctx); got != "" {
		t.Errorf("RSVP tracking is on (%s) without a mailbox that opens", got)
	}
	loginErr = nil
	if rec := check(); rec.Code != http.StatusOK || f.h.rsvpAddress(ctx) != rsvpInbox {
		t.Fatalf("opened mailbox: %d — %s, address %q", rec.Code, rec.Body.String(), f.h.rsvpAddress(ctx))
	}

	id, replyAddr := f.bookedReply(t)
	reply := sentBy(inviteBookerEmail, replyMessage(id+"@calnode", inviteBookerEmail, "DECLINED"))
	reply.Recipients = []string{replyAddr}
	inbox = []mailer.ReceivedEmail{{Raw: []byte("x"), Recipients: []string{"someone@team.example"}}, reply}
	if err := f.h.readRSVPMailbox(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.rsvpStatus(t, id); got != "declined" {
		t.Errorf("rsvp_status = %q; want declined", got)
	}

	// Another mail server: off again until that one was opened.
	if _, err := f.h.db.Exec(`UPDATE server_settings SET smtp_host = 'smtp.other.example' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if got := f.h.rsvpAddress(ctx); got != "" {
		t.Errorf("RSVP tracking stayed on for a mailbox that was never opened: %s", got)
	}
}
