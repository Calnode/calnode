package handler

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/i18n"
)

// themeBlock returns the declarations of the first rule in booking.css whose selector is
// exactly sel, normalised to sorted "prop: value" lines so two blocks compare by content.
func themeBlock(t *testing.T, css, sel string) []string {
	t.Helper()
	css = cssCommentRE.ReplaceAllString(css, "")
	i := strings.Index(css, sel+" {")
	if i < 0 {
		t.Fatalf("booking.css: no rule %q", sel)
	}
	body := css[i+len(sel)+2:]
	body = body[:strings.Index(body, "}")]
	var decls []string
	for _, d := range strings.Split(body, ";") {
		if d = strings.Join(strings.Fields(d), " "); d != "" {
			decls = append(decls, d)
		}
	}
	sort.Strings(decls)
	return decls
}

const (
	darkSel = `:where(:root[data-calnode-theme="dark"]), :host([theme="dark"])`
	autoSel = `:where(:root[data-calnode-theme="auto"]), :host([theme="auto"])`
)

// TestBookingThemeAutoMatchesDark keeps the two copies of the dark palette equal: "auto"
// repeats it inside @media (prefers-color-scheme: dark), because a selector cannot be
// made conditional on a media query.
func TestBookingThemeAutoMatchesDark(t *testing.T) {
	css := string(bookingCSS)
	media := css[strings.Index(css, "@media (prefers-color-scheme: dark)"):]
	dark, auto := themeBlock(t, css, darkSel), themeBlock(t, media, autoSel)
	if strings.Join(dark, ";") != strings.Join(auto, ";") {
		t.Errorf("auto (dark half) differs from dark:\n dark: %v\n auto: %v", dark, auto)
	}
}

// TestBookingThemeCoversEveryProperty: the dark palette sets every listed property, so
// no light fallback (a white panel, a pale border) survives in a themed widget, and sets
// color-scheme so native controls match. The light half of "auto" restores exactly the
// default accent pair that the element carries when no theme is set.
func TestBookingThemeCoversEveryProperty(t *testing.T) {
	dark := strings.Join(themeBlock(t, string(bookingCSS), darkSel), ";")
	if !strings.Contains(dark, "color-scheme: dark") {
		t.Error("dark palette does not set color-scheme: dark")
	}
	for _, p := range bookingColourProps {
		if !strings.Contains(dark, "--booking-"+p+":") {
			t.Errorf("dark palette does not set --booking-%s", p)
		}
	}
	light := themeBlock(t, string(bookingCSS), autoSel)
	want := []string{"--booking-accent-text: #fff", "--booking-accent: " + accentFallback}
	sort.Strings(want)
	if strings.Join(light, ";") != strings.Join(want, ";") || accentForeground(accentFallback) != "#ffffff" {
		t.Errorf("light half of auto = %v, want %v", light, want)
	}
}

// TestEmbedDefaultAccentMatchesGo: embed.js decides whether the theme owns the accent by
// comparing with its own copy of the default, which must be accentFallback.
func TestEmbedDefaultAccentMatchesGo(t *testing.T) {
	m := regexp.MustCompile(`var DEFAULT_ACCENT = '([^']*)'`).FindStringSubmatch(string(embedJS))
	if m == nil || m[1] != accentFallback {
		t.Fatalf("embed.js DEFAULT_ACCENT = %v, want %q", m, accentFallback)
	}
}

func TestThemeOwnsAccent(t *testing.T) {
	for _, c := range []struct {
		theme, accent string
		want          bool
	}{
		{"", accentFallback, false},    // no theme: the pages keep their markup
		{"dark", accentFallback, true}, // default accent would vanish on the dark card
		{"auto", accentFallback, true}, // booking.css supplies both halves
		{"dark", "#60a5fa", false},     // a chosen accent stays the account's
		{"dark", "", true},             // invalid/empty counts as the default
		{"auto", "#FFE500", false},
	} {
		if got := themeOwnsAccent(c.theme, c.accent); got != c.want {
			t.Errorf("themeOwnsAccent(%q, %q) = %v, want %v", c.theme, c.accent, got, c.want)
		}
	}
}

