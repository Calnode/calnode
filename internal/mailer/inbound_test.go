package mailer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/backend/memory"
	"github.com/emersion/go-imap/server"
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
	prev := inboundTransport
	inboundTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})
	t.Cleanup(func() { inboundTransport = prev })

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
		"postmark":   {"application/json", obj(m{"OriginalRecipient": replyTo, "RawEmail": string(raw)})},
		"sendgrid":   {form.FormDataContentType(), sendgrid.Bytes()},
		"mailgun":    {"application/x-www-form-urlencoded", []byte(url.Values{"recipient": {replyTo}, "body-mime": {string(raw)}}.Encode())},
		"mailersend": {"application/json", obj(m{"type": "inbound.message", "data": m{"raw": string(raw), "recipients": m{"rcptTo": []m{{"email": replyTo}}}}})},
		"postal":     {"application/json", obj(m{"rcpt_to": replyTo, "message": base64.StdEncoding.EncodeToString(raw) + "\n", "base64": true})},
		"lettermint": {"application/json", obj(m{"event": "message.inbound", "data": m{"recipient": replyTo, "raw": m{"url": "https://files.example.com/x.eml"}}})},
		"ses": {"text/plain; charset=UTF-8", obj(m{"Type": "Notification", "Message": string(obj(m{
			"content": base64.StdEncoding.EncodeToString(raw), "receipt": m{"recipients": []string{replyTo}, "dmarcVerdict": m{"status": "GRAY"}}}))})},
	}
	for _, p := range APIProviders {
		if (p.Receives == ReceivesWebhook) != (p.receive != nil) {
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

func TestMailboxPoll(t *testing.T) {
	be := memory.New() // one user, one old message
	user, err := be.Login(nil, "username", "password")
	if err != nil {
		t.Fatal(err)
	}
	inbox, _ := user.GetMailbox("INBOX")
	received := time.Now()
	deliver := func(to, body string) {
		t.Helper()
		if err := inbox.CreateMessage(nil, received, strings.NewReader("From: a@example.org\r\nTo: Someone <"+to+">\r\n\r\n"+body)); err != nil {
			t.Fatal(err)
		}
	}
	web := httptest.NewTLSServer(nil) // for its certificate
	defer web.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: web.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(be)
	go srv.Serve(ln) //nolint:errcheck // ends with Close
	defer srv.Close()
	mailboxTLS = &tls.Config{RootCAs: web.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
	defer func() { mailboxTLS = nil }()

	box := Mailbox{Host: ln.Addr().String(), User: "username", Pass: "password"}
	var got []string
	var fail error
	cursor := ""
	poll := func() error {
		t.Helper()
		got = nil
		var err error
		cursor, err = box.Poll(context.Background(), cursor,
			func(to []string) bool { return len(to) == 1 && to[0] == replyTo },
			func(m ReceivedEmail) error {
				_, text, _ := strings.Cut(string(m.Raw), "\r\n\r\n")
				got = append(got, text)
				return fail
			})
		return err
	}

	if (Mailbox{Host: box.Host, User: "username", Pass: "wrong"}).Opened(cursor) {
		t.Error("a mailbox that was never read counts as opened")
	}
	bad := box
	bad.Pass = "wrong"
	if _, err := bad.Poll(context.Background(), "", nil, nil); err == nil {
		t.Error("a wrong password was accepted")
	}

	if err := poll(); err != nil || len(got) != 0 || !box.Opened(cursor) {
		t.Fatalf("first read: %q, %v, cursor %q; want nothing old, and opened", got, err, cursor)
	}
	deliver("someone@example.com", "private")
	deliver(replyTo, "one")
	deliver(replyTo, "two")
	fail = errors.New("not now")
	if err := poll(); err == nil || len(got) != 1 {
		t.Fatalf("failing handler: %q, %v; want to stop at the first", got, err)
	}
	fail = nil
	if err := poll(); err != nil || strings.Join(got, ",") != "one,two" {
		t.Fatalf("after the failure: %q, %v; want both, in order", got, err)
	}
	if err := poll(); err != nil || len(got) != 0 {
		t.Fatalf("nothing new: %q, %v", got, err)
	}
	// Too old to keep trying: skipped, but not without a trace.
	var log bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(prevLog)
	received = time.Now().Add(-2 * mailboxRetry)
	deliver(replyTo, "old")
	fail = errors.New("still not")
	if err := poll(); err != nil || len(got) != 1 || !strings.Contains(log.String(), "still not") {
		t.Fatalf("old message: %q, %v, log %q; want it skipped and logged", got, err, log.String())
	}
	if err := poll(); err != nil || len(got) != 0 {
		t.Fatalf("after skipping: %q, %v", got, err)
	}
	if other := (Mailbox{Host: box.Host, User: "else"}); other.Opened(cursor) {
		t.Error("another mailbox counts as opened")
	}
}
