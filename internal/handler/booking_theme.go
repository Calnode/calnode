package handler

import "net/http"

// themeCookie persists a ?theme= choice across the public pages, the same way langCookie
// persists ?lang=: a site that links its booking page with ?theme=auto keeps the visitor
// on that theme through a Stripe Checkout return (whose success URL carries no theme) and
// on the manage page reached from the confirmation email.
const themeCookie = "calnode_theme"

// pageTheme is the booking, manage and directory pages' counterpart of the widget's theme
// attribute (docs/ARCHITECTURE.md §15): "dark" or "auto" selects the built-in dark palette
// in booking.css, rendered as data-calnode-theme on <html>. It returns "" for the light
// default, so a page without a theme renders exactly the markup it always had.
//
// An explicit ?theme= wins and is stored in themeCookie (light too, so it can undo an
// earlier choice); otherwise the cookie applies. An unknown value is ignored, neither
// applied nor stored.
func (h *Handler) pageTheme(w http.ResponseWriter, r *http.Request) string {
	if q := r.URL.Query().Get("theme"); q != "" {
		if theme, ok := parseTheme(q); ok {
			http.SetCookie(w, &http.Cookie{ // #nosec G124 -- HttpOnly/SameSite/Secure are all set; Secure is h.secureCookie (dynamic on BASE_URL scheme), which gosec's static check can't verify
				Name: themeCookie, Value: q, Path: "/",
				MaxAge: 365 * 24 * 60 * 60, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: h.secureCookie,
			})
			return theme
		}
	}
	if c, err := r.Cookie(themeCookie); err == nil {
		if theme, ok := parseTheme(c.Value); ok {
			return theme
		}
	}
	return ""
}

// parseTheme maps a theme value to what the pages render ("" for light) and reports
// whether it is one of the three. Values are exact and lower case, as in the widget's
// attribute selectors.
func parseTheme(v string) (string, bool) {
	switch v {
	case "light":
		return "", true
	case "dark", "auto":
		return v, true
	}
	return "", false
}

// themeOwnsAccent reports whether a page leaves the accent pair off <body> so the theme's
// own accent applies: only under a theme, and only for an account on the default accent,
// which would vanish on the dark card. A chosen accent stays the account's on every theme.
// An empty or invalid value counts as the default, as it does everywhere else
// (accentOrDefault). Mirrors applyAccent in embed.js.
func themeOwnsAccent(theme, accent string) bool {
	return theme != "" && accentOrDefault(accent) == accentFallback
}
