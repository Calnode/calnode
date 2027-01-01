package handler

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// bookingColourProps is the public theming surface of the booking UI: the only custom
// properties a colour may read on the booking page, the manage page, the directory and
// the embed widget. Each is listed with what it paints in docs/ARCHITECTURE.md §15.
var bookingColourProps = []string{
	"accent", "accent-text",
	"bg", "surface", "surface-muted",
	"text", "text-muted", "text-subtle",
	"border", "overlay",
	"danger", "danger-bg", "success", "success-bg",
	"warning", "warning-bg", "info", "info-bg",
}

var (
	cssCommentRE   = regexp.MustCompile(`(?s)/\*.*?\*/`)
	jsLineComment  = regexp.MustCompile(`(?m)^\s*//.*$`)
	bookingVarRE   = regexp.MustCompile(`var\(\s*--booking-([a-z-]+)\s*(,)?`)
	declRE         = regexp.MustCompile(`([a-zA-Z-]+)\s*:\s*([^;{}]*)`)
	hexColourRE    = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	colourFuncRE   = regexp.MustCompile(`(?i)\b(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(`)
	namedColourRE  = regexp.MustCompile(`(?i)(^|[^\w-])(white|black|red|green|blue|gr[ae]y|silver|maroon|navy|teal|olive|purple|fuchsia|lime|aqua|yellow|orange|pink|brown|gold|ivory|beige|tan|crimson|indigo|violet|coral|salmon|khaki|lavender|plum|orchid|azure|snow|linen|wheat|tomato|turquoise|chocolate|firebrick|darkred|darkgreen|darkblue|lightgr[ae]y|darkgr[ae]y|whitesmoke|gainsboro|slategr[ae]y)([^\w-]|$)`)
	systemColourRE = regexp.MustCompile(`(?i)(^|[^\w-])(canvas|canvastext|field|fieldtext|buttonface|buttontext|buttonborder|highlight|highlighttext|linktext|visitedtext|activetext|graytext|mark|marktext|selecteditem|selecteditemtext|accentcolor|accentcolortext)([^\w-]|$)`)
	styleBlockRE   = regexp.MustCompile(`(?s)<style[^>]*>(.*?)</style>`)
	styleAttrRE    = regexp.MustCompile(`\sstyle="([^"]*)"`)
	svgPaintRE     = regexp.MustCompile(`\s(stroke|fill)="([^"]*)"`)
	jsStyleRE      = regexp.MustCompile(`(?s)var (STYLE|POPUP_STYLE) = (.*?)';\n`)
	jsSVGRE        = regexp.MustCompile(`var SVG_\w+ = '([^']*)'`)
)

// unwrapBookingVars removes every var(--booking-<name>, <fallback>) (fallback included,
// parentheses balanced so an rgba() fallback goes with it) and reports a name that is
// not in bookingColourProps or a var() with no fallback, which would render nothing
// by default.
func unwrapBookingVars(css string) (string, []string) {
	known := map[string]bool{}
	for _, p := range bookingColourProps {
		known[p] = true
	}
	var out strings.Builder
	var problems []string
	for {
		loc := bookingVarRE.FindStringSubmatchIndex(css)
		if loc == nil {
			out.WriteString(css)
			return out.String(), problems
		}
		name := css[loc[2]:loc[3]]
		if !known[name] {
			problems = append(problems, "unknown property --booking-"+name)
		}
		if loc[4] < 0 {
			problems = append(problems, "--booking-"+name+" without a fallback")
		}
		out.WriteString(css[:loc[0]])
		depth, j := 1, loc[1]
		for j < len(css) && depth > 0 {
			switch css[j] {
			case '(':
				depth++
			case ')':
				depth--
			}
			j++
		}
		css = css[j:]
	}
}

// hardcodedColours returns each declaration in css that paints a colour without going
// through a --booking-* property. Box shadows are exempt: they are translucent black
// and read on any background, so they are not part of the theme. So is a declaration
// OF a listed --booking-* property (the built-in dark palette in booking.css): it paints
// nothing itself, it is the value the var() reads.
func hardcodedColours(css string) []string {
	known := map[string]bool{}
	for _, p := range bookingColourProps {
		known[p] = true
	}
	css, problems := unwrapBookingVars(cssCommentRE.ReplaceAllString(css, ""))
	for _, m := range declRE.FindAllStringSubmatch(css, -1) {
		prop, val := strings.ToLower(m[1]), m[2]
		if prop == "box-shadow" {
			continue
		}
		if name, ok := strings.CutPrefix(prop, "--booking-"); ok {
			if !known[name] {
				problems = append(problems, "unknown property "+prop)
			}
			continue
		}
		if hexColourRE.MatchString(val) || colourFuncRE.MatchString(val) || namedColourRE.MatchString(val) || systemColourRE.MatchString(val) {
			problems = append(problems, strings.TrimSpace(m[0]))
		}
	}
	return problems
}

// svgPaints flags inline SVG stroke/fill attributes that name a colour. Icons stroke in
// currentColor so the colour comes from a themable CSS rule.
func svgPaints(src string) []string {
	var problems []string
	for _, m := range svgPaintRE.FindAllStringSubmatch(src, -1) {
		if v := m[2]; v != "none" && v != "currentColor" {
			problems = append(problems, m[1]+`="`+v+`"`)
		}
	}
	return problems
}

// templateColours checks what a server-rendered page can paint: its <style> blocks,
// its style="" attributes (including ones built in its inline script) and its SVGs.
func templateColours(src string) []string {
	var problems []string
	for _, m := range styleBlockRE.FindAllStringSubmatch(src, -1) {
		problems = append(problems, hardcodedColours(m[1])...)
	}
	for _, m := range styleAttrRE.FindAllStringSubmatch(src, -1) {
		problems = append(problems, hardcodedColours(m[1])...)
	}
	return append(problems, svgPaints(src)...)
}

