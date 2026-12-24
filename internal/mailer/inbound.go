package mailer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/emersion/go-msgauth/dkim"

	"github.com/calnode/calnode/internal/netutil"
)

// Receiving email through the services in APIProviders, for RSVP tracking. Only services
// that hand over the original message can do it: the calendar reply is an attachment-like
// part several of them drop, and DKIM can only be checked on the original bytes.

// Values of APIProvider.Receives.
const (
	ReceivesWebhook = "webhook" // posts each received message to a URL
	ReceivesMailbox = "mailbox" // is itself a mail server, so its mailbox can be read
)

// Receive reads one webhook delivery. A delivery that is no email (a test ping, a
// subscription handshake) comes back without Raw.
func (p *APIProvider) Receive(ctx context.Context, contentType string, body []byte) (ReceivedEmail, error) {
	if p.receive == nil {
		return ReceivedEmail{}, fmt.Errorf("mailer: %s cannot receive email", p.ID)
	}
	msg, err := p.receive(ctx, contentType, body)
	if err != nil {
		return ReceivedEmail{}, fmt.Errorf("mailer: %s inbound: %w", p.ID, err)
	}
	return msg, nil
}

func receivePostmark(_ context.Context, _ string, body []byte) (ReceivedEmail, error) {
	var m struct {
		OriginalRecipient string
		RawEmail          string // only with "Include raw email content" switched on
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return ReceivedEmail{}, err
	}
	if m.OriginalRecipient != "" && m.RawEmail == "" {
		return ReceivedEmail{}, errors.New(`no raw email in the webhook; switch on "Include raw email content in JSON payload"`)
	}
	return ReceivedEmail{Raw: []byte(m.RawEmail), Recipients: []string{m.OriginalRecipient}}, nil
}

func receiveSendGrid(_ context.Context, contentType string, body []byte) (ReceivedEmail, error) {
	form, err := formValues(contentType, body)
	if err != nil {
		return ReceivedEmail{}, err
	}
	var envelope struct {
		To []string `json:"to"`
	}
	if err := json.Unmarshal([]byte(form.Get("envelope")), &envelope); err != nil {
		return ReceivedEmail{}, fmt.Errorf("envelope: %w", err)
	}
	if form.Get("email") == "" {
		return ReceivedEmail{}, errors.New(`no raw email in the webhook; switch on "POST the raw, full MIME message"`)
	}
	return ReceivedEmail{Raw: []byte(form.Get("email")), Recipients: envelope.To}, nil
}

func receiveMailgun(_ context.Context, contentType string, body []byte) (ReceivedEmail, error) {
	form, err := formValues(contentType, body)
	if err != nil {
		return ReceivedEmail{}, err
	}
	if form.Get("recipient") != "" && form.Get("body-mime") == "" {
		return ReceivedEmail{}, errors.New("no raw email in the webhook; the forward URL must end in \"mime\"")
	}
	return ReceivedEmail{Raw: []byte(form.Get("body-mime")), Recipients: []string{form.Get("recipient")}}, nil
}

