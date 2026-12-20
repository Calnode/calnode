package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/booking"
)

// The embed widget script and the stylesheet it pulls are linked WITHOUT a version
// query from third-party host pages, so they must (a) carry a content-hash ETag and
// (b) answer If-None-Match with a 304 — that's what lets a redeploy propagate within
// minutes instead of being pinned for the full max-age.
func TestEmbedJS_etagRevalidation(t *testing.T) {
	h := &Handler{}

	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("first GET: status = %d, want 200", res.StatusCode)
	}
	etag := res.Header.Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("missing/!quoted ETag: %q", etag)
	}
	if cc := res.Header.Get("Cache-Control"); !strings.Contains(cc, "max-age=300") || !strings.Contains(cc, "must-revalidate") {
		t.Errorf("Cache-Control = %q, want max-age=300 + must-revalidate", cc)
	}
	if res.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Error("embed.js must be CORS-public")
	}

	// A conditional request with the matching ETag returns 304 (no bytes re-shipped).
	req := httptest.NewRequest(http.MethodGet, "/embed.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	h.EmbedJS(rec2, req)
	if rec2.Result().StatusCode != http.StatusNotModified {
		t.Fatalf("conditional GET: status = %d, want 304", rec2.Result().StatusCode)
	}
	if rec2.Body.Len() != 0 {
		t.Errorf("304 should have empty body, got %d bytes", rec2.Body.Len())
	}
}

// EU AI Act Art. 50(1): the embed widget's "Book by chat" drawer must carry the same
// persistent AI-disclosure notice as the hosted booking page (book.html). embed.js now
// fetches its strings (including "assistant_disclosure") from the same server-side
// locale JSON book.html reads via {{.T}} — see PublicEventType's "i18n" response field
// and internal-docs/i18n-plan.md — so drift is structurally impossible rather than
// something to string-match for. This guards that the *wiring* is actually there: the
// disclosure element pulls from the fetched i18n map (t(this.i18n, 'assistant_disclosure')),
// not a hardcoded literal that could silently diverge again.
func TestEmbedJS_assistantDisclosure(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()

	if !strings.Contains(body, `t(this.i18n, 'assistant_disclosure')`) {
		t.Fatal("embed.js disclosure no longer reads from the shared i18n lookup - it may have regressed to a hardcoded literal that can drift from book.html")
	}
	if !strings.Contains(body, `role: 'note'`) && !strings.Contains(body, `'role': 'note'`) {
		t.Error("embed.js disclosure element is missing role: 'note' (accessibility exposure)")
	}
}

func TestBookingCSS_cacheModes(t *testing.T) {
	h := &Handler{}

	// Unversioned: short cache + revalidate + ETag.
	rec := httptest.NewRecorder()
	h.BookingCSS(rec, httptest.NewRequest(http.MethodGet, "/booking.css", nil))
	res := rec.Result()
	if res.Header.Get("ETag") == "" {
		t.Error("unversioned booking.css must carry an ETag")
	}
	if cc := res.Header.Get("Cache-Control"); !strings.Contains(cc, "must-revalidate") {
		t.Errorf("unversioned Cache-Control = %q, want must-revalidate", cc)
	}

	// Versioned (?v=…): immutable long cache.
	rec2 := httptest.NewRecorder()
	h.BookingCSS(rec2, httptest.NewRequest(http.MethodGet, "/booking.css?v="+bookingCSSVersion, nil))
	if cc := rec2.Result().Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("versioned Cache-Control = %q, want immutable", cc)
	}
}

// Form controls take their font family from the UA stylesheet unless told otherwise, so
// without this rule every button in the widget ignores the font the embedding page set
// on <calnode-booking>. Nothing else in the suite renders CSS, so pin the rule itself.
func TestBookingCSS_controlsInheritFontFamily(t *testing.T) {
	if !strings.Contains(string(bookingCSS), "button, input, select, textarea { font-family: inherit; }") {
		t.Error("booking.css no longer makes form controls inherit font-family; buttons fall back to the UA font inside the embed widget")
	}
}

