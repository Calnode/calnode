package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/calnode/calnode/internal/mailer"
	"github.com/calnode/calnode/internal/secret"
)

// SMTPConfig holds decrypted email settings loaded from the DB.
// Used by server.go to build the initial mailer on startup.
type SMTPConfig struct {
	ConnectHost string
	ConnectPort string
	Host        string
	Port        string
	User        string
	Pass        string
	TLS         bool
	StartTLS    bool
	From        string
	FromName    string

	// ResendAPIKey, when set, switches delivery to Resend's HTTPS API instead of SMTP.
	ResendAPIKey string

	// API.Provider is the admin's choice: providerSMTP, providerResend, or the ID of the
	// mailer.APIProvider that the rest of API configures. "" is an install from before that
	// choice existed, which uses Resend if it has a key and SMTP otherwise.
	API mailer.APIConfig

	// SMTPFallback sends over SMTP what the chosen email service fails to send.
	SMTPFallback bool
}

// Values of email_provider besides the IDs in mailer.APIProviders.
const (
	providerSMTP   = "smtp"
	providerResend = "resend"
)

// EmailTransport names the delivery path in use. Surfaced to the admin UI because
// "SMTP settings are filled in" and "mail is going out over SMTP" can now differ.
// One of the constants below, or the ID of a mailer.APIProvider.
type EmailTransport string

const (
	TransportNone   EmailTransport = "none"
	TransportResend EmailTransport = "resend_api"
	TransportSMTP   EmailTransport = "smtp"
)

func (h *Handler) SetSMTPConnectAddress(host, port string) {
	h.smtpConnectHost = host
	h.smtpConnectPort = port
}

func (h *Handler) BuildMailer(cfg SMTPConfig) (mailer.Mailer, EmailTransport) {
	cfg.ConnectHost = h.smtpConnectHost
	cfg.ConnectPort = h.smtpConnectPort
	m, transport := BuildMailer(cfg)
	if (transport == TransportSMTP || cfg.SMTPFallback) && (cfg.ConnectHost != "" || cfg.ConnectPort != "") {
		host, port := cfg.ConnectHost, cfg.ConnectPort
		if host == "" {
			host = cfg.Host
		}
		if port == "" {
			port = cfg.Port
		}
		h.logger.Info("mailer: SMTP relay active", "connect_address", net.JoinHostPort(host, port), "smtp_host", cfg.Host)
	}
	return m, transport
}

// BuildMailer picks the delivery transport for a config, and is the single place that
// decision is made - both boot and the settings-save path call it, so they cannot drift.
//
// The rule is deliberately dumb: use what the admin chose, or, on installs from before
// there was a choice, read an API key as wanting the HTTPS API. It is NOT probe-and-fallback. A startup probe would test reachability at boot rather than at
// send time, a reachable TCP port is not the same thing as a working delivery path, and
// silently switching transports makes "which path sent this message?" unanswerable while
// masking a genuinely broken SMTP config. SMTPFallback is different: the admin switches it
// on, it acts on a send that really failed, and each use is logged.
//
// An API key with no from address still selects Resend rather than quietly falling back to
// SMTP: the provider then returns a specific complaint the test button can show, which
// beats ignoring a key the admin deliberately pasted in.
func BuildMailer(cfg SMTPConfig) (mailer.Mailer, EmailTransport) {
	var smtp mailer.Mailer
	if cfg.Host != "" {
		smtp = mailer.NewSMTP(cfg.Host, cfg.Port, cfg.ConnectHost, cfg.ConnectPort, cfg.User, cfg.Pass,
			cfg.TLS, cfg.StartTLS, cfg.From, cfg.FromName)
	}

	var service mailer.Mailer
	var transport EmailTransport
	switch provider := cfg.API.Provider; {
	case provider == providerResend, provider == "" && cfg.ResendAPIKey != "":
		service, transport = mailer.NewResend(cfg.ResendAPIKey, cfg.From, cfg.FromName), TransportResend
	case provider != "" && provider != providerSMTP:
		service, transport = mailer.NewAPI(cfg.API, cfg.From, cfg.FromName), EmailTransport(provider)
	case smtp != nil:
		return smtp, TransportSMTP
	default:
		return &mailer.Noop{}, TransportNone
	}
	if cfg.SMTPFallback && smtp != nil {
		service = &mailer.Fallback{Primary: service, Backup: smtp}
	}
	return service, transport
}

