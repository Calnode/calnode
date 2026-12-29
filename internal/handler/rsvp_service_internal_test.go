package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/booking"
)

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
		{"ses", f.h.rsvpInboundKey("sendgrid"), "PASS", inviteBookerEmail, http.StatusUnauthorized},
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

// A Resend webhook that is set up stays in use, whatever sends the email.
func TestRSVPTracking(t *testing.T) {
	h := &Handler{baseURL: "https://book.team.example"}
	for _, c := range []struct {
		provider    string
		resendReady bool
		want        bool
	}{
		{"ses", false, true},
		{"sendgrid", false, true},
		{"brevo", false, false}, // cannot receive
		{"brevo", true, true},
		{"smtp", false, false},
		{"smtp", true, true},
		{"", false, false},
	} {
		if got := h.rsvpTracking(c.provider, c.resendReady); got != c.want {
			t.Errorf("rsvpTracking(%q, %v) = %v; want %v", c.provider, c.resendReady, got, c.want)
		}
	}
}
