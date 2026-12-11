package handler

import (
	"net/http"
	"net/url"
	"strings"
)

// maxRedirectURLLen bounds event_types.redirect_url. Generous for a thank-you page with
// tracking parameters, small enough that the column can't be used as storage.
const maxRedirectURLLen = 2000

// validRedirectURL checks an event type's post-booking redirect (#268) and returns it
// trimmed. Empty is valid and means "no redirect". Anything else must be an absolute
// https URL with a host and no credentials: the same https-and-host rule as the other
// operator-supplied links (validVideoURL), tightened because this one is navigated to
// automatically. Userinfo is refused because "https://trusted.example@evil.example/"
// reads as one site and goes to another, which is what makes an admin-set redirect worth
// stealing. Whitespace and control characters are refused rather than cleaned up.
//
// Checked when the event type is saved, again when a page or the widget is given the
// value, and once more in the browser before navigating (BookingLogic.redirectTarget and
// its mirror in embed.js), so a value that predates a tightened rule never reaches a
// visitor.
func validRedirectURL(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", true
	}
	if len(v) > maxRedirectURLLen {
		return "", false
	}
	for _, r := range v {
		if r <= ' ' || r == 0x7f {
			return "", false
		}
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return "", false
	}
	return v, true
}

// errRedirectURL is the message for a refused redirect_url.
const errRedirectURL = "redirect_url must be an absolute https:// URL without credentials (user:password@)"

// servedRedirectURL is the redirect a booking page or the widget may be given: the
// stored value if it still passes validRedirectURL, otherwise "" (no redirect), logged
// so the operator can find and fix it. A row written before a rule was tightened, or by
// hand, must not reach a visitor.
func (h *Handler) servedRedirectURL(r *http.Request, slug, raw string) string {
	if raw == "" {
		return ""
	}
	v, ok := validRedirectURL(raw)
	if !ok {
		h.logger.WarnContext(r.Context(), "event type redirect_url fails validation; not redirecting", "slug", slug)
		return ""
	}
	return v
}
