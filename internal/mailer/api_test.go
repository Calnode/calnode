package mailer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	testKey = "test-key-123"
	testICS = "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nEND:VCALENDAR\r\n"
)

var inviteMessage = Message{
	To:      []string{"guest@example.com"},
	Subject: "Afspraak bevestigd",
	Text:    "Tot dan, José",
	HTML:    "<p>Tot dan, José</p>",
	Attachments: []Attachment{{
		Filename:    "invite.ics",
		ContentType: "text/calendar; charset=utf-8; method=REQUEST",
		Content:     []byte(testICS),
	}},
}

type apiCall struct {
	method, url string
	header      http.Header
	body        []byte
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stubAPI returns a sender for provider whose requests are answered with status and body, and
// the requests it made.
func stubAPI(t *testing.T, provider string, status int, body string) (*API, *[]apiCall) {
	t.Helper()
	var calls []apiCall
	a := NewAPI(APIConfig{Provider: provider, Key: testKey, Secret: "test-secret-456", Region: "eu-west-1"},
		"bookings@example.com", "Praktijk, Zoë")
	a.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, apiCall{r.Method, r.URL.String(), r.Header.Clone(), b})
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	return a, &calls
}

// TestAPI_jsonRequests pins what the JSON services receive, per their API reference: address,
// credentials and payload, including the calendar attachment's type if there is a field for it.
func TestAPI_jsonRequests(t *testing.T) {
	cases := map[string]struct {
		url, authHeader, auth string
		contains              []string // in the JSON body
	}{
		"brevo": {"https://api.brevo.com/v3/smtp/email", "api-key", testKey, []string{
			`"sender":{"email":"bookings@example.com","name":"Praktijk, Zoë"}`, `"to":[{"email":"guest@example.com"}]`,
			`"attachment":[{"content":"` + base64.StdEncoding.EncodeToString([]byte(testICS)) + `","name":"invite.ics"}]`}},
		"hyvor": {"https://relay.hyvor.com/api/console/sends", "Authorization", "Bearer " + testKey, []string{
			`"to":["guest@example.com"]`, `"body_text":`, `"body_html":`,
			`"content":"` + base64.StdEncoding.EncodeToString([]byte(testICS)) + `","content_type":"text/calendar; charset=utf-8; method=REQUEST"`}},
		"sendgrid": {"https://api.sendgrid.com/v3/mail/send", "Authorization", "Bearer " + testKey, []string{
			`"personalizations":[{"to":[{"email":"guest@example.com"}]}]`,
			`"filename":"invite.ics","type":"text/calendar; method=REQUEST"`}},
	}
	for _, p := range APIProviders {
		if p.ID == "ses" {
			continue // sends raw MIME; tested below
		}
		t.Run(p.ID, func(t *testing.T) {
			c, ok := cases[p.ID]
			if !ok {
				t.Fatal("provider has no request test")
			}
			a, calls := stubAPI(t, p.ID, http.StatusCreated, `{}`)
			if err := a.Send(context.Background(), inviteMessage); err != nil {
				t.Fatalf("Send: %v", err)
			}
			got := (*calls)[0]
			if got.method != http.MethodPost || got.url != c.url {
				t.Errorf("request = %s %s, want POST %s", got.method, got.url, c.url)
			}
			if h := got.header.Get(c.authHeader); h != c.auth {
				t.Errorf("%s = %q, want %q", c.authHeader, h, c.auth)
			}
			if bytes.Contains(got.body, []byte("method=REQUEST")) == p.PlainInvites {
				t.Error("PlainInvites must say whether the invite's method parameter is lost")
			}
			for _, want := range c.contains {
				if !bytes.Contains(got.body, []byte(want)) {
					t.Errorf("body lacks %s\n%s", want, got.body)
				}
			}

			// Text-only mail (sign-in links, the settings test) must not carry empty fields.
			if err := a.Send(context.Background(), Message{To: inviteMessage.To, Subject: "s", Text: "1 < 2\nbye"}); err != nil {
				t.Fatal(err)
			}
			if body := (*calls)[1].body; bytes.Contains(body, []byte(`:""`)) || bytes.Contains(body, []byte("null")) || bytes.Contains(body, []byte("ttachment")) {
				t.Errorf("empty fields must be left out: %s", body)
			}
		})
	}
}

// Brevo insists on an HTML body, so text-only mail is sent as HTML too.
func TestHTMLOrText(t *testing.T) {
	if got := htmlOrText(Message{Text: "1 < 2\nbye"}); got != "1 &lt; 2<br>\nbye" {
		t.Errorf("got %q", got)
	}
}

