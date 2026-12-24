package mailer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/calnode/calnode/internal/netutil"
)

// apiTimeout bounds one send over an email service's HTTP API, however many calls it takes.
const apiTimeout = 20 * time.Second

// APIConfig is the admin's configuration for sending through an APIProvider.
type APIConfig struct {
	Provider string // APIProvider.ID
	Key      string
	Secret   string // only when the provider has NeedsSecret
	Account  string // what APIProvider.AccountField names
	URL      string // overrides APIProvider.DefaultURL
}

// APIProvider describes one email service with an HTTP API. The exported half is what the
// admin UI builds its form from; the rest is how a message is handed over.
type APIProvider struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	DefaultURL string `json:"default_url"` // empty: self-hosted only, the admin must supply one
	// AlternateURLs are the service's other regions, shown as a hint.
	AlternateURLs []string `json:"alternate_urls,omitempty"`
	NeedsSecret   bool     `json:"needs_secret"`
	// AccountField names the extra non-secret value the API needs: "region", "domain",
	// "project_id", or "" for none. It replaces {account} in DefaultURL and path.
	AccountField string `json:"account_field"`
	// PlainInvites marks APIs that cannot carry the method parameter of a calendar
	// attachment, so an invite may show up as a file instead of with RSVP buttons.
	PlainInvites bool `json:"plain_invites"`
	// Receives says how email sent to the admin's domain can reach Calnode through this
	// service: ReceivesWebhook, ReceivesMailbox, or "" when it cannot (inbound.go).
	Receives string `json:"receives"`

	path string
	auth func(a *API, r *http.Request, body []byte)
	body func(a *API, msg Message) (body []byte, contentType string, err error)
	// refused finds a refusal inside a 2xx response, for APIs that report them that way.
	refused func(body []byte) bool
	// send replaces the single POST above for APIs that need several calls.
	send func(ctx context.Context, a *API, msg Message) error
	// receive reads a delivery of the service's inbound webhook.
	receive func(ctx context.Context, contentType string, body []byte) (ReceivedEmail, error)
}

