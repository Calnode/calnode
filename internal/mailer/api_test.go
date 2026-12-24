package mailer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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
	method, path string
	header       http.Header
	body         []byte
}

// stubAPI returns a sender for provider that talks to a server answering with status and
// body, and the calls that server received.
func stubAPI(t *testing.T, provider string, status int, body string) (*API, *[]apiCall) {
	t.Helper()
	var calls []apiCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, apiCall{r.Method, r.URL.Path, r.Header.Clone(), b})
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return NewAPI(APIConfig{Provider: provider, Key: testKey, Secret: "test-secret-456", Account: "acct", URL: srv.URL + "/"},
		"bookings@example.com", "Praktijk, Zoë"), &calls
}

// TestAPI_requests pins what each service receives, per its API reference: path,
// credentials, and where the payload carries the calendar attachment's type.
func TestAPI_requests(t *testing.T) {
	const full = "text/calendar; charset=utf-8; method=REQUEST"
	cases := map[string]struct {
		path, authHeader, auth string
		ok                     string   // success response
		contains               []string // in the JSON body
		icsType                string   // attachment type sent; "" when the API has no field for it
		rawKey                 string   // JSON path of the base64 MIME message, for MIME APIs
	}{
		"ses":          {path: "/v2/email/outbound-emails", authHeader: "Authorization", auth: "AWS4-HMAC-SHA256 Credential=" + testKey + "/", rawKey: "Content.Raw.Data"},
		"smtp2go":      {path: "/v3/email/mime", authHeader: "X-Smtp2go-Api-Key", auth: testKey, ok: `{"data":{"succeeded":1,"failed":0}}`, rawKey: "mime_email"},
		"postal":       {path: "/api/v1/send/raw", authHeader: "X-Server-API-Key", auth: testKey, ok: `{"status":"success"}`, contains: []string{`"rcpt_to":["guest@example.com"]`, `"mail_from":"bookings@example.com"`}, rawKey: "data"},
		"brevo":        {path: "/v3/smtp/email", authHeader: "api-key", auth: testKey, contains: []string{`"sender":{"email":"bookings@example.com","name":"Praktijk, Zoë"}`, `"to":[{"email":"guest@example.com"}]`}},
		"mailersend":   {path: "/v1/email", authHeader: "Authorization", auth: "Bearer " + testKey, contains: []string{`"to":[{"email":"guest@example.com"}]`}},
		"usesend":      {path: "/api/v1/emails", authHeader: "Authorization", auth: "Bearer " + testKey, contains: []string{`"from":"\"Praktijk, Zoë\" \u003cbookings@example.com\u003e"`}},
		"elasticemail": {path: "/v4/emails/transactional", authHeader: "X-ElasticEmail-ApiKey", auth: testKey, contains: []string{`"Recipients":{"To":["guest@example.com"]}`}, icsType: full},
		"hyvor":        {path: "/api/console/sends", authHeader: "Authorization", auth: "Bearer " + testKey, contains: []string{`"body_text":`, `"body_html":`}, icsType: full},
		"lettermint":   {path: "/v1/send", authHeader: "x-lettermint-token", auth: testKey, icsType: full},
		"mailjet":      {path: "/v3.1/send", authHeader: "Authorization", auth: "Basic " + base64.StdEncoding.EncodeToString([]byte(testKey+":test-secret-456")), ok: `{"Messages":[{"Status":"success"}]}`, contains: []string{`"HTMLPart":`, `"Name":"Praktijk, Zoë"`}, icsType: full},
		"mailtrap":     {path: "/api/send", authHeader: "Authorization", auth: "Bearer " + testKey, icsType: full},
		"plunk":        {path: "/v1/send", authHeader: "Authorization", auth: "Bearer " + testKey, contains: []string{`"body":`}, icsType: full},
		"postmark":     {path: "/email", authHeader: "X-Postmark-Server-Token", auth: testKey, ok: `{"ErrorCode":0,"Message":"OK"}`, contains: []string{`"To":"guest@example.com"`}, icsType: full},
		"scaleway":     {path: "/transactional-email/v1alpha1/regions/fr-par/emails", authHeader: "X-Auth-Token", auth: testKey, contains: []string{`"project_id":"acct"`}, icsType: "text/calendar"},
		"sendgrid":     {path: "/v3/mail/send", authHeader: "Authorization", auth: "Bearer " + testKey, contains: []string{`"personalizations":[{"to":[{"email":"guest@example.com"}]}]`}, icsType: "text/calendar; method=REQUEST"},
		"zeptomail":    {path: "/v1.1/email", authHeader: "Authorization", auth: "Zoho-enczapikey " + testKey, contains: []string{`"to":[{"email_address":{"address":"guest@example.com"}}]`}, icsType: full},
	}
	for _, p := range APIProviders {
		if p.ID == "mailgun" || p.ID == "stalwart" {
			continue // not a single JSON request; tested below
		}
		t.Run(p.ID, func(t *testing.T) {
			c, ok := cases[p.ID]
			if !ok {
				t.Fatal("provider has no request test")
			}
			if c.ok == "" {
				c.ok = `{}`
			}
			a, calls := stubAPI(t, p.ID, http.StatusOK, c.ok)
			if err := a.Send(context.Background(), inviteMessage); err != nil {
				t.Fatalf("Send: %v", err)
			}
			got := (*calls)[0]
			if got.method != http.MethodPost || got.path != c.path {
				t.Errorf("request = %s %s, want POST %s", got.method, got.path, c.path)
			}
			if h := got.header.Get(c.authHeader); !strings.HasPrefix(h, c.auth) {
				t.Errorf("%s = %q, want %q", c.authHeader, h, c.auth)
			}
			var payload map[string]any
			if err := json.Unmarshal(got.body, &payload); err != nil {
				t.Fatalf("body is not JSON: %v", err)
			}
			for _, want := range c.contains {
				if !bytes.Contains(got.body, []byte(want)) {
					t.Errorf("body lacks %s\n%s", want, got.body)
				}
			}

			if c.rawKey != "" {
				var v any = payload
				for _, k := range strings.Split(c.rawKey, ".") {
					v = v.(map[string]any)[k]
				}
				raw, err := base64.StdEncoding.DecodeString(v.(string))
				if err != nil {
					t.Fatalf("message is not base64: %v", err)
				}
				assertInviteMIME(t, raw)
				return
			}
			if !bytes.Contains(got.body, []byte(base64.StdEncoding.EncodeToString([]byte(testICS)))) {
				t.Error("body lacks the attachment content")
			}
			if c.icsType != "" && !bytes.Contains(got.body, []byte(`"`+c.icsType+`"`)) {
				t.Errorf("attachment type is not %q\n%s", c.icsType, got.body)
			}
			if c.icsType != full && c.icsType != "text/calendar; method=REQUEST" && !p.PlainInvites {
				t.Error("the invite's method parameter is lost, but PlainInvites does not say so")
			}
		})
	}
}

