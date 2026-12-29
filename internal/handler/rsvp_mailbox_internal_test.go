package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/mailer"
	"github.com/calnode/calnode/internal/secret"
)

func TestRSVPRoute(t *testing.T) {
	for _, c := range []struct {
		provider                string
		resendKey, resendSecret bool
		want                    string
	}{
		{"", true, false, rsvpViaResend}, // from before there was a choice
		{"", false, false, rsvpViaMailbox},
		{"resend", true, false, rsvpViaResend},
		{"smtp", true, false, rsvpViaMailbox},
		{"smtp", true, true, rsvpViaResend}, // a webhook that is set up stays in use
		{"ses", false, false, rsvpViaService},
		{"ses", true, true, rsvpViaResend},
		{"brevo", true, false, rsvpViaMailbox}, // cannot receive
	} {
		if got := rsvpRoute(c.provider, c.resendKey, c.resendSecret); got != c.want {
			t.Errorf("rsvpRoute(%q, %v, %v) = %q; want %q", c.provider, c.resendKey, c.resendSecret, got, c.want)
		}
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

	// Another sending service: the SMTP login is not used for it.
	if _, err := f.h.db.Exec(`UPDATE server_settings SET email_provider = 'brevo' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if err := f.h.readRSVPMailbox(ctx); !errors.Is(err, errRSVPMailbox) {
		t.Errorf("err = %v; want the mailbox to need its own login", err)
	}
}