// APIProviders lists the supported services in the order the admin UI shows them.
//
// Where a service accepts a complete MIME message (SES, SMTP2GO, Mailgun, Postal, Stalwart)
// that is what it gets, because then the calendar part arrives exactly as built.
var APIProviders = []APIProvider{
	{
		ID: "ses", Name: "Amazon SES", DefaultURL: "https://email.{account}.amazonaws.com",
		Receives: ReceivesWebhook, receive: receiveSES,
		NeedsSecret: true, AccountField: "region",
		path: "/v2/email/outbound-emails",
		auth: func(a *API, r *http.Request, body []byte) {
			signV4(r, body, a.cfg.Key, a.cfg.Secret, a.cfg.Account, "ses", time.Now())
		},
		body: func(a *API, msg Message) ([]byte, string, error) {
			raw, err := a.mime(msg)
			if err != nil {
				return nil, "", err
			}
			return jsonBody(map[string]any{
				"Destination": map[string]any{"ToAddresses": msg.To},
				"Content":     map[string]any{"Raw": map[string]any{"Data": raw}},
			})
		},
	},
	{
		ID: "brevo", Name: "Brevo", DefaultURL: "https://api.brevo.com", PlainInvites: true,
		path: "/v3/smtp/email", auth: headerAuth("api-key"),
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"sender":  a.sender("email"),
				"to":      recipients(msg, "email"),
				"subject": msg.Subject, "textContent": msg.Text, "htmlContent": htmlOrText(msg),
				"attachment": attachments(msg, "name", "content", "", nil),
			})
		},
	},
	{
		ID: "elasticemail", Name: "Elastic Email", DefaultURL: "https://api.elasticemail.com",
		path: "/v4/emails/transactional", auth: headerAuth("X-ElasticEmail-ApiKey"),
		body: func(a *API, msg Message) ([]byte, string, error) {
			parts := []map[string]string{{"ContentType": "PlainText", "Content": msg.Text, "Charset": "utf-8"}}
			if msg.HTML != "" {
				parts = append(parts, map[string]string{"ContentType": "HTML", "Content": msg.HTML, "Charset": "utf-8"})
			}
			return jsonBody(map[string]any{
				"Recipients": map[string]any{"To": msg.To},
				"Content": map[string]any{
					"From": a.fromHeader(), "Subject": msg.Subject, "Body": parts,
					"Attachments": attachments(msg, "Name", "BinaryContent", "ContentType", fullType),
				},
			})
		},
	},
	{
		ID: "hyvor", Name: "Hyvor Relay", DefaultURL: "https://relay.hyvor.com",
		path: "/api/console/sends", auth: bearerAuth,
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"from": a.sender("email"), "to": msg.To,
				"subject": msg.Subject, "body_text": msg.Text, "body_html": msg.HTML,
				"attachments": attachments(msg, "name", "content", "content_type", fullType),
			})
		},
	},
	{
		ID: "lettermint", Name: "Lettermint", DefaultURL: "https://api.lettermint.co",
		Receives: ReceivesWebhook, receive: receiveLettermint,
		path: "/v1/send", auth: headerAuth("x-lettermint-token"),
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"from": a.fromHeader(), "to": msg.To,
				"subject": msg.Subject, "text": msg.Text, "html": msg.HTML,
				"attachments": attachments(msg, "filename", "content", "content_type", fullType),
			})
		},
	},
	{
		ID: "mailersend", Name: "MailerSend", DefaultURL: "https://api.mailersend.com", PlainInvites: true,
		Receives: ReceivesWebhook, receive: receiveMailerSend,
		path: "/v1/email", auth: bearerAuth,
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"from": a.sender("email"), "to": recipients(msg, "email"),
				"subject": msg.Subject, "text": msg.Text, "html": msg.HTML,
				"attachments": attachments(msg, "filename", "content", "", nil),
			})
		},
		// 202 with this warning means every recipient is suppressed and nothing was sent.
		refused: func(b []byte) bool { return bytes.Contains(b, []byte("ALL_SUPPRESSED")) },
	},
	{
		ID: "mailgun", Name: "Mailgun", DefaultURL: "https://api.mailgun.net",
		Receives: ReceivesWebhook, receive: receiveMailgun,
		AlternateURLs: []string{"https://api.eu.mailgun.net"}, AccountField: "domain",
		path: "/v3/{account}/messages.mime",
		auth: func(a *API, r *http.Request, _ []byte) { r.SetBasicAuth("api", a.cfg.Key) },
		body: func(a *API, msg Message) ([]byte, string, error) {
			raw, err := a.mime(msg)
			if err != nil {
				return nil, "", err
			}
			// Writes to a bytes.Buffer cannot fail.
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			for _, to := range msg.To {
				_ = w.WriteField("to", to)
			}
			f, _ := w.CreateFormFile("message", "message.eml")
			_, _ = f.Write(raw)
			_ = w.Close()
			return buf.Bytes(), w.FormDataContentType(), nil
		},
	},
	{
		ID: "mailjet", Name: "Mailjet", DefaultURL: "https://api.mailjet.com", NeedsSecret: true,
		path: "/v3.1/send",
		auth: func(a *API, r *http.Request, _ []byte) { r.SetBasicAuth(a.cfg.Key, a.cfg.Secret) },
		body: func(a *API, msg Message) ([]byte, string, error) {
			from := map[string]string{"Email": a.from}
			if name := a.displayName(); name != "" {
				from["Name"] = name
			}
			m := map[string]any{
				"From": from, "To": recipients(msg, "Email"),
				"Subject": msg.Subject, "TextPart": msg.Text,
			}
			if msg.HTML != "" {
				m["HTMLPart"] = msg.HTML
			}
			if len(msg.Attachments) > 0 {
				m["Attachments"] = attachments(msg, "Filename", "Base64Content", "ContentType", fullType)
			}
			return jsonBody(map[string]any{"Messages": []any{m}})
		},
		refused: func(b []byte) bool {
			var r struct{ Messages []struct{ Status string } }
			return json.Unmarshal(b, &r) == nil && len(r.Messages) > 0 && r.Messages[0].Status == "error"
		},
	},
	{
		ID: "mailtrap", Name: "Mailtrap", DefaultURL: "https://send.api.mailtrap.io",
		path: "/api/send", auth: bearerAuth,
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"from": a.sender("email"), "to": recipients(msg, "email"),
				"subject": msg.Subject, "text": msg.Text, "html": msg.HTML,
				"attachments": attachments(msg, "filename", "content", "type", fullType),
			})
		},
	},
	{
		ID: "plunk", Name: "Plunk", DefaultURL: "https://next-api.useplunk.com",
		path: "/v1/send", auth: bearerAuth,
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"from": a.sender("email"), "to": msg.To,
				// Plunk has no plain-text field; it derives that part from the HTML.
				"subject": msg.Subject, "body": htmlOrText(msg),
				"attachments": attachments(msg, "filename", "content", "contentType", fullType),
			})
		},
	},
	{
		ID: "postal", Name: "Postal",
		Receives: ReceivesWebhook, receive: receivePostal,
		path: "/api/v1/send/raw", auth: headerAuth("X-Server-API-Key"),
		body: func(a *API, msg Message) ([]byte, string, error) {
			raw, err := a.mime(msg)
			if err != nil {
				return nil, "", err
			}
			return jsonBody(map[string]any{"mail_from": a.from, "rcpt_to": msg.To, "data": raw})
		},
		// Postal answers 200 to everything and puts the outcome in the body.
		refused: func(b []byte) bool {
			var r struct{ Status string }
			return json.Unmarshal(b, &r) != nil || r.Status != "success"
		},
	},
	{
		ID: "postmark", Name: "Postmark", DefaultURL: "https://api.postmarkapp.com",
		Receives: ReceivesWebhook, receive: receivePostmark,
		path: "/email", auth: headerAuth("X-Postmark-Server-Token"),
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"From": a.fromHeader(), "To": strings.Join(msg.To, ","),
				"Subject": msg.Subject, "TextBody": msg.Text, "HtmlBody": msg.HTML,
				"Attachments": attachments(msg, "Name", "Content", "ContentType", fullType),
			})
		},
		refused: func(b []byte) bool {
			var r struct{ ErrorCode int }
			return json.Unmarshal(b, &r) == nil && r.ErrorCode != 0
		},
	},
	{
		ID: "scaleway", Name: "Scaleway TEM", DefaultURL: "https://api.scaleway.com",
		AccountField: "project_id", PlainInvites: true,
		path: "/transactional-email/v1alpha1/regions/fr-par/emails", auth: headerAuth("X-Auth-Token"),
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"project_id": a.cfg.Account,
				"from":       a.sender("email"), "to": recipients(msg, "email"),
				"subject": msg.Subject, "text": msg.Text, "html": msg.HTML,
				// Scaleway checks the type against a fixed list that has the bare
				// text/calendar, so parameters could cost us the whole message.
				"attachments": attachments(msg, "name", "content", "type", bareType),
			})
		},
	},
	{
		ID: "sendgrid", Name: "SendGrid", DefaultURL: "https://api.sendgrid.com",
		Receives: ReceivesWebhook, receive: receiveSendGrid,
		AlternateURLs: []string{"https://api.eu.sendgrid.com"},
		path:          "/v3/mail/send", auth: bearerAuth,
		body: func(a *API, msg Message) ([]byte, string, error) {
			content := []map[string]string{{"type": "text/plain", "value": msg.Text}}
			if msg.HTML != "" {
				content = append(content, map[string]string{"type": "text/html", "value": msg.HTML})
			}
			return jsonBody(map[string]any{
				"personalizations": []any{map[string]any{"to": recipients(msg, "email")}},
				"from":             a.sender("email"), "subject": msg.Subject, "content": content,
				"attachments": attachments(msg, "filename", "content", "type", methodType),
			})
		},
	},
	{
		ID: "smtp2go", Name: "SMTP2GO", DefaultURL: "https://api.smtp2go.com",
		AlternateURLs: []string{"https://eu-api.smtp2go.com", "https://us-api.smtp2go.com", "https://au-api.smtp2go.com"},
		path:          "/v3/email/mime", auth: headerAuth("X-Smtp2go-Api-Key"),
		body: func(a *API, msg Message) ([]byte, string, error) {
			raw, err := a.mime(msg)
			if err != nil {
				return nil, "", err
			}
			return jsonBody(map[string]any{"mime_email": raw})
		},
		refused: func(b []byte) bool {
			var r struct{ Data struct{ Failed int } }
			return json.Unmarshal(b, &r) == nil && r.Data.Failed > 0
		},
	},
	{ID: "stalwart", Name: "Stalwart", Receives: ReceivesMailbox, auth: bearerAuth, send: sendJMAP},
	{
		ID: "usesend", Name: "useSend", DefaultURL: "https://app.usesend.com", PlainInvites: true,
		path: "/api/v1/emails", auth: bearerAuth,
		body: func(a *API, msg Message) ([]byte, string, error) {
			return jsonBody(map[string]any{
				"from": a.fromHeader(), "to": msg.To,
				"subject": msg.Subject, "text": msg.Text, "html": msg.HTML,
				"attachments": attachments(msg, "filename", "content", "", nil),
			})
		},
	},
	{
		ID: "zeptomail", Name: "Zoho ZeptoMail", DefaultURL: "https://cpaas.zoho.com",
		AlternateURLs: []string{"https://cpaas.zoho.eu", "https://cpaas.zoho.in"},
		path:          "/v1.1/email",
		auth: func(a *API, r *http.Request, _ []byte) {
			// Zoho's console shows the token with this prefix, so it gets pasted along.
			const scheme = "Zoho-enczapikey "
			r.Header.Set("Authorization", scheme+strings.TrimPrefix(a.cfg.Key, scheme))
		},
		body: func(a *API, msg Message) ([]byte, string, error) {
			var to []any
			for _, r := range recipients(msg, "address") {
				to = append(to, map[string]any{"email_address": r})
			}
			return jsonBody(map[string]any{
				"from": a.sender("address"), "to": to,
				"subject": msg.Subject, "textbody": msg.Text, "htmlbody": msg.HTML,
				"attachments": attachments(msg, "name", "content", "mime_type", fullType),
			})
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
		// Go drops only its own Authorization header on a cross-host redirect, not the
		// custom headers most of these services use, so a redirect is never followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if cfg.URL != "" {
		c.Transport = netutil.MetadataSafeTransport(slog.Default(), "mailer: SSRF block")
	}
	return &API{provider: FindAPIProvider(cfg.Provider), cfg: cfg, from: from, fromName: fromName, client: c}
}