// assertInviteMIME checks that raw is 7-bit, as SES requires, and still carries the method.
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

func TestAPI_mailgun(t *testing.T) {
	a, calls := stubAPI(t, "mailgun", http.StatusOK, `{}`)
	if err := a.Send(context.Background(), inviteMessage); err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := (*calls)[0]
	if got.path != "/v3/acct/messages.mime" {
		t.Errorf("path = %s", got.path)
	}
	_, params, err := mime.ParseMediaType(got.header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(bytes.NewReader(got.body), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	if to := form.Value["to"]; len(to) != 1 || to[0] != "guest@example.com" {
		t.Errorf("to = %v", to)
	}
	f, err := form.File["message"][0].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	raw, _ := io.ReadAll(f)
	assertInviteMIME(t, raw)
}

// stubJMAP is a Stalwart that offers one identity and answers submissions with submission.
func stubJMAP(t *testing.T, submission string) (*API, *[]string) {
	t.Helper()
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/jmap/session":
			_, _ = io.WriteString(w, `{"primaryAccounts":{"urn:ietf:params:jmap:submission":"c"}}`)
		case "/jmap/upload/c/":
			raw, _ := io.ReadAll(r.Body)
			assertInviteMIME(t, raw)
			_, _ = io.WriteString(w, `{"blobId":"b1"}`)
		case "/jmap/":
			var req struct{ MethodCalls [][]json.RawMessage }
			_ = json.NewDecoder(r.Body).Decode(&req)
			method := strings.Trim(string(req.MethodCalls[0][0]), `"`)
			methods = append(methods, method+" "+string(req.MethodCalls[0][1]))
			_, _ = io.WriteString(w, `{"methodResponses":[["`+method+`",`+map[string]string{
				"Mailbox/get":         `{"list":[{"id":"inbox","role":"inbox"},{"id":"d","role":"drafts"}]}`,
				"Identity/get":        `{"list":[{"id":"i0","email":"other@example.com"},{"id":"i1","email":"Bookings@example.com"}]}`,
				"Email/import":        `{"created":{"m":{"id":"e1"}}}`,
				"EmailSubmission/set": submission,
				"Email/set":           `{"destroyed":["e1"]}`,
			}[method]+`,"0"]]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return NewAPI(APIConfig{Provider: "stalwart", Key: testKey, URL: srv.URL}, "bookings@example.com", "Calnode"), &methods
}

func TestAPI_stalwart(t *testing.T) {
	a, methods := stubJMAP(t, `{"created":{"s":{"id":"s1"}}}`)
	if err := a.Send(context.Background(), inviteMessage); err != nil {
		t.Fatalf("Send: %v", err)
	}
	log := strings.Join(*methods, "\n")
	for _, want := range []string{`"mailboxIds":{"d":true}`, `"identityId":"i1"`, `"emailId":"e1"`, `"destroy":["e1"]`} {
		if !strings.Contains(log, want) {
			t.Errorf("calls lack %s\n%s", want, log)
		}
	}
}

func TestAPI_stalwartRefusals(t *testing.T) {
	a, methods := stubJMAP(t, `{"notCreated":{"s":{"type":"forbiddenToSend","description":"over quota"}}}`)
	err := a.Send(context.Background(), inviteMessage)
	if !errors.Is(err, ErrEmailRejected) || !strings.Contains(err.Error(), "over quota") {
		t.Errorf("refused submission: err = %v", err)
	}
	if last := (*methods)[len(*methods)-1]; !strings.HasPrefix(last, "Email/set") {
		t.Errorf("the stored message must be removed after a refusal too; last call was %s", last)
	}

	a.from = "stranger@example.com"
	if err := a.Send(context.Background(), inviteMessage); !errors.Is(err, ErrEmailRejected) {
		t.Errorf("unknown sender: err = %v, want ErrEmailRejected", err)
	}
}

// TestAPI_refusalInsideSuccess covers the services that answer 2xx and put the failure in
// the body: reading only the status would report undelivered mail as sent.
func TestAPI_refusalInsideSuccess(t *testing.T) {
	for provider, body := range map[string]string{
		"postal":     `{"status":"error","data":{"code":"InvalidServerAPIKey","token":"` + testKey + `"}}`,
		"smtp2go":    `{"data":{"succeeded":0,"failed":1,"failures":["bad sender"]}}`,
		"mailjet":    `{"Messages":[{"Status":"error","Errors":[{"ErrorMessage":"bad"}]}]}`,
		"postmark":   `{"ErrorCode":406,"Message":"inactive recipient"}`,
		"mailersend": `{"message":"x","warnings":[{"type":"ALL_SUPPRESSED"}]}`,
	} {
		t.Run(provider, func(t *testing.T) {
			a, _ := stubAPI(t, provider, http.StatusOK, body)
			err := a.Send(context.Background(), inviteMessage)
			if !errors.Is(err, ErrEmailRejected) {
				t.Fatalf("err = %v, want ErrEmailRejected", err)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("the API key leaked into the error: %v", err)
			}
		})
	}
}

func TestAPI_classifiesFailures(t *testing.T) {
	for status, rejected := range map[int]bool{400: true, 401: true, 422: true, 302: true, 429: false, 503: false} {
		a, _ := stubAPI(t, "brevo", status, `{"message":"sender not valid"}`)
		err := a.Send(context.Background(), inviteMessage)
		if err == nil || errors.Is(err, ErrEmailRejected) != rejected || !strings.Contains(err.Error(), "sender not valid") {
			t.Errorf("%d: err = %v, want rejected=%v with the provider's explanation", status, err, rejected)
		}
	}

	dead := NewAPI(APIConfig{Provider: "brevo", Key: testKey, URL: "http://127.0.0.1:1"}, "a@example.com", "")
	if err := dead.Send(context.Background(), inviteMessage); !errors.Is(err, ErrUnreachable) {
		t.Errorf("dead endpoint: err = %v, want ErrUnreachable", err)
	}
	if err := NewAPI(APIConfig{Provider: "nope", Key: testKey}, "a@example.com", "").Send(context.Background(), inviteMessage); err == nil {
		t.Error("an unknown provider must be an error, not a silent discard")
	}
}

// Text-only mail (sign-in links, the settings test) must work with the APIs that insist on
// HTML, and must not send an empty HTML part to the ones that would reject it.
func TestAPI_textOnly(t *testing.T) {
	msg := Message{To: []string{"guest@example.com"}, Subject: "s", Text: "1 < 2\nbye"}
	for provider, want := range map[string]string{
		"brevo": `"htmlContent":"1 \u0026lt; 2\u003cbr\u003e\nbye"`, "plunk": `"body":"1 \u0026lt; 2\u003cbr\u003e\nbye"`,
	} {
		a, calls := stubAPI(t, provider, http.StatusOK, `{}`)
		if err := a.Send(context.Background(), msg); err != nil {
			t.Fatal(err)
		}
		if body := (*calls)[0].body; !bytes.Contains(body, []byte(want)) {
			t.Errorf("%s: body lacks %s\n%s", provider, want, body)
		}
	}
	a, calls := stubAPI(t, "lettermint", http.StatusOK, `{}`)
	if err := a.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if body := string((*calls)[0].body); strings.Contains(body, `"html"`) || strings.Contains(body, `"attachments"`) {
		t.Errorf("empty fields must be left out: %s", body)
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
