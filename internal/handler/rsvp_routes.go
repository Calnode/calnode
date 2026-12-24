package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/calnode/calnode/internal/mailer"
	"github.com/calnode/calnode/internal/secret"
)

// receivesResend is the way an RSVP reply reaches Calnode through Resend, next to
// mailer.ReceivesWebhook and mailer.ReceivesMailbox.
const receivesResend = "resend"

// rsvpRoute picks how replies arrive from how email is sent: the email service itself when
// it can receive, otherwise the mailbox that belongs to SMTP. "" means neither is possible:
// the service cannot receive and there is no SMTP fallback.
func rsvpRoute(provider string, resendKey, smtpFallback bool) string {
	service := mailer.FindAPIProvider(provider) // nil for Resend and SMTP
	switch {
	case provider == providerResend, provider == "" && resendKey:
		return receivesResend
	case provider == "", provider == providerSMTP:
		return mailer.ReceivesMailbox
	case service != nil && service.Receives != "":
		return service.Receives
	case smtpFallback:
		return mailer.ReceivesMailbox
	}
	return ""
}

// rsvpSettings is how RSVP tracking is set up right now.
type rsvpSettings struct {
	addr  string
	route string
	ready bool // everything the route needs is there

	// As entered; empty ones follow from the email settings.
	imapHost, imapUser, imapPassEnc string

	// For the mailbox route: where to read, up to where it was read. Pass is not filled in.
	mailbox        mailer.Mailbox
	mailboxPassEnc string
	cursor         string
}

func (h *Handler) loadRSVP(ctx context.Context) (rsvpSettings, error) {
	var s rsvpSettings
	var provider, resendSecretEnc, resendKeyEnc, smtpHost, smtpUser, smtpPassEnc, apiURL string
	var fallback bool
	err := h.db.QueryRowContext(ctx, `
		SELECT rsvp_address, rsvp_imap_host, rsvp_imap_user, rsvp_imap_pass_enc, rsvp_imap_cursor,
		       email_provider, resend_webhook_secret_enc, resend_api_key_enc, email_smtp_fallback,
		       smtp_host, smtp_user, smtp_pass_enc, email_api_url
		FROM server_settings WHERE id = 1`).
		Scan(&s.addr, &s.imapHost, &s.imapUser, &s.imapPassEnc, &s.cursor,
			&provider, &resendSecretEnc, &resendKeyEnc, &fallback,
			&smtpHost, &smtpUser, &smtpPassEnc, &apiURL)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}

	s.route = rsvpRoute(provider, resendKeyEnc != "", fallback)
	switch s.route {
	case receivesResend:
		s.ready = resendSecretEnc != "" && resendKeyEnc != ""
	case mailer.ReceivesWebhook:
		// A service only delivers to a public address; without one no answer would arrive.
		s.ready = strings.HasPrefix(h.baseURL, "https://")
	case mailer.ReceivesMailbox:
		s.mailbox = mailer.Mailbox{Host: s.imapHost, User: s.imapUser}
		s.mailboxPassEnc = s.imapPassEnc
		if p := mailer.FindAPIProvider(provider); p != nil && p.Receives == mailer.ReceivesMailbox {
			// The service is the mail server itself. The SMTP credentials may be for some
			// other server, so they are not used here.
			if u, err := url.Parse(apiURL); err == nil && s.mailbox.Host == "" {
				s.mailbox.Host = u.Hostname()
			}
		} else {
			if s.mailbox.Host == "" {
				s.mailbox.Host = imapHostFor(smtpHost)
			}
			if s.mailbox.User == "" {
				s.mailbox.User, s.mailboxPassEnc = smtpUser, smtpPassEnc
			}
		}
		// Only once the mailbox was really opened: invites must not ask for answers at an
		// address nobody reads.
		s.ready = s.mailbox.Opened(s.cursor)
	}
	s.ready = s.ready && s.addr != ""
	return s, nil
}