// LoadEmailSettingsFromDB reads SMTP settings from server_settings and decrypts
// the password. Returns nil (not an error) when smtp_host is empty — meaning
// the settings have not been configured yet.
func LoadEmailSettingsFromDB(db *sql.DB, encKey [32]byte) (*SMTPConfig, error) {
	var host, port, user, passEnc, from, fromName, resendEnc, apiKeyEnc, apiSecretEnc string
	var api mailer.APIConfig
	var smtpTLS, startTLS, smtpFallback int
	err := db.QueryRow(`
		SELECT smtp_host, smtp_port, smtp_user, smtp_pass_enc,
		       smtp_tls, smtp_starttls, email_from, email_from_name,
		       resend_api_key_enc, email_provider, email_api_key_enc, email_api_secret_enc,
		       email_api_account, email_api_url, email_smtp_fallback
		FROM server_settings WHERE id = 1`).
		Scan(&host, &port, &user, &passEnc, &smtpTLS, &startTLS, &from, &fromName, &resendEnc,
			&api.Provider, &apiKeyEnc, &apiSecretEnc, &api.Account, &api.URL, &smtpFallback)
	// An API key alone is a complete configuration, so "no smtp_host" no longer means
	// "email is unconfigured" - checking only the host here would leave an API-key-only
	// install silently unable to send.
	overSMTP := api.Provider == providerSMTP || (api.Provider == "" && resendEnc == "")
	if err == sql.ErrNoRows || (host == "" && overSMTP) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pass string
	if passEnc != "" {
		pass, err = secret.Decrypt(encKey, passEnc)
		if err != nil {
			return nil, fmt.Errorf("decrypt smtp password: %w", err)
		}
	}
	var resendKey string
	if resendEnc != "" {
		resendKey, err = secret.Decrypt(encKey, resendEnc)
		if err != nil {
			return nil, fmt.Errorf("decrypt resend api key: %w", err)
		}
	}
	if apiKeyEnc != "" {
		if api.Key, err = secret.Decrypt(encKey, apiKeyEnc); err != nil {
			return nil, fmt.Errorf("decrypt email api key: %w", err)
		}
	}
	if apiSecretEnc != "" {
		if api.Secret, err = secret.Decrypt(encKey, apiSecretEnc); err != nil {
			return nil, fmt.Errorf("decrypt email api secret: %w", err)
		}
	}
	return &SMTPConfig{
		Host: host, Port: port, User: user, Pass: pass,
		TLS: smtpTLS != 0, StartTLS: startTLS != 0,
		From: from, FromName: fromName,
		ResendAPIKey: resendKey,
		API:          api,
		SMTPFallback: smtpFallback != 0,
	}, nil
}

