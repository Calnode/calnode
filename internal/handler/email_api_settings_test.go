package handler_test

import (
	"encoding/json"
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
	const smtpAndResend = `"smtp_host":"smtp.example.com","resend_api_key":"re_x",`

	resp := patchEmail(t, h, key, `{`+smtpAndResend+`"email_provider":"ses","email_api_key":" AKIA1 ",
		"email_api_secret":"s3cr3t","email_api_account":"eu-west-1","email_from":"a@example.com"}`)
	if resp["transport"] != "ses" || resp["enabled"] != true {
		t.Errorf("transport = %v, enabled = %v; a chosen provider goes before Resend and SMTP", resp["transport"], resp["enabled"])
	}
	if resp["email_api_key_set"] != true || resp["email_api_secret_set"] != true {
		t.Error("the credentials should be reported as stored")
	}
	if raw, _ := json.Marshal(resp); strings.Contains(string(raw), "AKIA1") || strings.Contains(string(raw), "s3cr3t") {
		t.Error("a credential came back out")
	}

	// A save that does not mention the provider, or repeats it without a key, keeps it.
	resp = patchEmail(t, h, key, `{"email_from":"b@example.com"}`)
	if resp["transport"] != "ses" || resp["email_api_account"] != "eu-west-1" {
		t.Errorf("unrelated save changed the provider: %v / %v", resp["transport"], resp["email_api_account"])
	}
	resp = patchEmail(t, h, key, `{"email_provider":"ses","email_api_account":"us-east-1","email_api_url":""}`)
	if resp["email_api_key_set"] != true || resp["email_api_account"] != "us-east-1" {
		t.Error("changing the region must keep the stored key")
	}

	// Moving to another service must not hand it the previous one's key.
	if msg := refuseEmailPatch(t, h, key, `{"email_provider":"brevo"}`); !strings.Contains(msg, "Brevo needs an API key") {
		t.Errorf("message = %s", msg)
	}
	resp = patchEmail(t, h, key, `{"email_provider":"brevo","email_api_key":"xkeysib"}`)
	if resp["transport"] != "brevo" || resp["email_api_secret_set"] != false || resp["email_api_account"] != "" {
		t.Errorf("settings of the previous provider survived: %v", resp)
	}

	// Turning it off goes back to what was there before, and forgets the key.
	resp = patchEmail(t, h, key, `{"email_provider":""}`)
	if resp["transport"] != "resend_api" || resp["email_api_key_set"] != false {
		t.Errorf("transport = %v, key set = %v", resp["transport"], resp["email_api_key_set"])
	}
}

func TestPatchEmailSettings_apiProviderValidation(t *testing.T) {
	h, key := setupEmailHandler(t)
	for body, want := range map[string]string{
		`{"email_provider":"nope","email_api_key":"k"}`:                                              "not a supported",
		`{"email_provider":"mailjet","email_api_key":"k"}`:                                           "secret key",
		`{"email_provider":"mailgun","email_api_key":"k"}`:                                           "needs a domain",
		`{"email_provider":"scaleway","email_api_key":"k"}`:                                          "needs a project ID",
		`{"email_provider":"postal","email_api_key":"k"}`:                                            "address of your server",
		`{"email_provider":"postal","email_api_key":"k","email_api_url":"ftp://x"}`:                  "email_api_url",
		`{"email_provider":"postal","email_api_key":"k","email_api_url":"http://169.254.169.254"}`:   "metadata",
		`{"email_provider":"ses","email_api_key":"k","email_api_secret":"s","email_api_account":""}`: "needs a region",
	} {
		if msg := refuseEmailPatch(t, h, key, body); !strings.Contains(msg, want) {
			t.Errorf("%s\n  message = %s, want it to mention %q", body, msg, want)
		}
	}
}

// Resend and SMTP are explicit choices too: with SMTP chosen, a Resend key that is only
// there for RSVP tracking must not take over the sending.
func TestPatchEmailSettings_explicitChoiceAndFallback(t *testing.T) {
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
	} {
		if resp := patchEmail(t, h, key, step.body); resp["transport"] != step.transport || resp["resend_api_key_set"] != true ||
			resp["enabled"] != (step.transport != "none") {
			t.Errorf("%s: transport = %v, enabled = %v; want %s with the Resend key kept", step.body, resp["transport"], resp["enabled"], step.transport)
		}
	}
	if msg := refuseEmailPatch(t, h, key, `{"email_provider":"resend","resend_api_key":""}`); !strings.Contains(msg, "Resend needs an API key") {
		t.Errorf("message = %s", msg)
	}
	if msg := refuseEmailPatch(t, h, key, `{"email_smtp_fallback":true}`); !strings.Contains(msg, "needs an SMTP host") {
		t.Errorf("message = %s", msg)
	}
	resp := patchEmail(t, h, key, `{`+smtp+`,"email_smtp_fallback":true}`)
	if resp["transport"] != "resend_api" || resp["email_smtp_fallback"] != true {
		t.Errorf("transport = %v, fallback = %v", resp["transport"], resp["email_smtp_fallback"])
	}
}

// The test button must not let a working fallback hide a broken service, or the reverse.
func TestTestEmail_reportsServiceAndFallbackSeparately(t *testing.T) {
	h, key := setupEmailHandler(t)
	serviceStatus := http.StatusOK
	postal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(serviceStatus)
		w.Write([]byte(`{"status":"success","data":{}}`)) //nolint:errcheck
	}))
	defer postal.Close()
	// Port 1 on loopback refuses at once, so the SMTP fallback is broken throughout.
	patchEmail(t, h, key, `{"email_provider":"postal","email_api_key":"k","email_api_url":"`+postal.URL+`","email_from":"a@example.com",
		"smtp_host":"127.0.0.1","smtp_port":"1","email_smtp_fallback":true}`)
	test := func() string {
		rec := httptest.NewRecorder()
		h.RequireAuth(h.TestEmailConnection)(rec, authReq(http.MethodPost, "/v1/settings/email/test", "", key))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("status = %d; want 500", rec.Code)
		}
		return rec.Body.String()
	}
	if msg := test(); !strings.Contains(msg, "Your email service works, but the SMTP fallback does not") {
		t.Errorf("message = %s", msg)
	}
	serviceStatus = http.StatusForbidden
	if msg := test(); !strings.Contains(msg, "Postal rejected") || !strings.Contains(msg, "fallback does not work either") {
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
	urls, _ := resp["rsvp_inbound_urls"].(map[string]any)
	if url, _ := urls["mailgun"].(string); !strings.Contains(url, "/v1/email/inbound/mailgun?key=") || !strings.HasSuffix(url, "mime") {
		t.Errorf("rsvp_inbound_urls = %v", urls)
	}
	if _, ok := urls["brevo"]; ok {
		t.Error("a service that cannot receive has an inbound URL")
	}
}