// #255: the host page can pass name/email so the booking form arrives pre-filled and
// read-only. This is a source-level guard: the widget is a web component with no test
// harness here, so what is pinned is that the attributes are still read and still
// render as `readonly` (not `disabled`, which would drop the field from the tab order).
func TestEmbedJS_identityPrefill(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()

	for _, want := range []string{
		`this.getAttribute('name')`,
		`this.getAttribute('email')`,
		`nameAttrs.readonly = 'readonly'`,
		`emailAttrs.readonly = 'readonly'`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("embed.js no longer contains %q - identity prefill may have regressed", want)
		}
	}
	if strings.Contains(body, `disabled = 'disabled'`) {
		t.Error("identity fields use disabled, which removes them from the tab order; use readonly")
	}
}

// The metadata="" attribute is mirrored, not shared, validation: embed.js carries its own
// copy of booking.EncodeMetadata's limits so a value the server would refuse is dropped
// in the browser rather than failing the attendee's booking. Source-level, like the
// prefill guard above (no harness runs the widget); the numbers come from the Go
// constants, so changing a limit on one side only fails here.
func TestEmbedJS_metadataMirrorsServerLimits(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()

	for _, want := range []string{
		`this.metadata = parseMetadata(this.getAttribute('metadata'))`,
		`if (self.metadata) payload.metadata = self.metadata;`,
		`console.warn('<calnode-booking>: ignoring the metadata attribute because '`,
		`/^[a-z0-9_]{1,40}$/`,
		fmt.Sprintf(`keys.length > %d`, booking.MaxMetadataKeys),
		fmt.Sprintf(`.length > %d) return 'the value of`, booking.MaxMetadataValueChars),
		fmt.Sprintf(`new TextEncoder().encode(json).length > %d`, booking.MaxMetadataBytes),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("embed.js no longer contains %q - the metadata attribute may have drifted from booking.EncodeMetadata", want)
		}
	}
}

// TestEmbedJS_phoneOutboundRequired pins the widget half of the "we'll call you" location:
// the widget builds its own form, so the required number field and its client-side check
// live here separately from book.html. The server refuses a missing number either way
// (TestBookingPhoneOutbound); this keeps the widget from offering a form that can only fail.
func TestEmbedJS_phoneOutboundRequired(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()

	for _, want := range []string{
		`this.info.phone_required`,
		`phone.required = true`,
		`'phone_outbound_number'`,
		`if ((phoneRequired || choice === 'phone') && !phone.value.trim())`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("embed.js no longer contains %q - the required phone field may have regressed", want)
		}
	}
}

// TestEmbedJS_locationChoice pins the widget half of the video / phone choice (#263): the
// radios, the number required only for a phone call, no number sent for video, and the
// choice sent as location_choice. The server's half is TestBookingLocationChoice.
func TestEmbedJS_locationChoice(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()

	for _, want := range []string{
		`name: 'location_choice', value: 'video'`,
		`name: 'location_choice', value: 'phone'`,
		`choiceVideo.checked = true`,
		`'location_choice_label'`,
		`phone.required = isPhone`,
		`phone: choice === 'video' ? '' : phone.value.trim(), location_choice: choice`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("embed.js no longer contains %q - the video / phone choice may have regressed", want)
		}
	}
}

// TestEmbedJS_nextAvailable pins the widget half of the next available time (#254). The
// widget does not load booking-logic.js, so it carries its own copies of the two helpers
// and reads the setting off /public; a BookingLogic call here would throw on the host site.
func TestEmbedJS_nextAvailable(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.EmbedJS(rec, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	body := rec.Body.String()

	for _, want := range []string{
		`this.info.show_next_available`,
		`function earliestFreeSlot(slots)`,
		`function monthsToProbe(now, maxDate, capMonths)`,
		`if (r.degraded) return;`,
		`t(this.i18n, 'next_available_hint')`,
		`class: 'next-available'`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("embed.js no longer contains %q - the next available time may have regressed", want)
		}
	}
	// Comments name BookingLogic as the original; only a call would throw.
	if call := regexp.MustCompile(`BookingLogic\.\w+\(`).FindString(body); call != "" {
		t.Errorf("embed.js calls %s, but the widget does not load booking-logic.js", call)
	}
}