// GetEmailSettings handles GET /v1/settings/email.
// Returns current SMTP configuration. The password is never returned;
// smtp_pass_set indicates whether one is stored.
func (h *Handler) GetEmailSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r); !ok {
		return
	}
	var host, port, user, passEnc, from, fromName, resendEnc, rsvpAddr, webhookSecretEnc string
	var provider, apiKeyEnc, apiSecretEnc, apiAccount, apiURL string
	var smtpTLS, startTLS, smtpFallback int
	err := h.db.QueryRowContext(r.Context(), `
		SELECT smtp_host, smtp_port, smtp_user, smtp_pass_enc,
		       smtp_tls, smtp_starttls, email_from, email_from_name,
		       resend_api_key_enc, rsvp_address, resend_webhook_secret_enc,
		       email_provider, email_api_key_enc, email_api_secret_enc, email_api_account, email_api_url,
		       email_smtp_fallback
		FROM server_settings WHERE id = 1`).
		Scan(&host, &port, &user, &passEnc, &smtpTLS, &startTLS, &from, &fromName, &resendEnc,
			&rsvpAddr, &webhookSecretEnc,
			&provider, &apiKeyEnc, &apiSecretEnc, &apiAccount, &apiURL, &smtpFallback)
	if err != nil && err != sql.ErrNoRows {
		h.logger.ErrorContext(r.Context(), "email settings: query", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Report the transport the same way BuildMailer decides it, so the UI cannot claim one
	// path while another is delivering. Secrets are never returned, only whether they exist.
	_, transport := BuildMailer(SMTPConfig{
		Host: host, ResendAPIKey: resendEnc, API: mailer.APIConfig{Provider: provider}})
	rsvp, err := h.loadRSVP(r.Context())
	if err != nil {
		h.logger.ErrorContext(r.Context(), "email settings: rsvp", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{
		"smtp_host":          host,
		"smtp_port":          port,
		"smtp_user":          user,
		"smtp_pass_set":      passEnc != "",
		"smtp_tls":           smtpTLS != 0,
		"smtp_starttls":      startTLS != 0,
		"email_from":         from,
		"email_from_name":    fromName,
		"resend_api_key_set": resendEnc != "",
		"transport":          string(transport),
		"enabled":            h.isEmailEnabled(),
		// Delivery through an email service's API, and the services to choose from.
		"email_provider":       provider,
		"email_api_key_set":    apiKeyEnc != "",
		"email_api_secret_set": apiSecretEnc != "",
		"email_api_account":    apiAccount,
		"email_api_url":        apiURL,
		"email_providers":      mailer.APIProviders,
		"email_smtp_fallback":  smtpFallback != 0,
		// RSVP tracking for Calnode-sent invites. How replies arrive follows from the email
		// settings above (rsvpRoute); rsvp_tracking says whether that is set up.
		"rsvp_address":              rsvpAddr,
		"resend_webhook_secret_set": webhookSecretEnc != "",
		"rsvp_tracking":             rsvp.ready,
		"rsvp_webhook_url":          h.rsvpWebhookURL(),
		"rsvp_inbound_urls":         h.rsvpInboundURLs(),
		"rsvp_imap_host":            rsvp.imapHost,
		"rsvp_imap_user":            rsvp.imapUser,
		"rsvp_imap_pass_set":        rsvp.imapPassEnc != "",
	})
}

// emailSecret identifies which encrypted settings column to write. A closed type rather
// than a column-name string: the SQL below is then fully static, so there is no formatted
// query for gosec to flag (G201) and no suppression comment asserting safety that a later
// edit could quietly invalidate. Two columns do not justify dynamic SQL.
type emailSecret int

const (
	secretSMTPPass emailSecret = iota
	secretResendAPIKey
	secretResendWebhook
	secretEmailAPIKey
	secretEmailAPISecret
	secretRSVPIMAPPass
)

func (s emailSecret) String() string {
	switch s {
	case secretResendAPIKey:
		return "resend_api_key_enc"
	case secretResendWebhook:
		return "resend_webhook_secret_enc"
	case secretEmailAPIKey:
		return "email_api_key_enc"
	case secretEmailAPISecret:
		return "email_api_secret_enc"
	case secretRSVPIMAPPass:
		return "rsvp_imap_pass_enc"
	}
	return "smtp_pass_enc"
}

// execer is the subset of *sql.DB / *sql.Tx the settings writes need, so they can be run
// inside a transaction. Saving email settings touches up to three columns across separate
// statements; without a transaction a failure partway leaves the instance holding, say, a
// new SMTP host with the previous password.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// storeEmailSecret encrypts and stores one secret, or clears it when value is empty.
func (h *Handler) storeEmailSecret(ctx context.Context, db execer, which emailSecret, value string) error {
	enc := ""
	if value != "" {
		var err error
		enc, err = secret.Encrypt(h.encKey, value)
		if err != nil {
			return fmt.Errorf("encrypt %s: %w", which, err)
		}
	}

	var q string
	switch which {
	case secretResendAPIKey:
		q = `UPDATE server_settings SET resend_api_key_enc = ?, updated_at = datetime('now') WHERE id = 1`
	case secretResendWebhook:
		q = `UPDATE server_settings SET resend_webhook_secret_enc = ?, updated_at = datetime('now') WHERE id = 1`
	case secretEmailAPIKey:
		q = `UPDATE server_settings SET email_api_key_enc = ?, updated_at = datetime('now') WHERE id = 1`
	case secretEmailAPISecret:
		q = `UPDATE server_settings SET email_api_secret_enc = ?, updated_at = datetime('now') WHERE id = 1`
	case secretRSVPIMAPPass:
		q = `UPDATE server_settings SET rsvp_imap_pass_enc = ?, updated_at = datetime('now') WHERE id = 1`
	case secretSMTPPass:
		q = `UPDATE server_settings SET smtp_pass_enc = ?, updated_at = datetime('now') WHERE id = 1`
	default:
		return fmt.Errorf("unknown email secret %d", int(which))
	}

	if _, err := db.ExecContext(ctx, q, enc); err != nil {
		return fmt.Errorf("store %s: %w", which, err)
	}
	return nil
}

// emailAPIPatch is the part of the settings request that selects and configures an email
// service's API. Pointers: omitted keeps what is stored, "" clears it.
type emailAPIPatch struct {
	Provider *string `json:"email_provider"`
	Key      *string `json:"email_api_key"`
	Secret   *string `json:"email_api_secret"`
	Account  *string `json:"email_api_account"`
	URL      *string `json:"email_api_url"`
	// Optional; omit to keep. Has no effect while SMTP itself is the choice.
	SMTPFallback *bool `json:"email_smtp_fallback"`
}

// resolve completes p against the stored settings, so every field is set and says what to
// store, except that a nil Key or Secret still means "keep". The returned message is what
// the admin has to fix; it is empty when the result is usable or nothing changes, since the
// form submits these fields on every save. resendKey and smtpHost come from the same request.
func (p *emailAPIPatch) resolve(ctx context.Context, db *sql.DB, resendKey *string, smtpHost string) (problem string, err error) {
	var provider, keyEnc, secretEnc, account, apiURL, resendEnc string
	var smtpFallback bool
	if err := db.QueryRowContext(ctx, `
		SELECT email_provider, email_api_key_enc, email_api_secret_enc, email_api_account, email_api_url,
		       resend_api_key_enc, email_smtp_fallback
		FROM server_settings WHERE id = 1`).
		Scan(&provider, &keyEnc, &secretEnc, &account, &apiURL, &resendEnc, &smtpFallback); err != nil && err != sql.ErrNoRows {
		return "", err
	}
	for _, f := range []*string{p.Provider, p.Key, p.Secret, p.Account, p.URL} {
		if f != nil {
			*f = strings.TrimSpace(*f)
		}
	}
	if p.Provider == nil {
		p.Provider = &provider
	}
	if p.SMTPFallback == nil {
		p.SMTPFallback = &smtpFallback
	}
	service := mailer.FindAPIProvider(*p.Provider) // nil for Resend and SMTP
	if *p.Provider != provider {
		// Another service: nothing stored for the previous one applies, least of all its key.
		keyEnc, secretEnc = "", ""
		for _, f := range []**string{&p.Key, &p.Secret, &p.Account, &p.URL} {
			if *f == nil || service == nil {
				*f = new(string)
			}
		}
	}
	if p.Account == nil {
		p.Account = &account
	}
	if p.URL == nil {
		p.URL = &apiURL
	}
	if *p.SMTPFallback && *p.Provider != providerSMTP && strings.TrimSpace(smtpHost) == "" {
		return "the SMTP fallback needs an SMTP host", nil
	}
	missing := func(v *string, stored string) bool {
		if v == nil {
			return stored == ""
		}
		return *v == ""
	}
	switch *p.Provider {
	case "", providerSMTP:
		return "", nil
	case providerResend:
		if missing(resendKey, resendEnc) {
			return "Resend needs an API key", nil
		}
		return "", nil
	}
	if *p.Provider == provider && p.Key == nil && p.Secret == nil && *p.Account == account && *p.URL == apiURL {
		return "", nil
	}
	if service == nil {
		return "email_provider is not a supported email service", nil
	}
	switch {
	case missing(p.Key, keyEnc):
		return service.Name + " needs an API key", nil
	case service.NeedsSecret && missing(p.Secret, secretEnc):
		return service.Name + " needs a secret key as well as the API key", nil
	case service.AccountField != "" && *p.Account == "":
		return service.Name + " needs a " + strings.ReplaceAll(service.AccountField, "_id", " ID"), nil
	case service.DefaultURL == "" && *p.URL == "":
		return service.Name + " needs the address of your server", nil
	}
	if *p.URL != "" {
		if err := validateBYOServerURL(ctx, *p.URL, "email_api_url", "http", "https"); err != nil {
			return err.Error(), nil
		}
	}
	return "", nil
}

// PatchEmailSettings handles PATCH /v1/settings/email.
// Admin-only. Saves SMTP settings to the DB and hot-swaps the live mailer.
// If smtp_pass is omitted or empty, the existing stored password is kept.
func (h *Handler) PatchEmailSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r); !ok {
		return
	}
	if h.demoMode {
		h.writeError(w, http.StatusServiceUnavailable, "not available in the demo")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var req struct {
		SMTPHost      string `json:"smtp_host"`
		SMTPPort      string `json:"smtp_port"`
		SMTPUser      string `json:"smtp_user"`
		SMTPPass      string `json:"smtp_pass"` // optional; omit to keep existing
		SMTPTLS       bool   `json:"smtp_tls"`
		SMTPStartTLS  bool   `json:"smtp_starttls"`
		EmailFrom     string `json:"email_from"`
		EmailFromName string `json:"email_from_name"`
		// Optional; omit to keep the existing key, send "" explicitly to clear it and
		// fall back to SMTP.
		ResendAPIKey *string `json:"resend_api_key"`
		// RSVP tracking. Pointers for the same keep/clear distinction.
		RSVPAddress         *string `json:"rsvp_address"`
		ResendWebhookSecret *string `json:"resend_webhook_secret"`
		// The mailbox replies are read from when mail goes out over SMTP. Without a user of
		// its own it is opened with the SMTP username and password.
		RSVPIMAPHost *string `json:"rsvp_imap_host"`
		RSVPIMAPUser *string `json:"rsvp_imap_user"`
		RSVPIMAPPass *string `json:"rsvp_imap_pass"`
		emailAPIPatch
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.SMTPPort == "" {
		req.SMTPPort = "587"
	} else {
		p, err := strconv.Atoi(req.SMTPPort)
		if err != nil || p < 1 || p > 65535 {
			h.writeError(w, http.StatusBadRequest, "smtp_port must be a number between 1 and 65535")
			return
		}
	}
	if req.EmailFromName == "" {
		req.EmailFromName = "Calnode"
	}
	if req.RSVPAddress != nil {
		*req.RSVPAddress = strings.TrimSpace(*req.RSVPAddress)
		if *req.RSVPAddress != "" && !validRSVPAddress(*req.RSVPAddress) {
			h.writeError(w, http.StatusBadRequest,
				"rsvp_address must be a plain address like rsvp@reply.example.com, without a +tag")
			return
		}
	}
	if req.ResendWebhookSecret != nil {
		*req.ResendWebhookSecret = strings.TrimSpace(*req.ResendWebhookSecret)
		if *req.ResendWebhookSecret != "" && !strings.HasPrefix(*req.ResendWebhookSecret, "whsec_") {
			h.writeError(w, http.StatusBadRequest,
				"resend_webhook_secret must be the webhook's signing secret, starting with whsec_")
			return
		}
	}

	problem, err := req.resolve(r.Context(), h.db, req.ResendAPIKey, req.SMTPHost)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "email settings: read api provider", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if problem != "" {
		h.writeError(w, http.StatusBadRequest, problem)
		return
	}

	boolToInt := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}

	// One transaction for all of it. Saving touches up to three statements (the non-secret
	// columns, then each supplied secret), and a failure partway through would otherwise
	// leave the instance holding a mismatched pair - a new SMTP host with the old password,
	// or an API key without the From address it needs.
	tx, err := h.db.BeginTx(r.Context(), nil)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "email settings: begin", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if _, err := tx.ExecContext(r.Context(), `
		UPDATE server_settings SET
		  smtp_host = ?, smtp_port = ?, smtp_user = ?,
		  smtp_tls = ?, smtp_starttls = ?,
		  email_from = ?, email_from_name = ?,
		  email_provider = ?, email_api_account = ?, email_api_url = ?, email_smtp_fallback = ?,
		  updated_at = datetime('now')
		WHERE id = 1`,
		req.SMTPHost, req.SMTPPort, req.SMTPUser,
		boolToInt(req.SMTPTLS), boolToInt(req.SMTPStartTLS),
		req.EmailFrom, req.EmailFromName,
		*req.Provider, *req.Account, *req.URL, boolToInt(*req.SMTPFallback)); err != nil {
		h.logger.ErrorContext(r.Context(), "email settings: update", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	if req.SMTPPass != "" {
		if err := h.storeEmailSecret(r.Context(), tx, secretSMTPPass, req.SMTPPass); err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: smtp password", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	// A pointer, so "field omitted" (keep) is distinguishable from "" (clear). Without that
	// an admin could never turn the API key back off and return to SMTP.
	if req.ResendAPIKey != nil {
		if err := h.storeEmailSecret(r.Context(), tx, secretResendAPIKey, *req.ResendAPIKey); err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: resend key", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	for which, value := range map[emailSecret]*string{secretEmailAPIKey: req.Key, secretEmailAPISecret: req.Secret} {
		if value == nil {
			continue
		}
		if err := h.storeEmailSecret(r.Context(), tx, which, *value); err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: api credentials", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if req.RSVPAddress != nil {
		if _, err := tx.ExecContext(r.Context(),
			`UPDATE server_settings SET rsvp_address = ?, updated_at = datetime('now') WHERE id = 1`,
			*req.RSVPAddress); err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: rsvp address", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if req.RSVPIMAPHost != nil {
		if _, err := tx.ExecContext(r.Context(),
			`UPDATE server_settings SET rsvp_imap_host = ? WHERE id = 1`, strings.TrimSpace(*req.RSVPIMAPHost)); err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: rsvp mailbox", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if req.RSVPIMAPUser != nil {
		user := strings.TrimSpace(*req.RSVPIMAPUser)
		var storedUser string
		if err := tx.QueryRowContext(r.Context(),
			`SELECT rsvp_imap_user FROM server_settings WHERE id = 1`).Scan(&storedUser); err != nil && !errors.Is(err, sql.ErrNoRows) {
			h.logger.ErrorContext(r.Context(), "email settings: rsvp mailbox", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if _, err := tx.ExecContext(r.Context(),
			`UPDATE server_settings SET rsvp_imap_user = ? WHERE id = 1`, user); err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: rsvp mailbox", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if user == "" || (user != storedUser && req.RSVPIMAPPass == nil) {
			req.RSVPIMAPPass = new(string) // the stored password belongs to the stored user
		}
	}
	if req.RSVPIMAPPass != nil {
		if err := h.storeEmailSecret(r.Context(), tx, secretRSVPIMAPPass, *req.RSVPIMAPPass); err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: rsvp mailbox password", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if req.ResendWebhookSecret != nil {
		if err := h.storeEmailSecret(r.Context(), tx, secretResendWebhook, *req.ResendWebhookSecret); err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: resend webhook secret", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}

	if err := tx.Commit(); err != nil {
		h.logger.ErrorContext(r.Context(), "email settings: commit", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	// Hot-swap the live mailer so changes take effect immediately. Re-read from the DB
	// rather than rebuilding from the request: the request may legitimately omit secrets,
	// and this way the running mailer always matches what was actually persisted.
	if h.live != nil {
		cfg, err := LoadEmailSettingsFromDB(h.db, h.encKey)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "email settings: reload after save", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if cfg == nil {
			h.live.Swap(&mailer.Noop{})
		} else {
			m, transport := h.BuildMailer(*cfg)
			h.live.Swap(m)
			h.logger.InfoContext(r.Context(), "mailer: reconfigured", "transport", string(transport))
		}
	}

	h.GetEmailSettings(w, r)
}

// testEmailTimeout bounds the interactive test-send. Short on purpose: see the call site.
const testEmailTimeout = 12 * time.Second

// testEmailErrorMessage turns a send failure into something an admin can act on.
//
// It takes the active transport because ErrUnreachable is raised by EVERY transport and the
// right advice is opposite in each case. On SMTP, "could not connect" usually means the
// platform is blocking the port and the fix is to switch to the HTTPS API. On the HTTPS
// path, telling an admin to add an API key is nonsense - they already have one, and
// the cause is an ordinary network or provider outage.
func testEmailErrorMessage(err error, transport EmailTransport) string {
	service, address := "", "" // set when delivery goes over an HTTPS API
	if transport == TransportResend {
		service, address = "Resend", "api.resend.com"
	} else if p := mailer.FindAPIProvider(string(transport)); p != nil {
		service, address = p.Name, p.Name
	}

	switch {
	case errors.Is(err, mailer.ErrEmailRejected):
		// The provider understood the request and refused it. Its own explanation is far
		// more useful than anything we could infer (unverified domain, revoked key, bad
		// address), so lead with that.
		return service + " rejected the message: " + err.Error()

	case errors.Is(err, mailer.ErrUnreachable) && service != "":
		return "Could not reach " + address + ". Delivery is set to the " + service + " API over " +
			"HTTPS, so this is usually a network or provider problem. Check that outbound HTTPS " +
			"is allowed, and the API address or region if you entered one, then try again."

	case errors.Is(err, mailer.ErrUnreachable):
		return "Could not reach the SMTP server: the connection timed out or was refused. " +
			"Many hosting platforms block outbound SMTP on their cheaper plans, which looks " +
			"exactly like this even when your username and password are correct. If your " +
			"email service has an API, add its API key under Settings → Email to send over " +
			"HTTPS instead, which is not blocked. Otherwise check the host, port and TLS mode."

	case errors.Is(err, context.DeadlineExceeded) && service != "":
		return "Timed out talking to the " + service + " API. Check outbound HTTPS and try again."

	case errors.Is(err, context.DeadlineExceeded):
		return "Timed out sending the test email. The SMTP server accepted a connection but " +
			"did not finish the exchange in time. Check the port and TLS mode (465 uses " +
			"implicit TLS; 587 uses STARTTLS)."

	default:
		return "Failed to send test email: " + err.Error()
	}
}

// TestEmailConnection handles POST /v1/settings/email/test.
// Admin-only. Sends a plain connection-check email to the authenticated user's address.
func (h *Handler) TestEmailConnection(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireAdmin(w, r)
	if !ok {
		return
	}
	if h.demoMode {
		h.writeError(w, http.StatusServiceUnavailable, "not available in the demo")
		return
	}

	if !h.isEmailEnabled() {
		h.writeError(w, http.StatusServiceUnavailable,
			"Email is not configured — save SMTP settings first")
		return
	}
	// Resolve the active transport so a failure can be explained in terms of the path
	// actually in use. Best-effort: if this read fails the send is still attempted, and the
	// message just falls back to the SMTP-flavoured advice.
	transport := TransportSMTP
	if cfg, cfgErr := LoadEmailSettingsFromDB(h.db, h.encKey); cfgErr == nil && cfg != nil {
		_, transport = BuildMailer(*cfg)
	}

	send := func(m mailer.Mailer, transport EmailTransport) error {
		// Bound this well under the default send timeout. This endpoint is interactive: an
		// admin is watching a spinner, and a long wait reads as "broken UI" rather than
		// "email is misconfigured". Background sends keep the longer default.
		ctx, cancel := context.WithTimeout(r.Context(), testEmailTimeout)
		defer cancel()
		err := m.Send(ctx, mailer.Message{
			To:      []string{user.Email},
			Subject: h.operatorLocale(ctx).T("email_test_subject"),
			Text:    h.operatorLocale(ctx).T("email_test_text"),
		})
		if err != nil {
			h.logger.ErrorContext(ctx, "email connection test: send", "transport", string(transport), "error", err)
		}
		return err
	}

	// With a fallback, send one message over each route and say which one is broken.
	routes := mailer.Routes(h.mailer)
	err := send(routes[0], transport)
	problem := ""
	if err != nil {
		problem = testEmailErrorMessage(err, transport)
	}
	if len(routes) > 1 {
		smtpErr := send(routes[1], TransportSMTP)
		switch {
		case smtpErr != nil && err != nil:
			problem += " The SMTP fallback does not work either: " + testEmailErrorMessage(smtpErr, TransportSMTP)
		case smtpErr != nil:
			problem = "Your email service works, but the SMTP fallback does not: " + testEmailErrorMessage(smtpErr, TransportSMTP)
		case err != nil:
			problem += " The SMTP fallback works, so emails are still being sent."
		}
	}
	if problem != "" {
		h.writeError(w, http.StatusInternalServerError, problem)
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{"sent": true, "to": user.Email, "fallback_sent": len(routes) > 1})
}