func receiveMailerSend(_ context.Context, _ string, body []byte) (ReceivedEmail, error) {
	var m struct {
		Data struct {
			Raw        string `json:"raw"`
			Recipients struct {
				RcptTo []struct {
					Email string `json:"email"`
				} `json:"rcptTo"`
			} `json:"recipients"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return ReceivedEmail{}, err
	}
	got := ReceivedEmail{Raw: []byte(m.Data.Raw)}
	for _, r := range m.Data.Recipients.RcptTo {
		got.Recipients = append(got.Recipients, r.Email)
	}
	return got, nil
}

func receivePostal(_ context.Context, contentType string, body []byte) (ReceivedEmail, error) {
	var m struct {
		RcptTo  string `json:"rcpt_to"`
		Message string `json:"message"`
	}
	if mt, _, _ := mime.ParseMediaType(contentType); mt == "application/json" {
		if err := json.Unmarshal(body, &m); err != nil {
			return ReceivedEmail{}, err
		}
	} else {
		form, err := formValues(contentType, body)
		if err != nil {
			return ReceivedEmail{}, err
		}
		m.RcptTo, m.Message = form.Get("rcpt_to"), form.Get("message")
	}
	if m.RcptTo != "" && m.Message == "" {
		return ReceivedEmail{}, errors.New("no raw email in the webhook; set the HTTP endpoint's format to the raw message")
	}
	raw, err := base64.StdEncoding.DecodeString(m.Message)
	return ReceivedEmail{Raw: raw, Recipients: []string{m.RcptTo}}, err
}

func receiveLettermint(ctx context.Context, _ string, body []byte) (ReceivedEmail, error) {
	var m struct {
		Event string `json:"event"`
		Data  struct {
			Recipient string `json:"recipient"`
			Auth      struct {
				DMARC struct {
					Result string `json:"result"`
				} `json:"dmarc"`
			} `json:"authentication_results"`
			Raw struct {
				URL string `json:"url"`
			} `json:"raw"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &m); err != nil || m.Event != "message.inbound" {
		return ReceivedEmail{}, err
	}
	if m.Data.Raw.URL == "" {
		return ReceivedEmail{}, errors.New("no raw email in the webhook; the route must keep messages for more than one day")
	}
	raw, err := getURL(ctx, m.Data.Raw.URL)
	return ReceivedEmail{Raw: raw, Recipients: []string{m.Data.Recipient}, DMARC: m.Data.Auth.DMARC.Result}, err
}

var snsHost = regexp.MustCompile(`^sns\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)

// receiveSES reads an SES receipt rule's SNS action. SNS first asks to confirm the
// subscription by visiting a URL, which is done here so the admin does not have to.
func receiveSES(ctx context.Context, _ string, body []byte) (ReceivedEmail, error) {
	var sns struct{ Type, SubscribeURL, Message string }
	if err := json.Unmarshal(body, &sns); err != nil {
		return ReceivedEmail{}, err
	}
	switch sns.Type {
	case "SubscriptionConfirmation":
		u, err := url.Parse(sns.SubscribeURL)
		if err != nil || u.Scheme != "https" || !snsHost.MatchString(u.Host) {
			return ReceivedEmail{}, errors.New("subscription confirmation does not point at Amazon SNS")
		}
		_, err = getURL(ctx, sns.SubscribeURL)
		return ReceivedEmail{}, err
	case "Notification":
	default:
		return ReceivedEmail{}, nil
	}
	var m struct {
		Content string `json:"content"`
		Receipt struct {
			Recipients   []string `json:"recipients"`
			DMARCVerdict struct {
				Status string `json:"status"`
			} `json:"dmarcVerdict"`
		} `json:"receipt"`
	}
	// SNS also publishes plain-text test messages; those are no email.
	if json.Unmarshal([]byte(sns.Message), &m) != nil {
		return ReceivedEmail{}, nil
	}
	raw := []byte(m.Content)
	if !strings.Contains(m.Content, ":") { // the rule's Base64 option; an email always has a colon
		var err error
		if raw, err = base64.StdEncoding.DecodeString(m.Content); err != nil {
			return ReceivedEmail{}, err
		}
	}
	return ReceivedEmail{Raw: raw, Recipients: m.Receipt.Recipients, DMARC: strings.ToLower(m.Receipt.DMARCVerdict.Status)}, nil
}

// formValues reads the fields of a form post, multipart or urlencoded.
func formValues(contentType string, body []byte) (url.Values, error) {
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, fmt.Errorf("content type: %w", err)
	}
	if mt != "multipart/form-data" {
		return url.ParseQuery(string(body))
	}
	form, err := multipart.NewReader(bytes.NewReader(body), params["boundary"]).ReadForm(maxRawEmail)
	if err != nil {
		return nil, err
	}
	defer form.RemoveAll() //nolint:errcheck // temp files of a request already answered for
	return form.Value, nil
}

// getURL fetches a URL a webhook pointed at. The URL comes from outside, so it may not lead
// into the private network, nor redirect.
func getURL(ctx context.Context, target string) ([]byte, error) {
	if !strings.HasPrefix(target, "https://") {
		return nil, errors.New("refusing a link that is not https")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	c := &http.Client{
		Timeout: apiTimeout, Transport: inboundTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() // #nosec G104 -- response body close error is not actionable
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: status %d", req.URL.Host, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxRawEmail))
}

// Vars so tests can stand in for the network.
var (
	inboundTransport http.RoundTripper = netutil.SafeTransport(slog.Default(), "mailer: SSRF block")
	lookupTXT                          = net.DefaultResolver.LookupTXT
)

// addressParser takes a name in any charset: only the address counts, so names stay as is.
var addressParser = mail.AddressParser{WordDecoder: &mime.WordDecoder{
	CharsetReader: func(_ string, r io.Reader) (io.Reader, error) { return r, nil },
}}

// VerifySender sets From from the message itself and establishes whether its domain really
// sent it. Unless the service already reported a DMARC pass, that is decided here, by
// checking the DKIM signature. A returned error is temporary (DNS): trying again can help.
//
// shortcut: DKIM only, because SPF needs the sender's IP address. A Microsoft 365 domain that
// never enabled DKIM is therefore not recognised; add SPF for services that report it if
// that turns out to matter.
func (e *ReceivedEmail) VerifySender(ctx context.Context) error {
	e.From, e.DKIM = "", ""
	msg, err := mail.ReadMessage(bytes.NewReader(e.Raw))
	// Exactly one From: a signature covers the last one, while Get returns the first.
	if err != nil || len(msg.Header["From"]) != 1 {
		return nil
	}
	from, err := addressParser.Parse(msg.Header.Get("From"))
	if err != nil {
		return nil
	}
	e.From = from.Address
	if e.SenderAuthenticated() {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	checks, err := dkim.VerifyWithOptions(bytes.NewReader(e.Raw), &dkim.VerifyOptions{
		LookupTXT:        func(name string) ([]string, error) { return lookupTXT(ctx, name) },
		MaxVerifications: 5,
	})
	if err != nil && !errors.Is(err, dkim.ErrTooManySignatures) {
		return nil
	}
	_, domain, _ := strings.Cut(strings.ToLower(from.Address), "@")
	var temporary error
	for _, c := range checks {
		signer := strings.ToLower(c.Domain)
		if domain != signer && !strings.HasSuffix(domain, "."+signer) {
			continue
		}
		if c.Err == nil {
			e.DKIM = "pass"
			return nil
		}
		if dkim.IsTempFail(c.Err) {
			temporary = c.Err
		}
	}
	return temporary
}
