package mailer

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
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
	a := NewAPI(APIConfig{Provider: provider, Key: testKey}, "bookings@example.com", "Praktijk, Zoë")
	a.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, apiCall{r.Method, r.URL.String(), r.Header.Clone(), b})
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	return a, &calls
}

// TestAPI_requests pins what each service receives, per its API reference: address,
// credentials and payload.
func TestAPI_requests(t *testing.T) {
	cases := map[string]struct {
		url, authHeader, auth string
		contains              []string // in the JSON body
	}{
		"brevo": {"https://api.brevo.com/v3/smtp/email", "api-key", testKey, []string{
			`"sender":{"email":"bookings@example.com","name":"Praktijk, Zoë"}`, `"to":[{"email":"guest@example.com"}]`,
			`"attachment":[{"content":"` + base64.StdEncoding.EncodeToString([]byte(testICS)) + `","name":"invite.ics"}]`}},
	}
	for _, p := range APIProviders {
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