func TestAPI_ses(t *testing.T) {
	a, calls := stubAPI(t, "ses", http.StatusOK, `{"MessageId":"1"}`)
	if err := a.Send(context.Background(), inviteMessage); err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := (*calls)[0]
	if got.method != http.MethodPost || got.url != "https://email.eu-west-1.amazonaws.com/v2/email/outbound-emails" {
		t.Errorf("request = %s %s", got.method, got.url)
	}
	auth := got.header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+testKey+"/") || !strings.Contains(auth, "/eu-west-1/ses/aws4_request") {
		t.Errorf("Authorization = %q", auth)
	}
	var payload struct {
		Destination struct{ ToAddresses []string }
		Content     struct{ Raw struct{ Data []byte } }
	}
	if err := json.Unmarshal(got.body, &payload); err != nil {
		t.Fatalf("body: %v", err)
	}
	if to := payload.Destination.ToAddresses; len(to) != 1 || to[0] != "guest@example.com" {
		t.Errorf("ToAddresses = %v", to)
	}
	assertInviteMIME(t, payload.Content.Raw.Data)
}

// assertInviteMIME checks that raw is 7-bit, as SES requires, and still carries the method
// parameter that makes a mail client show RSVP buttons.
func assertInviteMIME(t *testing.T, raw []byte) {
	t.Helper()
	for _, b := range raw {
		if b > 126 {
			t.Fatal("message is not 7-bit")
		}
	}
	for _, want := range []string{
		"To: <guest@example.com>\r\n",
		"Content-Type: text/calendar; charset=utf-8; method=REQUEST\r\n",
		base64.StdEncoding.EncodeToString([]byte(inviteMessage.HTML)),
		base64.StdEncoding.EncodeToString([]byte(testICS)),
	} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Errorf("message lacks %q\n%s", want, raw)
		}
	}
}

// Text-only mail (sign-in links, the settings test) must be 7-bit too.
func TestAPI_textOnlyMIME(t *testing.T) {
	a := NewAPI(APIConfig{Provider: "ses"}, "a@example.com", "")
	raw, err := a.mime(Message{To: []string{"guest@example.com"}, Subject: "s", Text: "Zoë"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString([]byte("Zoë")))) {
		t.Errorf("text is not base64:\n%s", raw)
	}
}

// A custom address replaces the default one and keeps the service's path.
func TestAPI_customURL(t *testing.T) {
	a, calls := stubAPI(t, "sendgrid", http.StatusAccepted, "")
	a.cfg.URL = "https://api.eu.sendgrid.com/"
	if err := a.Send(context.Background(), inviteMessage); err != nil {
		t.Fatal(err)
	}
	if got := (*calls)[0].url; got != "https://api.eu.sendgrid.com/v3/mail/send" {
		t.Errorf("url = %s", got)
	}
}

func TestAPI_classifiesFailures(t *testing.T) {
	for status, rejected := range map[int]bool{400: true, 401: true, 302: true, 429: false, 503: false} {
		a, _ := stubAPI(t, "brevo", status, `{"message":"sender not verified for `+testKey+`"}`)
		err := a.Send(context.Background(), inviteMessage)
		if err == nil || errors.Is(err, ErrEmailRejected) != rejected || !strings.Contains(err.Error(), "sender not verified") {
			t.Errorf("%d: err = %v, want rejected=%v with the provider's explanation", status, err, rejected)
		}
		if err != nil && strings.Contains(err.Error(), testKey) {
			t.Errorf("%d: the API key leaked into the error: %v", status, err)
		}
	}

	dead, _ := stubAPI(t, "brevo", 0, "")
	dead.client.Transport = roundTripper(func(*http.Request) (*http.Response, error) { return nil, errors.New("refused") })
	if err := dead.Send(context.Background(), inviteMessage); !errors.Is(err, ErrUnreachable) {
		t.Errorf("dead endpoint: err = %v, want ErrUnreachable", err)
	}
	if err := NewAPI(APIConfig{Provider: "nope", Key: testKey}, "a@example.com", "").Send(context.Background(), inviteMessage); err == nil {
		t.Error("an unknown provider must be an error, not a silent discard")
	}
}

// TestSignV4 checks the signer against the worked example in AWS's own documentation.
func TestSignV4(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08", nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	signV4(r, nil, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "iam",
		time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	const want = "Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"
	if got := r.Header.Get("Authorization"); !strings.HasSuffix(got, want) {
		t.Errorf("Authorization = %s, want %s", got, want)
	}
}
