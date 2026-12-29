package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"

	"github.com/calnode/calnode/internal/mailer"
)

// RSVP tracking through the inbound webhook of an email service in mailer.APIProviders.
// rsvp_inbound.go has the rules an answer has to meet, and Resend's own webhook.

// rsvpTracking reports whether answers can reach Calnode: through Resend when its webhook is
// set up, otherwise through the service email is sent with. A service only delivers to a
// public address. Whether it was given the webhook URL is something Calnode cannot see.
func (h *Handler) rsvpTracking(provider string, resendReady bool) bool {
	p := mailer.FindAPIProvider(provider)
	return resendReady || (p != nil && p.Receives && strings.HasPrefix(h.baseURL, "https://"))
}

// rsvpInboundKey authenticates the webhooks of a service without a signature Calnode checks.
// Each service has its own: some payloads carry the DMARC verdict, so a key that leaked from
// one service must not open another's. Derived rather than stored, so it is there before the
// admin saves anything.
func (h *Handler) rsvpInboundKey(service string) string {
	mac := hmac.New(sha256.New, h.encKey[:])
	mac.Write([]byte("rsvp-inbound-webhook:" + service))
	return hex.EncodeToString(mac.Sum(nil)[:20])
}

// rsvpInboundURLs is where each receiving service has to post received email. The key is in
// the query, which the request log leaves out.
func (h *Handler) rsvpInboundURLs() map[string]string {
	urls := map[string]string{}
	for _, p := range mailer.APIProviders {
		if p.Receives {
			urls[p.ID] = strings.TrimRight(h.baseURL, "/") + "/v1/email/inbound/" + p.ID + "?key=" + h.rsvpInboundKey(p.ID)
		}
	}
	return urls
}

// InboundEmailService handles POST /v1/email/inbound/{service}. Public, authenticated by the
// key in its URL. Like InboundEmailResend it answers 5xx only when a retry could succeed.
func (h *Handler) InboundEmailService(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	service := mailer.FindAPIProvider(r.PathValue("service"))
	if service == nil || !service.Receives ||
		!hmac.Equal([]byte(r.URL.Query().Get("key")), []byte(h.rsvpInboundKey(service.ID))) {
		h.writeError(w, http.StatusUnauthorized, "invalid key")
		return
	}
	// Room for a 5 MB message in base64, next to the parsed copy some services add.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 20<<20))
	if err != nil {
		h.writeError(w, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}
	msg, err := service.Receive(ctx, r.Header.Get("Content-Type"), body)
	if err != nil {
		h.logger.ErrorContext(ctx, "inbound email: read webhook", "service", service.ID, "error", err)
		h.writeError(w, http.StatusBadGateway, "could not read the received email")
		return
	}
	status, ignored, err := h.receiveReply(ctx, msg)
	switch {
	case err != nil:
		h.writeError(w, http.StatusServiceUnavailable, "could not process the email right now")
	case ignored != "":
		h.writeJSON(w, http.StatusOK, map[string]string{"ignored": ignored})
	default:
		h.writeJSON(w, http.StatusOK, map[string]string{"rsvp_status": status})
	}
}

// receiveReply handles an original message. The booking comes first, so nothing is looked up
// in DNS for mail that is not about one.
func (h *Handler) receiveReply(ctx context.Context, msg mailer.ReceivedEmail) (status, ignored string, err error) {
	var addr string
	if err := h.db.QueryRowContext(ctx, `SELECT rsvp_address FROM server_settings WHERE id = 1`).Scan(&addr); err != nil {
		h.logger.ErrorContext(ctx, "inbound email: load rsvp address", "error", err)
		return "", "", err
	}
	bookingID, bookerEmail := h.bookingForReplyAddress(ctx, msg.Recipients, addr)
	if bookingID == "" {
		return "", "not addressed to a booking's reply address", nil
	}
	if err = msg.VerifySender(ctx); err == nil {
		status, ignored, err = h.acceptReply(ctx, bookingID, bookerEmail, msg)
	}
	switch {
	case err != nil:
		h.logger.ErrorContext(ctx, "inbound email: record rsvp", "error", err, "booking_id", bookingID)
	case ignored != "":
		h.logger.InfoContext(ctx, "inbound email: ignored", "reason", ignored, "booking_id", bookingID)
	}
	return status, ignored, err
}
