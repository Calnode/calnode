package mailer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/emersion/go-msgauth/dkim"
)

const replyTo = "rsvp+token@reply.example.com"

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// signedReply is a message from `from`, DKIM-signed by domain, whose key is put in DNS.
func signedReply(t *testing.T, from, domain string) []byte {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	prev := lookupTXT
	lookupTXT = func(_ context.Context, name string) ([]string, error) {
		if name != "sel._domainkey."+domain {
			return nil, &net.DNSError{IsNotFound: true}
		}
		return []string{"v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(pub)}, nil
	}
	t.Cleanup(func() { lookupTXT = prev })
	msg := "From: =?windows-1250?Q?Gr=FCn?= <" + from + ">\r\nTo: " + replyTo + "\r\nSubject: Accepted\r\n\r\nBEGIN:VCALENDAR\r\n"
	var out bytes.Buffer
	if err := dkim.Sign(&out, strings.NewReader(msg), &dkim.SignOptions{Domain: domain, Selector: "sel", Signer: priv}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// Every service that says it receives by webhook must hand over the recipient and the
// original message intact, which the DKIM signature proves.
func TestReceive_everyWebhookService(t *testing.T) {
	raw := signedReply(t, "guest@example.org", "example.org")
	obj := func(v any) []byte { b, _ := json.Marshal(v); return b }
	type m = map[string]any
	var sendgrid bytes.Buffer
	form := multipart.NewWriter(&sendgrid)
	_ = form.WriteField("envelope", `{"to":["`+replyTo+`"],"from":"guest@example.org"}`)
	_ = form.WriteField("email", string(raw))
	_ = form.Close()

	cases := map[string]struct {
		contentType string
		body        []byte
	}{
		"sendgrid": {form.FormDataContentType(), sendgrid.Bytes()},
		"ses": {"text/plain; charset=UTF-8", obj(m{"Type": "Notification", "Message": string(obj(m{
			"content": base64.StdEncoding.EncodeToString(raw), "receipt": m{"recipients": []string{replyTo}, "dmarcVerdict": m{"status": "GRAY"}}}))})},
	}
	for _, p := range APIProviders {
		if p.Receives != (p.receive != nil) {
			t.Errorf("%s: Receives and receive disagree", p.ID)
		}
		if p.receive == nil {
			continue
		}
		t.Run(p.ID, func(t *testing.T) {
			c, ok := cases[p.ID]
			if !ok {
				t.Fatal("service has no inbound test")
			}
			got, err := p.Receive(context.Background(), c.contentType, c.body)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Recipients) != 1 || got.Recipients[0] != replyTo {
				t.Errorf("recipients = %q", got.Recipients)
			}
			if err := got.VerifySender(context.Background()); err != nil || got.From != "guest@example.org" || !got.SenderAuthenticated() {
				t.Errorf("sender %q authenticated = %v, %v", got.From, got.SenderAuthenticated(), err)
			}
		})
	}
}

func TestGetURL_staysOutsideAndDoesNotFollow(t *testing.T) {
	if _, err := getURL(context.Background(), "https://127.0.0.1:1/x.eml"); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Errorf("private address: %v; want it blocked", err)
	}
	prev := inboundTransport
	t.Cleanup(func() { inboundTransport = prev })
	calls := 0
	inboundTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"http://files.example.com/x"}}, Body: http.NoBody, Request: r}, nil
	})
	if _, err := getURL(context.Background(), "https://files.example.com/x.eml"); err == nil || calls != 1 {
		t.Errorf("redirect: %v after %d requests; want an error after one", err, calls)
	}
}

func TestReceiveSES_subscription(t *testing.T) {
	visited := ""
	prev := inboundTransport
	inboundTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		visited = r.URL.Host
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	})
	t.Cleanup(func() { inboundTransport = prev })

	for link, ok := range map[string]bool{
		"https://sns.eu-west-1.amazonaws.com/?Action=ConfirmSubscription": true,
		"https://sns.eu-west-1.amazonaws.com.evil.example/":               false,
		"http://sns.eu-west-1.amazonaws.com/":                             false,
		"https://user@169.254.169.254/":                                   false,
	} {
		visited = ""
		_, err := receiveSES(context.Background(), "", []byte(`{"Type":"SubscriptionConfirmation","SubscribeURL":"`+link+`"}`))
		if (err == nil) != ok || (visited != "") != ok {
			t.Errorf("%s: err = %v, visited %q; want accepted %v", link, err, visited, ok)
		}
	}
}

func TestVerifySender(t *testing.T) {
	check := func(raw []byte) (ReceivedEmail, error) {
		e := ReceivedEmail{Raw: raw}
		err := e.VerifySender(context.Background())
		return e, err
	}

	if e, _ := check(signedReply(t, "guest@mail.example.org", "example.org")); !e.SenderAuthenticated() {
		t.Error("a subdomain of the signing domain must count as its own")
	}
	if e, _ := check(signedReply(t, "guest@example.org", "evil.example")); e.SenderAuthenticated() {
		t.Error("another domain's signature vouched for the sender")
	}
	if e, _ := check(signedReply(t, "guest@example.org", "le.org")); e.SenderAuthenticated() {
		t.Error("a domain that merely ends the same vouched for the sender")
	}

	raw := signedReply(t, "attacker@example.org", "example.org")
	if e, _ := check(append([]byte("From: guest@example.org\r\n"), raw...)); e.From != "" || e.SenderAuthenticated() {
		t.Errorf("a second, unsigned From was accepted as %q", e.From)
	}
	if e, _ := check(bytes.Replace(raw, []byte("VCALENDAR"), []byte("VCALENDER"), 1)); e.SenderAuthenticated() {
		t.Error("a changed message still counts as signed")
	}
	if e, _ := check([]byte("From: guest@example.org\r\nAuthentication-Results: mx; dkim=pass; dmarc=pass\r\n\r\nx")); e.SenderAuthenticated() {
		t.Error("results the sender wrote were believed")
	}

	lookupTXT = func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{IsTemporary: true, IsTimeout: true}
	}
	if e, err := check(raw); err == nil || e.SenderAuthenticated() {
		t.Errorf("DNS down: err = %v, authenticated = %v; want a temporary error", err, e.SenderAuthenticated())
	}
}
