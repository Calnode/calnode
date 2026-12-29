package handler_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/handler"
)

// refuseEmailPatch PATCHes settings that must be refused and returns the explanation.
func refuseEmailPatch(t *testing.T, h *handler.Handler, key, body string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.RequireAuth(h.PatchEmailSettings)(rec, authReq(http.MethodPatch, "/v1/settings/email", body, key))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 - %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestPatchEmailSettings_apiProvider(t *testing.T) {
	h, key := setupEmailHandler(t)

	resp := patchEmail(t, h, key, `{"smtp_host":"smtp.example.com","resend_api_key":"re_x",
		"email_provider":"brevo","email_api_key":" xkeysib-1 ","email_from":"a@example.com"}`)
	if resp["transport"] != "brevo" || resp["enabled"] != true {
		t.Errorf("transport = %v, enabled = %v; a chosen provider goes before Resend and SMTP", resp["transport"], resp["enabled"])
	}
	if resp["email_api_key_set"] != true {
		t.Error("the key should be reported as stored")
	}
	if raw, _ := json.Marshal(resp); strings.Contains(string(raw), "xkeysib-1") {
		t.Error("the key came back out")
	}

	// A save that does not mention the provider, or repeats it without a key, keeps both.
	for _, body := range []string{`{"email_from":"b@example.com"}`, `{"email_provider":"brevo"}`} {
		if resp = patchEmail(t, h, key, body); resp["transport"] != "brevo" || resp["email_api_key_set"] != true {
			t.Errorf("%s changed the provider or its key: %v", body, resp)
		}
	}
	if msg := refuseEmailPatch(t, h, key, `{"email_api_key":""}`); !strings.Contains(msg, "Brevo needs an API key") {
		t.Errorf("message = %s", msg)
	}

	// Leaving a service drops its key, so nothing is left to hand to the next one.
	if resp = patchEmail(t, h, key, `{"email_provider":"resend"}`); resp["transport"] != "resend_api" || resp["email_api_key_set"] != false {
		t.Errorf("the previous provider's key survived: %v", resp)
	}
	if msg := refuseEmailPatch(t, h, key, `{"email_provider":"brevo"}`); !strings.Contains(msg, "Brevo needs an API key") {
		t.Errorf("message = %s", msg)
	}
	if msg := refuseEmailPatch(t, h, key, `{"email_provider":"nope","email_api_key":"k"}`); !strings.Contains(msg, "not a supported") {
		t.Errorf("message = %s", msg)
	}
}

// The secret and the region are kept and dropped like the key.
func TestPatchEmailSettings_secretAndRegion(t *testing.T) {
	h, key := setupEmailHandler(t)
	resp := patchEmail(t, h, key, `{"email_provider":"ses","email_api_key":"AKIA1","email_api_secret":" s3cr3t ",
		"email_api_region":"eu-west-1","email_from":"a@example.com"}`)
	if resp["transport"] != "ses" || resp["email_api_secret_set"] != true {
		t.Errorf("not stored: %v", resp)
	}
	if raw, _ := json.Marshal(resp); strings.Contains(string(raw), "s3cr3t") {
		t.Error("the secret came back out")
	}
	resp = patchEmail(t, h, key, `{"email_provider":"ses","email_api_region":"us-east-1","email_api_url":""}`)
	if resp["email_api_key_set"] != true || resp["email_api_secret_set"] != true || resp["email_api_region"] != "us-east-1" {
		t.Errorf("changing the region must keep the stored credentials: %v", resp)
	}
	if msg := refuseEmailPatch(t, h, key, `{"email_provider":"brevo"}`); !strings.Contains(msg, "Brevo needs an API key") {
		t.Errorf("message = %s", msg)
	}
	resp = patchEmail(t, h, key, `{"email_provider":"brevo","email_api_key":"xkeysib"}`)
	if resp["transport"] != "brevo" || resp["email_api_secret_set"] != false || resp["email_api_region"] != "" {
		t.Errorf("settings of the previous provider survived: %v", resp)
	}
}

func TestPatchEmailSettings_apiProviderValidation(t *testing.T) {
	h, key := setupEmailHandler(t)
	const ses = `"email_provider":"ses","email_api_key":"k"`
	for body, want := range map[string]string{
		`{` + ses + `}`:                        "secret key",
		`{` + ses + `,"email_api_secret":"s"}`: "needs a region",
		`{` + ses + `,"email_api_secret":"s","email_api_region":"r","email_api_url":"ftp://x"}`:                       "email_api_url",
		`{` + ses + `,"email_api_secret":"s","email_api_region":"r","email_api_url":"http://169.254.169.254/latest"}`: "metadata",
	} {
		if msg := refuseEmailPatch(t, h, key, body); !strings.Contains(msg, want) {
			t.Errorf("%s\n  message = %s, want it to mention %q", body, msg, want)
		}
	}
}

// Resend and SMTP are explicit choices too: with SMTP chosen, a Resend key that is only
// there for RSVP tracking must not take over the sending.
func TestPatchEmailSettings_explicitChoice(t *testing.T) {
	h, key := setupEmailHandler(t)
	if msg := refuseEmailPatch(t, h, key, `{"email_provider":"resend"}`); !strings.Contains(msg, "Resend needs an API key") {
		t.Errorf("message = %s", msg)
	}
	const smtp = `"smtp_host":"smtp.example.com"`
	for _, step := range []struct{ body, transport string }{
		{`{` + smtp + `,"resend_api_key":"re_x"}`, "resend_api"}, // no choice made: as before
		{`{` + smtp + `,"email_provider":"smtp"}`, "smtp"},
		{`{"email_provider":"smtp"}`, "none"},
		{`{"email_provider":"resend"}`, "resend_api"},
		{`{` + smtp + `,"email_provider":""}`, "resend_api"},
	} {
		if resp := patchEmail(t, h, key, step.body); resp["transport"] != step.transport || resp["resend_api_key_set"] != true ||
			resp["enabled"] != (step.transport != "none") {
			t.Errorf("%s: transport = %v, enabled = %v; want %s with the Resend key kept", step.body, resp["transport"], resp["enabled"], step.transport)
		}
	}
	if msg := refuseEmailPatch(t, h, key, `{"email_provider":"resend","resend_api_key":""}`); !strings.Contains(msg, "Resend needs an API key") {
		t.Errorf("message = %s", msg)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The test button sends through the chosen service, and names the one that refused with its
// own explanation.
func TestTestEmail_throughService(t *testing.T) {
	h, key := setupEmailHandler(t)
	status, host := http.StatusCreated, ""
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = roundTripper(func(r *http.Request) (*http.Response, error) {
		host = r.URL.Host
		return &http.Response{StatusCode: status, Header: http.Header{}, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"message":"Sender is not valid."}`))}, nil
	})
	patchEmail(t, h, key, `{"email_provider":"brevo","email_api_key":"k","email_from":"a@example.com"}`)
	test := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.RequireAuth(h.TestEmailConnection)(rec, authReq(http.MethodPost, "/v1/settings/email/test", "", key))
		return rec
	}
	if rec := test(); rec.Code != http.StatusOK || host != "api.brevo.com" {
		t.Errorf("status = %d, sent to %q - %s", rec.Code, host, rec.Body.String())
	}
	status = http.StatusBadRequest
	if msg := test().Body.String(); !strings.Contains(msg, "Brevo rejected") || !strings.Contains(msg, "not valid") {
		t.Errorf("message = %s", msg)
	}
}

func TestPatchEmailSettings_rsvpMailbox(t *testing.T) {
	h, key := setupEmailHandler(t)
	resp := patchEmail(t, h, key, `{"smtp_host":"smtp.example.com","email_provider":"smtp",
		"rsvp_imap_host":" mail.example.com ","rsvp_imap_user":"rsvp","rsvp_imap_pass":"s3cr3t"}`)
	if resp["rsvp_imap_host"] != "mail.example.com" || resp["rsvp_imap_user"] != "rsvp" || resp["rsvp_imap_pass_set"] != true {
		t.Errorf("mailbox not stored: %v", resp)
	}
	resp = patchEmail(t, h, key, `{"smtp_host":"smtp.example.com"}`)
	if resp["rsvp_imap_user"] != "rsvp" || resp["rsvp_imap_pass_set"] != true {
		t.Errorf("a save without the mailbox fields changed them: %v", resp)
	}
	resp = patchEmail(t, h, key, `{"smtp_host":"smtp.example.com","rsvp_imap_user":"rsvp"}`)
	if resp["rsvp_imap_pass_set"] != true {
		t.Error("the same username dropped its password")
	}
	resp = patchEmail(t, h, key, `{"smtp_host":"smtp.example.com","rsvp_imap_user":"other"}`)
	if resp["rsvp_imap_user"] != "other" || resp["rsvp_imap_pass_set"] != false {
		t.Errorf("another username kept the password of the first: %v", resp)
	}
	patchEmail(t, h, key, `{"smtp_host":"smtp.example.com","rsvp_imap_user":"rsvp","rsvp_imap_pass":"s3cr3t"}`)
	resp = patchEmail(t, h, key, `{"smtp_host":"smtp.example.com","rsvp_imap_user":""}`)
	if resp["rsvp_imap_pass_set"] != false {
		t.Error("the password outlived its username")
	}
}