// widgetColours checks the widget's own style layer (STYLE, POPUP_STYLE) and its SVG
// icons. The accent defaults it sets on the host element from /public are data, not
// styles, and are out of scope here.
func widgetColours(t *testing.T, src string) []string {
	blocks := jsStyleRE.FindAllStringSubmatch(src, -1)
	if len(blocks) != 2 {
		t.Fatalf("embed.js: expected the STYLE and POPUP_STYLE blocks, found %d", len(blocks))
	}
	var problems []string
	for _, b := range blocks {
		problems = append(problems, hardcodedColours(jsLineComment.ReplaceAllString(b[2], ""))...)
	}
	svgs := jsSVGRE.FindAllStringSubmatch(src, -1)
	if len(svgs) == 0 {
		t.Fatal("embed.js: found no SVG_* icons to check")
	}
	for _, s := range svgs {
		problems = append(problems, svgPaints(s[1])...)
	}
	return problems
}

// TestBookingColoursUseCustomProperties keeps every booking surface themable from one
// host rule. booking.css is shared by the booking page, the manage page, the directory
// and the widget's shadow root; each surface also has a small style layer of its own.
// A colour written there directly, instead of as var(--booking-<name>, <today's value>),
// is one a dark or branded site cannot reach without overriding selectors inside the
// shadow root. See docs/ARCHITECTURE.md §15.
func TestBookingColoursUseCustomProperties(t *testing.T) {
	surfaces := map[string][]string{
		"booking.css":    hardcodedColours(string(bookingCSS)),
		"embed.js":       widgetColours(t, string(embedJS)),
		"book.html":      templateColours(bookTmplSrc),
		"manage.html":    templateColours(manageTmplSrc),
		"_shared.html":   templateColours(sharedPartialsSrc),
		"directory.html": templateColours(directoryTmplSrc),
	}
	names := make([]string, 0, len(surfaces))
	for n := range surfaces {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, p := range surfaces[n] {
			t.Errorf("%s: %s — wrap the colour as var(--booking-<name>, <value>) with a name from bookingColourProps", n, p)
		}
	}
}

// TestColourGuardCatchesHardcodedColours proves the guard above is not vacuous: each
// way a colour can be written is caught, and the wrapped and exempt forms are not.
func TestColourGuardCatchesHardcodedColours(t *testing.T) {
	bad := []string{
		`.a { color: #111827; }`,
		`.a{background:#fff}`,
		`.a { border: 1px solid rgba(0,0,0,.1); }`,
		`.a { background: white; }`,
		`.a { color: var(--booking-text); }`,
		`.a { color: var(--booking-txt, #111827); }`,
		`.a { outline: 2px solid hsl(0 0% 0%); }`,
		`.a { background-color: Field; }`,
		`:host([theme="dark"]) { --booking-txt: #111827; }`,
		`:host([theme="dark"]) { --calnode-bg: #111827; }`,
	}
	for _, css := range bad {
		if len(hardcodedColours(css)) == 0 {
			t.Errorf("guard missed %q", css)
		}
	}
	good := []string{
		`.a { color: var(--booking-text, #111827); }`,
		`.a { outline: 2px solid var(--booking-info, rgba(14,165,233,.35)); }`,
		`.a { box-shadow: 0 1px 3px rgba(0,0,0,.06); }`,
		`.a { background-color: var(--booking-bg, Field); }`,
		`#month-label { white-space: nowrap; color: currentColor; background: transparent; }`,
		`/* #e5e7eb in a comment */ .a { border-color: inherit; }`,
		`:host([theme="dark"]) { color-scheme: dark; --booking-bg: #111827; --booking-overlay: rgba(0, 0, 0, .7); }`,
	}
	for _, css := range good {
		if p := hardcodedColours(css); len(p) != 0 {
			t.Errorf("guard flagged %q: %v", css, p)
		}
	}
	if len(svgPaints(`<svg fill="none" stroke="#16a34a">`)) != 1 || len(svgPaints(`<svg fill="none" stroke="currentColor">`)) != 0 {
		t.Error("svg paint check is wrong")
	}
}

// TestBookingColourPropsAreDocumented keeps the documented list in step with the one
// the guard enforces, so an embedder reading ARCHITECTURE.md sees every name.
func TestBookingColourPropsAreDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/ARCHITECTURE.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range bookingColourProps {
		if !strings.Contains(string(doc), "`--booking-"+p+"`") {
			t.Errorf("docs/ARCHITECTURE.md does not document `--booking-%s`", p)
		}
	}
}

// TestPopupThemePropsMatchTheList keeps the colours a popup copies from its trigger
// (POPUP_THEME_PROPS in embed.js) equal to the documented list minus the accent pair,
// which the widget sets per account. A name missing there would not reach popups.
func TestPopupThemePropsMatchTheList(t *testing.T) {
	m := regexp.MustCompile(`(?s)var POPUP_THEME_PROPS = \[(.*?)\];`).FindStringSubmatch(string(embedJS))
	if m == nil {
		t.Fatal("embed.js: POPUP_THEME_PROPS not found")
	}
	var got []string
	for _, q := range regexp.MustCompile(`'([a-z-]+)'`).FindAllStringSubmatch(m[1], -1) {
		got = append(got, q[1])
	}
	var want []string
	for _, p := range bookingColourProps {
		if p != "accent" && p != "accent-text" {
			want = append(want, p)
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("POPUP_THEME_PROPS = %v, want %v", got, want)
	}
}
