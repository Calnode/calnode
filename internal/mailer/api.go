package mailer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/calnode/calnode/internal/netutil"
)

// apiTimeout bounds one send over an email service's HTTP API.
const apiTimeout = 20 * time.Second

// APIConfig is the admin's configuration for sending through an APIProvider.
type APIConfig struct {
	Provider string // APIProvider.ID
	Key      string
	Secret   string // only when the provider has NeedsSecret
	Region   string // only when the provider has NeedsRegion
	URL      string // overrides APIProvider.DefaultURL
}

// APIProvider describes one email service with an HTTP API. The exported half is what the
// admin UI builds its form from; the rest is how a message is handed over.
type APIProvider struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	DefaultURL string `json:"default_url"` // {region} is replaced by APIConfig.Region
	// AlternateURLs are the service's other regions, shown as a hint.
	AlternateURLs []string `json:"alternate_urls,omitempty"`
	NeedsSecret   bool     `json:"needs_secret"`
	NeedsRegion   bool     `json:"needs_region"`
	// PlainInvites marks APIs that cannot carry the method parameter of a calendar
	// attachment, so an invite may show up as a file instead of with RSVP buttons.
	PlainInvites bool `json:"plain_invites"`
	// Receives says the service can pass email sent to the admin's domain on to Calnode
	// (inbound.go), which RSVP tracking needs.
	Receives bool `json:"receives"`

	path string
	auth func(a *API, r *http.Request, body []byte)
	// body is sent as JSON, without its empty top-level strings and lists.
	body func(a *API, msg Message) (map[string]any, error)
	// receive reads a delivery of the service's inbound webhook.
	receive func(ctx context.Context, contentType string, body []byte) (ReceivedEmail, error)
}

// APIProviders lists the supported services in the order the admin UI shows them.
var APIProviders = []APIProvider{
	{
		ID: "ses", Name: "Amazon SES", DefaultURL: "https://email.{region}.amazonaws.com",
		NeedsSecret: true, NeedsRegion: true, Receives: true, receive: receiveSES,
		path: "/v2/email/outbound-emails",
		auth: func(a *API, r *http.Request, body []byte) {
			signV4(r, body, a.cfg.Key, a.cfg.Secret, a.cfg.Region, "ses", time.Now())
		},
		// SES takes a complete MIME message, so the calendar part arrives exactly as built.
		body: func(a *API, msg Message) (map[string]any, error) {
			raw, err := a.mime(msg)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"Destination": map[string]any{"ToAddresses": msg.To},
				"Content":     map[string]any{"Raw": map[string]any{"Data": raw}},
			}, nil
		},
	},
	{
		ID: "brevo", Name: "Brevo", DefaultURL: "https://api.brevo.com", PlainInvites: true,
		path: "/v3/smtp/email",
		auth: func(a *API, r *http.Request, _ []byte) { r.Header.Set("api-key", a.cfg.Key) },
		body: func(a *API, msg Message) (map[string]any, error) {
			return map[string]any{
				"sender": a.sender(), "to": recipients(msg),
				"subject": msg.Subject, "textContent": msg.Text, "htmlContent": htmlOrText(msg),
				"attachment": attachments(msg, "name", "", nil),
			}, nil
		},
	},
	{
		ID: "hyvor", Name: "Hyvor Relay", DefaultURL: "https://relay.hyvor.com",
		path: "/api/console/sends", auth: bearerAuth,
		body: func(a *API, msg Message) (map[string]any, error) {
			return map[string]any{
				"from": a.sender(), "to": msg.To,
				"subject": msg.Subject, "body_text": msg.Text, "body_html": msg.HTML,
				// The full type: method=REQUEST is what makes a mail client show RSVP buttons.
				"attachments": attachments(msg, "name", "content_type", func(t string) string { return t }),
			}, nil
		},
	},
	{
		ID: "sendgrid", Name: "SendGrid", DefaultURL: "https://api.sendgrid.com",
		AlternateURLs: []string{"https://api.eu.sendgrid.com"}, Receives: true, receive: receiveSendGrid,
		path: "/v3/mail/send", auth: bearerAuth,
		body: func(a *API, msg Message) (map[string]any, error) {
			content := []map[string]string{{"type": "text/plain", "value": msg.Text}}
			if msg.HTML != "" {
				content = append(content, map[string]string{"type": "text/html", "value": msg.HTML})
			}
			return map[string]any{
				"personalizations": []any{map[string]any{"to": recipients(msg)}},
				"from":             a.sender(), "subject": msg.Subject, "content": content,
				"attachments": attachments(msg, "filename", "type", methodType),
			}, nil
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
	c := &http.Client{
		// Go drops only its own Authorization header on a cross-host redirect, not a custom
		// credential header, so a redirect is never followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if cfg.URL != "" {
		c.Transport = netutil.MetadataSafeTransport(slog.Default(), "mailer: SSRF block")
	}
	return &API{provider: FindAPIProvider(cfg.Provider), cfg: cfg, from: from, fromName: fromName, client: c}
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

	payload, err := a.provider.body(a, msg)
	if err != nil {
		return err
	}
	for k, v := range payload {
		// Several APIs reject an empty html or attachments instead of ignoring it.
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

	base := a.cfg.URL
	if base == "" {
		base = a.provider.DefaultURL
	}
	target := strings.ReplaceAll(strings.TrimRight(base, "/")+a.provider.path, "{region}", url.PathEscape(a.cfg.Region))
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("mailer: %s request: %w", a.provider.ID, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	a.provider.auth(a, req, body)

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
// differently, so the body is shown as it came: bounded, and without our credentials in case
// a service repeats them back.
func (a *API) detail(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	for _, secret := range []string{a.cfg.Key, a.cfg.Secret} {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	if s == "" {
		return "no response body"
	}
	if len(s) > 500 {
		s = s[:500] + "..."
	}
	return strings.ToValidUTF8(s, "")
}

// mime builds the complete message, 7-bit clean because SES requires that.
func (a *API) mime(msg Message) ([]byte, error) {
	return (&SMTP{from: a.from, fromName: a.fromName, base64Body: true}).buildRaw(msg)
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

// attachments renders msg's attachments under a provider's key names. An empty typeKey
// leaves the type out, for APIs that derive it from the filename.
func attachments(msg Message, nameKey, typeKey string, typeOf func(string) string) []map[string]string {
	var out []map[string]string
	for _, att := range msg.Attachments {
		m := map[string]string{
			nameKey:   att.Filename,
			"content": base64.StdEncoding.EncodeToString(att.Content),
		}
		if typeKey != "" {
			m[typeKey] = typeOf(att.ContentType)
		}
		out = append(out, m)
	}
	return out
}

// methodType keeps only method: SendGrid refuses a semicolon in an attachment type, with
// "text/calendar; method=REQUEST" as the one exception.
func methodType(t string) string {
	mt, params, err := mime.ParseMediaType(t)
	if err != nil {
		return t
	}
	if m := params["method"]; m != "" {
		return mt + "; method=" + m
	}
	return mt
}

// htmlOrText is the HTML body, or the text as HTML for APIs that insist on an HTML body.
func htmlOrText(msg Message) string {
	if msg.HTML != "" {
		return msg.HTML
	}
	return strings.ReplaceAll(html.EscapeString(msg.Text), "\n", "<br>\n")
}

func bearerAuth(a *API, r *http.Request, _ []byte) {
	r.Header.Set("Authorization", "Bearer "+a.cfg.Key)
}
