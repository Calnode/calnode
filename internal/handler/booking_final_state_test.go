package handler

import (
	"bytes"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/i18n"
)

// bookPageScript renders book.html and returns its main page script: the inline
// <script> that defines SLUG, as the browser would run it. redirect and withID fill the
// post-booking redirect exactly as BookPage would after its own validation; the
// "refused" scenario passes a value that validation would never let through, to show
// the browser-side check stands on its own.
func bookPageScript(t *testing.T, redirect string, withID bool) string {
	t.Helper()
	var buf bytes.Buffer
	if err := bookTmpl.Execute(&buf, bookPageData{
		T:                     i18n.Default().T,
		Slug:                  "intro",
		Locale:                "en",
		BookingLogicJS:        template.JS(bookingLogicJS), // #nosec G203 -- our own bundled JS constant
		RedirectURL:           redirect,
		RedirectWithBookingID: withID,
	}); err != nil {
		t.Fatalf("render book.html: %v", err)
	}
	for _, m := range regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(buf.String(), -1) {
		if strings.Contains(m[1], "const SLUG") {
			return m[1]
		}
	}
	t.Fatal("book.html has no page script defining SLUG")
	return ""
}

// TestBookPage_confirmationIsFinal runs book.html's real page script under node against a
// small fake DOM (testdata/book_final_state.js) and checks the harm #268 is about: once a
// booking is confirmed, a second submit sends nothing and the calendar no longer leads
// back into the form. Both entry points to the confirmation are covered: a booking made
// through the form, and the return from Stripe Checkout. Skips without node, like the
// CLDR cross-check.
func TestBookPage_confirmationIsFinal(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available; skipping the book.html behaviour test")
	}
	dir := t.TempDir()
	logic := filepath.Join(dir, "booking-logic.js")
	if err := os.WriteFile(logic, []byte(bookingLogicJS), 0o600); err != nil {
		t.Fatal(err)
	}
	harness, err := filepath.Abs(filepath.Join("testdata", "book_final_state.js"))
	if err != nil {
		t.Fatal(err)
	}
	const thanks = "https://thanks.example/done?src=cal"
	for _, tc := range []struct {
		scenario string
		redirect string
		withID   bool
	}{
		{"submit", "", false},
		{"paid", "", false},
		{"redirect", thanks, true},
		{"redirect-paid", thanks, true},
		{"redirect-refused", "http://thanks.example/done", true},
		{"redirect-assistant", thanks, true},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			page := filepath.Join(t.TempDir(), "page.js")
			if err := os.WriteFile(page, []byte(bookPageScript(t, tc.redirect, tc.withID)), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(node, harness, page, logic, tc.scenario).CombinedOutput() // #nosec G204 -- fixed test inputs
			if err != nil {
				t.Fatalf("%s\n%v", out, err)
			}
			// node exits 0 when its event loop drains with a promise still pending, so a
			// hung step would otherwise pass silently. The harness prints ok only at the end.
			if strings.TrimSpace(string(out)) != "ok" {
				t.Fatalf("harness did not finish (want \"ok\"):\n%s", out)
			}
		})
	}
}

// TestManagePage_successIsFinal pins manage.html's half: after a reschedule or a cancel
// succeeds, the page cannot navigate away from the success view or send either action
// again, since the times it holds describe the booking as it was (#268).
func TestManagePage_successIsFinal(t *testing.T) {
	var buf bytes.Buffer
	if err := manageTmpl.Execute(&buf, managePageData{T: i18n.Default().T}); err != nil {
		t.Fatalf("render manage.html: %v", err)
	}
	src := buf.String()
	for _, want := range []string{
		"function showView(id) {\n    if (finalized) return;",
		"if (finalized || !pickedSlot) return;", // confirm reschedule
		"finalize('success-reschedule-view');",  // reschedule success
		"finalize('success-cancel-view');",      // cancel success
		"$('confirm-cancel-btn').addEventListener('click', async () => {\n    if (finalized) return;",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("manage.html no longer contains %q - the success view may not be final any more", want)
		}
	}
}

// TestEmbedJS_confirmationIsFinal pins the widget's half. It builds its own calendar and
// form, so book.html's guards don't cover it: once confirmed, the calendar renders
// disabled, a second submit is refused, and "Book another time" resets the widget in
// place rather than navigating the host page.
func TestEmbedJS_confirmationIsFinal(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()
	for _, want := range []string{
		"var isFinal = st.view === 'confirm';",
		"if (!has || isFinal) btn.disabled = true;",
		"next.disabled = isFinal;",
		"if (cta.disabled || self.state.view === 'confirm') return;",
		"t(this.i18n, 'book_another_time')",
		"bookAnother() {",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("embed.js no longer contains %q - the confirmation may not be final in the widget", want)
		}
	}
	// "Book another time" must not navigate: the widget lives on someone else's page.
	start := strings.Index(body, "bookAnother() {")
	if end := strings.Index(body[start:], "\n    }"); start < 0 || end < 0 ||
		strings.Contains(body[start:start+end], "location") {
		t.Error("bookAnother must reset the widget's own state, never navigate the host page")
	}
}