func TestPageTheme(t *testing.T) {
	h := &Handler{}
	get := func(target string, cookie *http.Cookie) (string, *httptest.ResponseRecorder) {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		return h.pageTheme(w, r), w
	}
	stored := func(w *httptest.ResponseRecorder) string {
		for _, c := range w.Result().Cookies() {
			if c.Name == themeCookie {
				return c.Value
			}
		}
		return ""
	}
	for _, c := range []struct {
		target     string
		cookie     string
		want, save string
	}{
		{"/book/x", "", "", ""},
		{"/book/x?theme=dark", "", "dark", "dark"},
		{"/book/x?theme=auto", "", "auto", "auto"},
		{"/book/x?theme=light", "dark", "", "light"}, // undoes an earlier choice
		{"/book/x", "auto", "auto", ""},              // the cookie carries it on
		{"/book/x?theme=Dark", "", "", ""},           // exact values only, as in CSS
		{"/book/x?theme=%22%3E", "dark", "dark", ""}, // unknown: ignored, not stored
		{"/book/x", "neon", "", ""},
	} {
		var ck *http.Cookie
		if c.cookie != "" {
			ck = &http.Cookie{Name: themeCookie, Value: c.cookie}
		}
		got, w := get(c.target, ck)
		if got != c.want || stored(w) != c.save {
			t.Errorf("%s (cookie %q): theme %q, stored %q; want %q, %q", c.target, c.cookie, got, stored(w), c.want, c.save)
		}
	}
}

// TestThemedPageMarkup: without a theme the three pages render the markup they always
// had (no attribute on <html>, the accent pair on <body>); with one, <html> carries it,
// and <body> drops the accent only when the theme owns it.
func TestThemedPageMarkup(t *testing.T) {
	render := map[string]func(theme string, fromTheme bool) string{
		"book": func(theme string, fromTheme bool) string {
			var b bytes.Buffer
			if err := bookTmpl.Execute(&b, bookPageData{Locale: "en", T: i18n.Default().T, AccentColor: accentFallback, AccentForeground: "#ffffff", Theme: theme, AccentFromTheme: fromTheme}); err != nil {
				t.Fatal(err)
			}
			return b.String()
		},
		"manage": func(theme string, fromTheme bool) string {
			var b bytes.Buffer
			if err := manageTmpl.Execute(&b, managePageData{Locale: "en", T: i18n.Default().T, AccentColor: accentFallback, AccentForeground: "#ffffff", Theme: theme, AccentFromTheme: fromTheme}); err != nil {
				t.Fatal(err)
			}
			return b.String()
		},
		"directory": func(theme string, _ bool) string {
			var b bytes.Buffer
			if err := directoryTmpl.Execute(&b, directoryPageData{Locale: "en", T: i18n.Default().T, Theme: theme}); err != nil {
				t.Fatal(err)
			}
			return b.String()
		},
	}
	accent := `<body style="--booking-accent:#111827;--booking-accent-text:#ffffff">`
	for name, r := range render {
		plain := r("", false)
		if !strings.Contains(plain, `<html lang="en">`) || strings.Contains(plain, "data-calnode-theme") {
			t.Errorf("%s without theme: <html> changed", name)
		}
		if name != "directory" && !strings.Contains(plain, accent) {
			t.Errorf("%s without theme: accent missing from <body>", name)
		}
		for _, theme := range []string{"dark", "auto"} {
			if out := r(theme, false); !strings.Contains(out, `<html lang="en" data-calnode-theme="`+theme+`">`) {
				t.Errorf("%s theme %s: <html> lacks data-calnode-theme", name, theme)
			} else if name != "directory" && !strings.Contains(out, accent) {
				t.Errorf("%s theme %s with a chosen accent: accent missing from <body>", name, theme)
			}
			if out := r(theme, true); name != "directory" && (!strings.Contains(out, "<body>") || strings.Contains(out, "--booking-accent:#")) {
				t.Errorf("%s theme %s on the default accent: <body> still sets the accent", name, theme)
			}
		}
	}
}
