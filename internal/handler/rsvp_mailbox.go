package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/calnode/calnode/internal/mailer"
	"github.com/calnode/calnode/internal/secret"
)

// How RSVP answers reach Calnode.
const (
	rsvpViaResend  = "resend"  // Resend's own webhook (rsvp_inbound.go)
	rsvpViaService = "service" // the sending service's webhook (rsvp_service.go)
	rsvpViaMailbox = "mailbox" // a mailbox read over IMAP (this file)
)

// rsvpRoute picks the way. A Resend webhook that is set up stays in use; otherwise it follows
// from how email is sent, with the mailbox for SMTP and for services that cannot receive.
func rsvpRoute(provider string, resendKey, resendSecret bool) string {
	service := mailer.FindAPIProvider(provider) // nil for Resend and SMTP
	switch {
	case resendKey && resendSecret, provider == providerResend, provider == "" && resendKey:
		return rsvpViaResend
	case service != nil && service.Receives:
		return rsvpViaService
	}
	return rsvpViaMailbox
}

// rsvpSettings is how RSVP tracking is set up right now.
type rsvpSettings struct {
	addr  string
	route string
	ready bool // there is an address, and everything the route needs

	// As entered; with SMTP, empty ones follow from its settings.
	imapHost, imapUser, imapPassEnc string

	// For the mailbox route: where to read, up to where it was read. Pass is not filled in.
	mailbox        mailer.Mailbox
	mailboxPassEnc string
	cursor         string
}

func (h *Handler) loadRSVP(ctx context.Context) (rsvpSettings, error) {
	var s rsvpSettings
	var provider, resendSecretEnc, resendKeyEnc, smtpHost, smtpUser, smtpPassEnc string
	err := h.db.QueryRowContext(ctx, `
		SELECT rsvp_address, rsvp_imap_host, rsvp_imap_user, rsvp_imap_pass_enc, rsvp_imap_cursor,
		       email_provider, resend_webhook_secret_enc, resend_api_key_enc,
		       smtp_host, smtp_user, smtp_pass_enc
		FROM server_settings WHERE id = 1`).
		Scan(&s.addr, &s.imapHost, &s.imapUser, &s.imapPassEnc, &s.cursor,
			&provider, &resendSecretEnc, &resendKeyEnc, &smtpHost, &smtpUser, &smtpPassEnc)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}

	s.route = rsvpRoute(provider, resendKeyEnc != "", resendSecretEnc != "")
	switch s.route {
	case rsvpViaResend:
		s.ready = resendSecretEnc != "" && resendKeyEnc != ""
	case rsvpViaService:
		// A service only delivers to a public address. Whether it was given the webhook URL is
		// something Calnode cannot see.
		s.ready = strings.HasPrefix(h.baseURL, "https://")
	case rsvpViaMailbox:
		s.mailbox = mailer.Mailbox{Host: s.imapHost, User: s.imapUser}
		s.mailboxPassEnc = s.imapPassEnc
		// SMTP credentials left over from before a service was chosen are not used.
		if provider == "" || provider == providerSMTP {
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
				if s, err := h.loadRSVP(ctx); err != nil || !s.ready || s.route != rsvpViaMailbox {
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
	if s.route != rsvpViaMailbox || s.mailbox.Host == "" || s.mailbox.User == "" || s.mailboxPassEnc == "" {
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