// imapHostFor guesses the IMAP server next to an SMTP server; the admin can enter another.
func imapHostFor(smtpHost string) string {
	if rest, ok := strings.CutPrefix(strings.ToLower(smtpHost), "smtp."); ok {
		return "imap." + rest
	}
	return smtpHost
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

// rsvpInboundURLs is where each email service has to post received email. They end in "mime"
// because that is how Mailgun knows to send the original message. The key is in the query,
// which the request log leaves out.
func (h *Handler) rsvpInboundURLs() map[string]string {
	urls := map[string]string{}
	for _, p := range mailer.APIProviders {
		if p.Receives == mailer.ReceivesWebhook {
			urls[p.ID] = strings.TrimRight(h.baseURL, "/") + "/v1/email/inbound/" + p.ID + "?key=" + h.rsvpInboundKey(p.ID) + "&format=mime"
		}
	}
	return urls
}

// InboundEmailService handles POST /v1/email/inbound/{service}, the inbound webhook of the
// email services in mailer.APIProviders. Public, authenticated by the key in its URL. Like
// InboundEmailResend it answers 5xx only when a retry could succeed. That includes Postal: its
// documentation says a 5xx is final, but its code (app/senders/http_sender.rb) retries exactly
// those and bounces on any other error.
func (h *Handler) InboundEmailService(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	service := mailer.FindAPIProvider(r.PathValue("service"))
	if service == nil || service.Receives != mailer.ReceivesWebhook ||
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

// receiveReply handles an original message from a webhook or the mailbox. The booking comes
// first, so nothing is looked up in DNS for mail that is not about one.
func (h *Handler) receiveReply(ctx context.Context, msg mailer.ReceivedEmail) (status, ignored string, err error) {
	s, err := h.loadRSVP(ctx)
	if err != nil {
		h.logger.ErrorContext(ctx, "inbound email: load rsvp settings", "error", err)
		return "", "", err
	}
	bookingID, bookerEmail := h.bookingForReplyAddress(ctx, msg.Recipients, s.addr)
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

// rsvpPollInterval is how often the RSVP mailbox is read.
const rsvpPollInterval = 2 * time.Minute

// StartRSVPMailboxReader reads RSVP replies from the mailbox while that is how they arrive.
func (h *Handler) StartRSVPMailboxReader(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(rsvpPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if s, err := h.loadRSVP(ctx); err != nil || !s.ready || s.route != mailer.ReceivesMailbox {
					continue
				}
				if err := h.readRSVPMailbox(ctx); err != nil {
					h.logger.WarnContext(ctx, "rsvp mailbox: read", "error", err)
				}
			}
		}
	}()
}

// pollMailbox reads the mailbox; a var so tests can stand in for the mail server.
var pollMailbox = mailer.Mailbox.Poll

// errRSVPMailbox is a mailbox that is not completely configured; its text is for the admin.
var errRSVPMailbox = errors.New("enter the mail server, username and password of the mailbox first")

// readRSVPMailbox opens the mailbox and handles what arrived since the last time.
func (h *Handler) readRSVPMailbox(ctx context.Context) error {
	h.rsvpPollMu.Lock()
	defer h.rsvpPollMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	s, err := h.loadRSVP(ctx)
	if err != nil {
		return err
	}
	if s.route != mailer.ReceivesMailbox || s.mailbox.Host == "" || s.mailbox.User == "" || s.mailboxPassEnc == "" {
		return errRSVPMailbox
	}
	if s.mailbox.Pass, err = secret.Decrypt(h.encKey, s.mailboxPassEnc); err != nil {
		return err
	}
	cursor, err := pollMailbox(s.mailbox, ctx, s.cursor,
		func(recipients []string) bool {
			id, _ := h.bookingForReplyAddress(ctx, recipients, s.addr)
			return id != ""
		},
		func(msg mailer.ReceivedEmail) error {
			_, _, err := h.receiveReply(ctx, msg)
			return err
		})
	if cursor != s.cursor {
		// Not the request's context: what was handled must not be handled again.
		if _, dbErr := h.db.ExecContext(context.WithoutCancel(ctx),
			`UPDATE server_settings SET rsvp_imap_cursor = ? WHERE id = 1`, cursor); dbErr != nil {
			return errors.Join(err, dbErr)
		}
	}
	return err
}

// CheckRSVPMailbox handles POST /v1/settings/email/rsvp-mailbox (admin): it opens the
// mailbox once, which is also what switches RSVP tracking over it on.
func (h *Handler) CheckRSVPMailbox(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r); !ok {
		return
	}
	if h.demoMode {
		h.writeError(w, http.StatusServiceUnavailable, "not available in the demo")
		return
	}
	switch err := h.readRSVPMailbox(r.Context()); {
	case errors.Is(err, errRSVPMailbox):
		h.writeError(w, http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		h.logger.WarnContext(r.Context(), "rsvp mailbox: check", "error", err)
		h.writeError(w, http.StatusBadGateway, "Could not open the mailbox: "+err.Error())
	default:
		h.writeJSON(w, http.StatusOK, map[string]bool{"opened": true})
	}
}