// Send delivers msg through the provider's API.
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

	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()

	if a.provider.send != nil {
		return a.provider.send(ctx, a, msg)
	}
	body, contentType, err := a.provider.body(a, msg)
	if err != nil {
		return err
	}
	resp, err := a.do(ctx, http.MethodPost, a.provider.path, contentType, body)
	if err != nil {
		return err
	}
	if a.provider.refused != nil && a.provider.refused(resp) {
		return fmt.Errorf("mailer: %s: %w: %s", a.provider.ID, ErrEmailRejected, a.detail(resp))
	}
	return nil
}

// do makes one authenticated call and returns the response body of a 2xx. Failures are
// classified like Resend's: 429 and 5xx are worth another attempt, anything else is not.
func (a *API) do(ctx context.Context, method, path, contentType string, body []byte) ([]byte, error) {
	base := a.cfg.URL
	if base == "" {
		base = a.provider.DefaultURL
	}
	target := strings.ReplaceAll(strings.TrimRight(base, "/")+path, "{account}", url.PathEscape(a.cfg.Account))
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("mailer: %s request: %w", a.provider.ID, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	a.provider.auth(a, req, body)

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mailer: %s: %w: %w", a.provider.ID, ErrUnreachable, err)
	}
	defer resp.Body.Close() // #nosec G104 -- response body close error is not actionable

	// A read error is ignored on purpose: after a 2xx the message has been accepted, and
	// reporting a failure would make the queue send it again.
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return raw, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return nil, fmt.Errorf("mailer: %s api %d: %s", a.provider.ID, resp.StatusCode, a.detail(raw))
	default:
		return nil, fmt.Errorf("mailer: %s api %d: %w: %s", a.provider.ID, resp.StatusCode, ErrEmailRejected, a.detail(raw))
	}
}

