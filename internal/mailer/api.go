package mailer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"time"
)

// apiTimeout bounds one send over an email service's HTTP API.
const apiTimeout = 20 * time.Second

// APIConfig is the admin's configuration for sending through an APIProvider.
type APIConfig struct {
	Provider string // APIProvider.ID
	Key      string
}

// APIProvider describes one email service with an HTTP API. The exported half is what the
// admin UI builds its form from; the rest is how a message is handed over.
type APIProvider struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// PlainInvites marks APIs that cannot carry the method parameter of a calendar
	// attachment, so an invite may show up as a file instead of with RSVP buttons.
	PlainInvites bool `json:"plain_invites"`

	url  string
	auth func(a *API, r *http.Request)
	// body is sent as JSON, without its empty top-level strings and lists.
	body func(a *API, msg Message) map[string]any
}

// APIProviders lists the supported services in the order the admin UI shows them.
var APIProviders = []APIProvider{
	{
		ID: "brevo", Name: "Brevo", PlainInvites: true,
		url:  "https://api.brevo.com/v3/smtp/email",
		auth: func(a *API, r *http.Request) { r.Header.Set("api-key", a.cfg.Key) },
		body: func(a *API, msg Message) map[string]any {
			return map[string]any{
				"sender": a.sender(), "to": recipients(msg),
				"subject": msg.Subject, "textContent": msg.Text, "htmlContent": htmlOrText(msg),
				"attachment": attachments(msg),
			}
		},
	},
}

// FindAPIProvider returns the provider with the given ID, or nil.
func FindAPIProvider(id string) *APIProvider {
	for i := range APIProviders {
		if APIProviders[i].ID == id {
			return &APIProviders[i]
		}
	}
	return nil
}

// API sends email through one of APIProviders.
type API struct {
	provider *APIProvider
	cfg      APIConfig
	from     string
	fromName string
	client   *http.Client
}

// NewAPI constructs a sender for cfg.Provider. An unknown provider is reported by Send, not
// swallowed, so a configuration this build does not understand never looks like delivery.
func NewAPI(cfg APIConfig, from, fromName string) *API {
	return &API{provider: FindAPIProvider(cfg.Provider), cfg: cfg, from: from, fromName: fromName, client: &http.Client{
		// Go drops only its own Authorization header on a cross-host redirect, not a custom
		// credential header, so a redirect is never followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Send delivers msg through the provider's API. Failures are classified like Resend's: 429
// and 5xx are worth another attempt, any other refusal is ErrEmailRejected.
func (a *API) Send(ctx context.Context, msg Message) error {
	if a.provider == nil {
		return fmt.Errorf("mailer: unknown email provider %q", a.cfg.Provider)
	}
	if a.cfg.Key == "" {
		return fmt.Errorf("mailer: %s api key not configured", a.provider.ID)
	}
	if len(msg.To) == 0 {
		return fmt.Errorf("%w: message has no recipient", ErrInvalidRecipient)
	}
	to := make([]string, len(msg.To))
	for i, addr := range msg.To {
		parsed, err := mail.ParseAddress(addr)
		if err != nil {
			return fmt.Errorf("%w: recipient %d", ErrInvalidRecipient, i)
		}
		to[i] = parsed.Address
	}
	msg.To = to

	payload := a.provider.body(a, msg)
	for k, v := range payload {
		// Brevo rejects an empty text or attachment list instead of ignoring it.
		if s, ok := v.(string); ok && s == "" {
			delete(payload, k)
		} else if l, ok := v.([]map[string]string); ok && len(l) == 0 {
			delete(payload, k)
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("mailer: %s marshal: %w", a.provider.ID, err)
	}

	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.provider.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("mailer: %s request: %w", a.provider.ID, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	a.provider.auth(a, req)

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("mailer: %s: %w: %w", a.provider.ID, ErrUnreachable, err)
	}
	defer resp.Body.Close() // #nosec G104 -- response body close error is not actionable

	// A read error is ignored on purpose: after a 2xx the message has been accepted, and
	// reporting a failure would make the queue send it again.
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fmt.Errorf("mailer: %s api %d: %s", a.provider.ID, resp.StatusCode, a.detail(raw))
	default:
		return fmt.Errorf("mailer: %s api %d: %w: %s", a.provider.ID, resp.StatusCode, ErrEmailRejected, a.detail(raw))
	}
}

// detail prepares a response body for an error message. Every service words its errors
// differently, so the body is shown as it came: bounded, and without our key in case a
// service repeats it back.
func (a *API) detail(raw []byte) string {
	s := strings.ReplaceAll(strings.TrimSpace(string(raw)), a.cfg.Key, "[redacted]")
	if s == "" {
		return "no response body"
	}
	if len(s) > 500 {
		s = s[:500] + "..."
	}
	return strings.ToValidUTF8(s, "")
}

// sender is the From address with its display name, without the characters that would end a
// quoted name. Not encoded for a header: these APIs take JSON and do that themselves.
func (a *API) sender() map[string]string {
	s := map[string]string{"email": a.from}
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`"\<>`, r) {
			return -1
		}
		return r
	}, a.fromName))
	if name != "" {
		s["name"] = name
	}
	return s
}

func recipients(msg Message) []map[string]string {
	var out []map[string]string
	for _, to := range msg.To {
		out = append(out, map[string]string{"email": to})
	}
	return out
}

// attachments leaves the content type out: Brevo has no field for it and goes by the filename.
func attachments(msg Message) []map[string]string {
	var out []map[string]string
	for _, att := range msg.Attachments {
		out = append(out, map[string]string{
			"name": att.Filename, "content": base64.StdEncoding.EncodeToString(att.Content),
		})
	}
	return out
}

// htmlOrText is the HTML body, or the text as HTML for APIs that insist on an HTML body.
func htmlOrText(msg Message) string {
	if msg.HTML != "" {
		return msg.HTML
	}
	return strings.ReplaceAll(html.EscapeString(msg.Text), "\n", "<br>\n")
}