// detail prepares a response body for an error message. Every service words its errors
// differently, so the body is shown as it came: bounded, and without our credentials, which
// Postal for one repeats back when it does not recognise them.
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

// displayName is the sender name without the characters that would end a quoted name.
func (a *API) displayName() string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`"\<>`, r) {
			return -1
		}
		return r
	}, a.fromName))
}

// fromHeader is the sender as `"Name" <address>`. Not mail.Address.String: that encodes a
// non-ASCII name for a header, and these APIs take JSON and do that themselves.
func (a *API) fromHeader() string {
	if name := a.displayName(); name != "" {
		return `"` + name + `" <` + a.from + `>`
	}
	return a.from
}

// sender is the sender as an object, with the address under addressKey.
func (a *API) sender(addressKey string) map[string]string {
	s := map[string]string{addressKey: a.from}
	if name := a.displayName(); name != "" {
		s["name"] = name
	}
	return s
}

func recipients(msg Message, addressKey string) []map[string]string {
	var out []map[string]string
	for _, to := range msg.To {
		out = append(out, map[string]string{addressKey: to})
	}
	return out
}

// attachments renders msg's attachments under a provider's key names. An empty typeKey
// leaves the type out, for APIs that derive it from the filename.
func attachments(msg Message, nameKey, contentKey, typeKey string, typeOf func(string) string) []map[string]string {
	var out []map[string]string
	for _, att := range msg.Attachments {
		m := map[string]string{
			nameKey:    att.Filename,
			contentKey: base64.StdEncoding.EncodeToString(att.Content),
		}
		if typeKey != "" {
			m[typeKey] = typeOf(att.ContentType)
		}
		out = append(out, m)
	}
	return out
}

// fullType keeps every parameter. For an invite, method=REQUEST is what makes a mail client
// show RSVP buttons rather than a file.
func fullType(t string) string { return t }

// bareType drops all parameters.
func bareType(t string) string {
	if mt, _, err := mime.ParseMediaType(t); err == nil {
		return mt
	}
	return t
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

// jsonBody marshals a payload without its empty top-level fields; several APIs reject an
// empty html or attachments instead of ignoring it.
func jsonBody(m map[string]any) ([]byte, string, error) {
	for k, v := range m {
		if s, ok := v.(string); ok && s == "" {
			delete(m, k)
		}
		if l, ok := v.([]map[string]string); ok && len(l) == 0 {
			delete(m, k)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, "", fmt.Errorf("mailer: marshal: %w", err)
	}
	return b, "application/json", nil
}

func headerAuth(name string) func(*API, *http.Request, []byte) {
	return func(a *API, r *http.Request, _ []byte) { r.Header.Set(name, a.cfg.Key) }
}

func bearerAuth(a *API, r *http.Request, _ []byte) {
	r.Header.Set("Authorization", "Bearer "+a.cfg.Key)
}

// sendJMAP submits msg over JMAP (RFC 8621), Stalwart's HTTP API: store the message, submit
// it, and remove it again, so like SMTP submission it leaves no copy behind.
//
// The paths are the ones Stalwart documents rather than the URLs in its session response:
// those are built from the server's public URL, and the API key should only ever go to the
// address the admin entered.
func sendJMAP(ctx context.Context, a *API, msg Message) error {
	raw, err := a.mime(msg)
	if err != nil {
		return err
	}
	refuse := func(why string) error {
		return fmt.Errorf("mailer: stalwart: %w: %s", ErrEmailRejected, why)
	}

	resp, err := a.do(ctx, http.MethodGet, "/jmap/session", "", nil)
	if err != nil {
		return err
	}
	var session struct {
		PrimaryAccounts map[string]string `json:"primaryAccounts"`
	}
	if err := json.Unmarshal(resp, &session); err != nil {
		return fmt.Errorf("mailer: stalwart session: %w", err)
	}
	account := session.PrimaryAccounts["urn:ietf:params:jmap:submission"]
	if account == "" {
		return refuse("this API key belongs to an account that may not send mail")
	}

	resp, err = a.do(ctx, http.MethodPost, "/jmap/upload/"+url.PathEscape(account)+"/", "message/rfc822", raw)
	if err != nil {
		return err
	}
	var blob struct {
		BlobID string `json:"blobId"`
	}
	if err := json.Unmarshal(resp, &blob); err != nil {
		return fmt.Errorf("mailer: stalwart upload: %w", err)
	}

	type object struct {
		ID    string `json:"id"`
		Role  string `json:"role"`
		Email string `json:"email"`
	}
	var mailboxes, identities struct {
		List []object `json:"list"`
	}
	if err := a.jmap(ctx, "Mailbox/get", map[string]any{"accountId": account, "ids": nil}, &mailboxes); err != nil {
		return err
	}
	if err := a.jmap(ctx, "Identity/get", map[string]any{"accountId": account, "ids": nil}, &identities); err != nil {
		return err
	}
	if len(mailboxes.List) == 0 {
		return refuse("the account has no mailbox")
	}
	mailbox := mailboxes.List[0].ID
	for _, m := range mailboxes.List {
		if m.Role == "drafts" {
			mailbox = m.ID
		}
	}
	identity := ""
	for _, i := range identities.List {
		if strings.EqualFold(i.Email, a.from) {
			identity = i.ID
		}
	}
	if identity == "" {
		return refuse("the account may not send as " + a.from)
	}

	type setResponse struct {
		Created    map[string]object          `json:"created"`
		NotCreated map[string]json.RawMessage `json:"notCreated"`
	}
	var imported, submitted setResponse
	if err := a.jmap(ctx, "Email/import", map[string]any{
		"accountId": account,
		"emails": map[string]any{"m": map[string]any{
			"blobId": blob.BlobID, "mailboxIds": map[string]bool{mailbox: true},
			"keywords": map[string]bool{"$draft": true, "$seen": true},
		}},
	}, &imported); err != nil {
		return err
	}
	email := imported.Created["m"].ID
	if email == "" {
		return refuse(a.detail(imported.NotCreated["m"]))
	}

	err = a.jmap(ctx, "EmailSubmission/set", map[string]any{
		"accountId": account,
		"create":    map[string]any{"s": map[string]any{"identityId": identity, "emailId": email}},
	}, &submitted)
	// Best effort, and whatever the submission's outcome: the queue holds its own copy, and
	// a retry imports the message again.
	_ = a.jmap(ctx, "Email/set", map[string]any{"accountId": account, "destroy": []string{email}}, nil)
	if err != nil {
		return err
	}
	if _, ok := submitted.Created["s"]; !ok {
		return refuse(a.detail(submitted.NotCreated["s"]))
	}
	return nil
}

// jmap makes one JMAP method call and decodes its arguments into out.
func (a *API) jmap(ctx context.Context, method string, args map[string]any, out any) error {
	body, contentType, err := jsonBody(map[string]any{
		"using": []string{
			"urn:ietf:params:jmap:core", "urn:ietf:params:jmap:mail", "urn:ietf:params:jmap:submission",
		},
		"methodCalls": []any{[]any{method, args, "0"}},
	})
	if err != nil {
		return err
	}
	resp, err := a.do(ctx, http.MethodPost, "/jmap/", contentType, body)
	if err != nil {
		return err
	}
	var r struct {
		MethodResponses [][]json.RawMessage `json:"methodResponses"`
	}
	if err := json.Unmarshal(resp, &r); err != nil {
		return fmt.Errorf("mailer: stalwart %s: %w", method, err)
	}
	if len(r.MethodResponses) == 0 || len(r.MethodResponses[0]) < 2 {
		return errors.New("mailer: stalwart " + method + ": empty response")
	}
	if name := string(r.MethodResponses[0][0]); name != `"`+method+`"` {
		return fmt.Errorf("mailer: stalwart %s: %w: %s", method, ErrEmailRejected, a.detail(r.MethodResponses[0][1]))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(r.MethodResponses[0][1], out); err != nil {
		return fmt.Errorf("mailer: stalwart %s: %w", method, err)
	}
	return nil
}
