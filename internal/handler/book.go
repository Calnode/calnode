package handler

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"

	"github.com/calnode/calnode/internal/i18n"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
)

//go:embed templates/book.html
var bookTmplSrc string

// bookingLogicJS is the shared pure date/slot/format module (booking-logic.js), inlined into the
// book + manage pages and prepended to embed.js so all three booking surfaces share one tested copy.
//
//go:embed assets/booking-logic.js
var bookingLogicJS string

// Shared chrome partials (consent/tracking/footer) are parsed first so book.html can
// reference them via {{template "trackingHead" .}} etc. supportedLocales is registered
// here (not a per-request data field like .T) because it's the same static list on every
// request — a language switcher option, not a translation lookup.
var bookTmpl = template.Must(template.Must(template.New("book").Funcs(template.FuncMap{
	"supportedLocales": i18n.SupportedLocales,
}).Parse(sharedPartialsSrc)).Parse(bookTmplSrc))

type bookQuestion struct {
	ID       string
	Label    string
	QType    string
	Options  []string
	Required bool
	// DefaultCountryCode ("+48") is shown as the phone field's placeholder, so the
	// attendee knows a national number is fine. Phone questions only (#260).
	DefaultCountryCode string
}

type bookPageData struct {
	PhoneChoice bool
	// RedirectURL is where the page sends the booker once a booking is confirmed, or ""
	// (#268). Re-validated here, not trusted from the row, and again in the browser.
	// RedirectWithBookingID appends ?booking_id=.
	RedirectURL           string
	RedirectWithBookingID bool
	// PhoneRequired is the "we'll call you" location: the same phone field, but required,
	// because the attendee's number is the only way the host can reach them.
	PhoneRequired    bool
	AccentColor      string
	AccentForeground string
	Theme            string // "dark" or "auto": the built-in dark palette; "" = light (pageTheme)
	AccentFromTheme  bool   // leave the accent pair off <body> for the theme's (themeOwnsAccent)
	Slug             string
	Name             string
	Description      template.HTML
	DurationLabel    string
	HostName         string
	HostInitial      string
	AvatarURL        string
	Hosts            []hostDisplay // faces for the info panel (1 = single, >1 = group stack); capped at maxHostFaces
	HostsMore        int           // >0 when the stack was capped: hosts not drawn, shown as a "+N" chip
	HostsLabel       string        // "Alex, Sam & 2 others" for the group case
	// SoleHostName is the host's name when this event type has exactly one, and "" when
	// it has several. It is what lets an empty day read "Alex has no available times on
	// …": a group label ("Alex, Sam & 2 others") in that sentence would need a plural
	// verb no translation key can supply, so the message drops the name instead (#20).
	SoleHostName string
	// MinNoticeLabel is the translated minimum-notice duration ("4 hours"), or "" when the
	// event type sets none. Rendered here rather than derived by the page's JS because the
	// server already knows the resolved locale — the /slots call the page makes carries no
	// ?lang=, so a label built from its response would silently ignore a language override.
	MinNoticeLabel string
	LocationLabel  string
	PriceLabel     string // formatted price (e.g. "$50.00"); empty for free events
	PriceCents     int    // raw price for the dataLayer conversion value (0 = free)
	Currency       string // ISO 4217, lowercase
	MaxFutureDays  int
	NextAvailable  bool // show the "next available" button above the time list (#254)
	Questions      []bookQuestion
	// AssistantEnabled shows the conversational-booking chat panel when the LLM layer is on.
	AssistantEnabled bool
	// AssistantDisclosure is the persistent AI-disclosure notice on the chat panel (Art. 50(1)).
	AssistantDisclosure string
	// AssistantGreeting is the chat panel's opening line — the event type's admin
	// override if set, else the locale-keyed default. See assistantGreeting().
	AssistantGreeting string
	// CSSVersion cache-busts the /booking.css link (content hash).
	CSSVersion string
	// BookingLogicJS is the shared booking-calendar logic module, inlined ahead of the page script.
	BookingLogicJS template.JS
	// Locale is the resolved BCP-47 code (e.g. "en", "es") for <html lang>. T looks up a
	// translation key server-side; I18NJSON is the same locale's full string table,
	// embedded for the page's own JS (see internal-docs/i18n-plan.md).
	Locale   string
	T        func(string) string
	I18NJSON template.JS
	// Tracking
	HeadHTML         template.HTML // operator-configured <head> code injection (trusted)
	GTMContainerID   string        // native GTM container (validated GTM-XXXX); "" = off
	GA4MeasurementID string        // native GA4 measurement id (validated G-XXXX); "" = off
	DataLayerEnabled bool
	DataLayerFields  template.JS // JSON array of enabled dataLayer field keys
	QuestionsJSON    template.JS // {questionID: label} map for labelling answers in dataLayer
	// Branding
	BusinessName  string
	LogoURL       string
	LogoHeight    int
	LogoOpacity   string // CSS opacity value, e.g. "1" or "0.6"
	BannerURL     string
	BannerOpacity string // CSS opacity value, e.g. "1" or "0.6"
	PrivacyURL    string // operator Privacy Policy URL; "" hides the footer/banner link
	TermsURL      string // operator Terms URL; "" hides the footer link
	HidePoweredBy bool   // operator switched the "Powered by" link off
	// DemoMode shows the "public demo" banner + a noindex meta tag (see internal/demo).
	DemoMode bool
}

// hostDisplay is one host's identity for the public booking page.
type hostDisplay struct {
	ID        string
	Name      string
	Initial   string
	AvatarURL string
	Z         int // stacking order: leftmost face paints on top of the next
}

func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}
	return ""
}

// displayHosts resolves the faces to show for an event type's booking page by
// routing mode: the single required host (Normal), the top-priority rotation host
// (round-robin — best-effort, the actual pick happens at booking time), or all
// required hosts (Group). Archived members are excluded.
func (h *Handler) displayHosts(ctx context.Context, etID, mode string) []hostDisplay {
	role := "required"
	if mode == "round_robin" {
		role = "rotation"
	}
	rows, err := h.db.QueryContext(ctx, `
		SELECT u.name, COALESCE(u.avatar_url, '')
		FROM event_type_hosts eth JOIN users u ON u.id = eth.user_id
		WHERE eth.event_type_id = ? AND eth.role = ? AND u.archived_at IS NULL
		ORDER BY eth.priority ASC, u.name ASC`, etID, role)
	if err != nil {
		h.logger.ErrorContext(ctx, "book page: display hosts", "error", err)
		return nil
	}
	defer rows.Close()
	var out []hostDisplay
	for rows.Next() {
		var name, avatar string
		if err := rows.Scan(&name, &avatar); err != nil {
			continue
		}
		out = append(out, hostDisplay{Name: name, Initial: firstRune(name), AvatarURL: avatar})
	}
	// Round-robin shows the whole rotation team by default (stacked faces) — anyone in
	// the pool might take the meeting. Showing only the top-priority host was misleading:
	// it surfaced one specific person (often one with no availability) over slots that
	// actually belong to someone else. On slot-pick the JS narrows the header to that
	// slot's assigned host. Other modes show their whole required set.
	return out
}

// maxHostFaces caps the host face stack in the info panel. The panel is 240px
// wide with 1.5rem padding (192px of content); each face is 56px and the stack
// overlaps by 16px, so four circles already fill 176px. Drawing every face of a
// six-host team overflowed the panel and spilled into the calendar (#166). Three
// faces plus a "+N" chip matches the label, which names at most three hosts.
const maxHostFaces = 3

// capHostFaces returns at most limit faces for drawing.
func capHostFaces(hosts []hostDisplay, limit int) []hostDisplay {
	if limit <= 0 || len(hosts) <= limit {
		return hosts
	}
	return hosts[:limit]
}

// hostsOverflow counts the hosts capHostFaces left out, for the "+N" chip.
func hostsOverflow(hosts []hostDisplay, limit int) int {
	if limit <= 0 || len(hosts) <= limit {
		return 0
	}
	return len(hosts) - limit
}

// hostsLabel renders a group host list as "Alex, Sam & 2 others" (first names), or
// "Alex, Sam y 2 más" in Spanish. The separator and conjunction are locale keys, not
// hardcoded punctuation — translating only the trailing noun (as this used to) produces
// a half-English "Alex, Sam & 2 otros", which reads worse than leaving it all English.
// Mirrored in embed.js's own hostsLabel; keep the two in step.
func hostsLabel(hosts []hostDisplay, loc *i18n.Locale) string {
	first := func(name string) string {
		for i, r := range name {
			if r == ' ' {
				return name[:i]
			}
		}
		return name
	}
	sep, and := loc.T("list_separator"), loc.T("list_conjunction")
	n := len(hosts)
	switch n {
	case 0:
		return ""
	case 1:
		return hosts[0].Name
	case 2:
		return first(hosts[0].Name) + and + first(hosts[1].Name)
	case 3:
		return first(hosts[0].Name) + sep + first(hosts[1].Name) + and + first(hosts[2].Name)
	default:
		unit := loc.T("others")
		if n-3 == 1 {
			unit = loc.T("other")
		}
		return fmt.Sprintf("%s%s%s%s%s%s%d %s",
			first(hosts[0].Name), sep, first(hosts[1].Name), sep, first(hosts[2].Name), and, n-3, unit)
	}
}

func durationLabel(minutes int, loc *i18n.Locale) string {
	if minutes < 60 {
		return fmt.Sprintf(loc.T("duration_min"), minutes)
	}
	h := minutes / 60
	m := minutes % 60
	if m == 0 {
		if h == 1 {
			return loc.T("duration_hour_one")
		}
		return fmt.Sprintf(loc.T("duration_hours"), h)
	}
	return fmt.Sprintf(loc.T("duration_hr_min"), h, m)
}

// noticeLabel renders an event type's minimum notice as a translated duration ("4
// hours"), or "" when there is no such policy and so nothing to explain.
//
// It reuses durationLabel rather than introducing notice-specific plural keys: the
// booking surfaces already label durations that way, and a second set of plural forms in
// every locale would be more strings to keep in step for no gain.
func noticeLabel(minNoticeMinutes int, loc *i18n.Locale) string {
	if minNoticeMinutes <= 0 {
		return ""
	}
	return durationLabel(minNoticeMinutes, loc)
}

// soleHostName returns the host's name when the event type has exactly one, else "".
// See bookPageData.SoleHostName for why a group deliberately yields nothing.
func soleHostName(hosts []hostDisplay) string {
	if len(hosts) != 1 {
		return ""
	}
	return hosts[0].Name
}

var mdRenderer = goldmark.New(
	goldmark.WithExtensions(extension.Strikethrough),
	goldmark.WithRendererOptions(html.WithHardWraps()),
)

func renderMarkdown(src string) template.HTML {
	if src == "" {
		return ""
	}
	var buf bytes.Buffer
	if err := mdRenderer.Convert([]byte(src), &buf); err != nil {
		return template.HTML(template.HTMLEscapeString(src)) // #nosec G203 -- explicitly HTML-escaped before wrapping; this is the fallback path when goldmark itself fails
	}
	return template.HTML(buf.String()) // #nosec G203 -- goldmark renders raw HTML tags in the source as text (html.WithUnsafe() is not set), so the output is already safe; src is also operator-authored content (event description / custom message), not arbitrary visitor input
}

// formatPrice renders an amount in minor units for display, using a symbol for common
// currencies and falling back to "AMOUNT CODE". Returns "" for free (cents <= 0).
func formatPrice(cents int, currency string) string {
	if cents <= 0 {
		return ""
	}
	amount := float64(cents) / 100
	switch strings.ToLower(currency) {
	case "usd":
		return fmt.Sprintf("$%.2f", amount)
	case "eur":
		return fmt.Sprintf("€%.2f", amount)
	case "gbp":
		return fmt.Sprintf("£%.2f", amount)
	case "aud":
		return fmt.Sprintf("A$%.2f", amount)
	case "cad":
		return fmt.Sprintf("C$%.2f", amount)
	case "nzd":
		return fmt.Sprintf("NZ$%.2f", amount)
	default:
		return fmt.Sprintf("%.2f %s", amount, strings.ToUpper(currency))
	}
}

// locationLabel formats a location type for display. Product names (Zoom, Google Meet,
// Microsoft Teams) are brand names and stay untranslated, same as elsewhere.
func locationLabel(locType, locValue string, loc *i18n.Locale) string {
	switch locType {
	case "zoom":
		return "Zoom"
	case "google_meet":
		return "Google Meet"
	case "teams":
		return "Microsoft Teams"
	case "livekit":
		return loc.T("location_video_meeting")
	case "phone":
		return loc.T("location_phone")
	case phoneOutboundLocation:
		return loc.T("location_phone_outbound")
	case "in_person":
		if locValue != "" {
			return locValue
		}
		return loc.T("location_in_person")
	case "custom_video":
		return loc.T("location_video_call")
	default:
		return loc.T("location_video_call")
	}
}

// assistantGreeting resolves the conversational assistant's opening line: the
// event type's admin-authored override (msgGreeting) if set, verbatim and
// untranslated like the other Msg* custom notes — otherwise the locale-keyed
// default, translated per the resolved visitor locale.
func assistantGreeting(msgGreeting sql.NullString, loc *i18n.Locale) string {
	if msgGreeting.Valid && msgGreeting.String != "" {
		return msgGreeting.String
	}
	return loc.T("assistant_greeting")
}

// PublicEventType handles GET /v1/event-types/{slug}/public — the public display
// info a booking client (e.g. the embeddable widget) needs before rendering the
// form: name, duration, location label, host faces, and brand. No PII, no auth;
// only active + public event types. Slots, intake questions, and booking creation
// are separate public endpoints the client calls next.
func (h *Handler) PublicEventType(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var (
		etID, name, description, locType, locValue string
		hostName, avatarURL, routingMode, currency string
		durMins, maxDays, minNotice, priceCents    int
		msgGreeting                                sql.NullString
		allowPhoneCall, showNext                   bool
		accentColor                                string
		redirectRaw                                string
		redirectWithID                             bool
	)
	err := h.db.QueryRowContext(r.Context(), `
		SELECT et.id, et.name, COALESCE(et.description, ''),
		       et.duration_minutes, et.location_type, COALESCE(et.location_value, ''),
		       et.max_future_days, et.min_notice_minutes, et.routing_mode, u.name, COALESCE(u.avatar_url, ''),
		       et.price_cents, et.currency, et.msg_greeting, et.allow_phone_call, u.booking_accent, et.show_next_available,
		       COALESCE(et.redirect_url, ''), et.redirect_with_booking_id
		FROM event_types et
		JOIN users u ON u.id = et.user_id
		WHERE et.slug = ? AND et.is_active = 1 AND et.visibility IN ('public', 'unlisted')`,
		slug).Scan(&etID, &name, &description, &durMins, &locType, &locValue, &maxDays, &minNotice, &routingMode, &hostName, &avatarURL, &priceCents, &currency, &msgGreeting, &allowPhoneCall, &accentColor, &showNext,
		&redirectRaw, &redirectWithID)
	if errors.Is(err, sql.ErrNoRows) {
		h.writeError(w, http.StatusNotFound, "event type not found")
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "public event type: db query", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	accentColor = accentOrDefault(accentColor)
	redirectURL := h.servedRedirectURL(r, slug, redirectRaw)

	hosts := h.displayHosts(r.Context(), etID, routingMode)
	if len(hosts) == 0 {
		hosts = []hostDisplay{{Name: hostName, AvatarURL: avatarURL}}
	}
	// Absolutise relative asset paths so they resolve from a remote embedding page.
	abs := func(p string) string {
		if p != "" && strings.HasPrefix(p, "/") {
			return h.publicURL() + p
		}
		return p
	}
	type pubHost struct {
		Name      string `json:"name"`
		AvatarURL string `json:"avatar_url,omitempty"`
	}
	outHosts := make([]pubHost, 0, len(hosts))
	for _, hd := range hosts {
		outHosts = append(outHosts, pubHost{Name: hd.Name, AvatarURL: abs(hd.AvatarURL)})
	}

	brand := h.loadBranding(r.Context())
	// The embed widget (a separate JS runtime on a third-party site, not server-rendered
	// like book.html/manage.html) resolves its own locale client-side (navigator.language,
	// or an explicit lang="" attribute on <calnode-booking>) and sends it as ?lang= here.
	// Returning the whole string table once, on this call, lets the widget cache it and
	// avoid a second fetch. The body varies by Accept-Language/Cookie, and this route is
	// CORS-wrapped (public embed use) — Add (not Set) so we don't clobber the "Vary: Origin"
	// PublicCORS already adds when EmbedAllowedOrigins is configured; without our own Vary, a
	// forced-TTL reverse proxy/CDN rule (Cloudflare "Cache Everything", etc. — see DEPLOY.md)
	// could serve one visitor's language to everyone despite the absent Cache-Control.
	w.Header().Add("Vary", "Accept-Language, Cookie")
	loc := h.resolveLocaleWithFallback(r, brand.FallbackLocale)
	i18nJSON, err := loc.JSON()
	if err != nil {
		h.logger.ErrorContext(r.Context(), "public event type: marshal i18n strings", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{
		"slug":             slug,
		"name":             name,
		"description":      description,
		"duration_minutes": durMins,
		// duration_label is the translated, human form ("30 min", "1 hour", "1 hora") —
		// the same server-computed label book.html/manage.html render, so the widget
		// doesn't have to rebuild it from duration_minutes (it used to hardcode " min",
		// which both skipped translation and disagreed with the pages for >= 60 min).
		// duration_minutes stays for clients that want the raw number.
		"duration_label":            durationLabel(durMins, loc),
		"location_type":             locType,
		"allow_phone_call":          allowPhoneCall && offersPhoneChoice(locType),
		"phone_required":            locType == phoneOutboundLocation,
		"booking_accent":            accentColor,
		"booking_accent_foreground": accentForeground(accentColor),
		"location_label":            locationLabel(locType, locValue, loc),
		"max_future_days":           maxDays,
		"show_next_available":       showNext,
		// min_notice_label is the translated minimum-notice duration ("4 hours"), empty
		// when the event type sets none. The widget needs it here because the /slots call
		// it makes later carries no language of its own, and min_notice_minutes alone
		// would leave it rebuilding a plural-aware label the server already has (#20).
		"min_notice_minutes": minNotice,
		"min_notice_label":   noticeLabel(minNotice, loc),
		// The assistant cannot collect the attendee's number, so it is off for "we'll call
		// you" event types rather than offered and then refused at the last step.
		"assistant_enabled":  h.getLLM() != nil && locType != phoneOutboundLocation,
		"assistant_greeting": assistantGreeting(msgGreeting, loc),
		"price_cents":        priceCents,
		"currency":           currency,
		// Post-booking redirect (#268). The widget never navigates the host page with it:
		// it offers a "Continue" that opens it in a new tab.
		"redirect_url":             redirectURL,
		"redirect_with_booking_id": redirectWithID && redirectURL != "",
		"hosts":                    outHosts,
		"business_name":            brand.BusinessName,
		"hide_powered_by":          brand.HidePoweredBy,
		"logo_url":                 abs(brand.LogoURL),
		"banner_url":               abs(brand.BannerURL),
		"locale":                   loc.Code,
		"i18n":                     json.RawMessage(i18nJSON),
	})
}

// BookPage renders the public booking page for a given event type slug.
func (h *Handler) BookPage(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")

	var (
		etID           string
		name           string
		description    string
		durMins        int
		locType        string
		locValue       string
		maxDays        int
		minNotice      int
		hostName       string
		avatarURL      string
		routingMode    string
		priceCents     int
		currency       string
		msgGreeting    sql.NullString
		allowPhoneCall bool
		accentColor    string
		redirectRaw    string
		redirectWithID bool
		showNext       bool
	)
	err := h.db.QueryRowContext(r.Context(), `
		SELECT et.id, et.name, COALESCE(et.description, ''),
		       et.duration_minutes, et.location_type, COALESCE(et.location_value, ''),
		       et.max_future_days, et.min_notice_minutes, et.routing_mode, u.name, COALESCE(u.avatar_url, ''),
		       et.price_cents, et.currency, et.msg_greeting, et.allow_phone_call, u.booking_accent, et.show_next_available,
		       COALESCE(et.redirect_url, ''), et.redirect_with_booking_id
		FROM event_types et
		JOIN users u ON u.id = et.user_id
		WHERE et.slug = ? AND et.is_active = 1 AND et.visibility IN ('public', 'unlisted')`,
		slug).Scan(&etID, &name, &description, &durMins, &locType, &locValue, &maxDays, &minNotice, &routingMode, &hostName, &avatarURL, &priceCents, &currency, &msgGreeting, &allowPhoneCall, &accentColor, &showNext,
		&redirectRaw, &redirectWithID)

	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Page not found", http.StatusNotFound)
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "book page: db query", "error", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	accentColor = accentOrDefault(accentColor)

	// Load active intake questions.
	var questions []bookQuestion
	qRows, qErr := h.db.QueryContext(r.Context(), `
		SELECT id, label, type, COALESCE(options, '[]'), required, COALESCE(default_country_code, '')
		FROM event_type_questions
		WHERE event_type_id = ?
		ORDER BY position`, etID)
	if qErr == nil {
		defer qRows.Close()
		for qRows.Next() {
			var q bookQuestion
			var optJSON string
			var req int
			if err := qRows.Scan(&q.ID, &q.Label, &q.QType, &optJSON, &req, &q.DefaultCountryCode); err != nil {
				h.logger.ErrorContext(r.Context(), "book page: scan question", "error", err)
				continue
			}
			q.Required = req != 0
			if err := json.Unmarshal([]byte(optJSON), &q.Options); err != nil || q.Options == nil {
				q.Options = []string{}
			}
			questions = append(questions, q)
		}
		if err := qRows.Err(); err != nil {
			h.logger.ErrorContext(r.Context(), "book page: questions query", "error", err)
		}
	}

	// Resolve the host face(s) by routing mode; fall back to the event-type owner
	// if no hosts are configured (shouldn't happen post-backfill).
	hosts := h.displayHosts(r.Context(), etID, routingMode)
	if len(hosts) == 0 {
		hosts = []hostDisplay{{Name: hostName, Initial: firstRune(hostName), AvatarURL: avatarURL}}
	}
	for i := range hosts {
		hosts[i].Z = (len(hosts) - i) * 10
	}
	track := h.loadTrackingSettings(r.Context())
	brand := h.loadBranding(r.Context())
	dlFields, _ := json.Marshal(track.DataLayerFields)
	qmap := make(map[string]string, len(questions))
	for _, q := range questions {
		qmap[q.ID] = q.Label
	}
	qjson, _ := json.Marshal(qmap)

	loc := h.resolveLocaleWithFallback(r, brand.FallbackLocale)
	i18nJSON, _ := loc.JSON()

	redirectURL := h.servedRedirectURL(r, slug, redirectRaw)
	theme := h.pageTheme(w, r)
	data := bookPageData{
		Theme:                 theme,
		AccentFromTheme:       themeOwnsAccent(theme, accentColor),
		RedirectURL:           redirectURL,
		RedirectWithBookingID: redirectWithID && redirectURL != "",
		PhoneChoice:           allowPhoneCall && offersPhoneChoice(locType),
		PhoneRequired:         locType == phoneOutboundLocation,
		AccentColor:           accentColor,
		AccentForeground:      accentForeground(accentColor),
		Slug:                  slug,
		Name:                  name,
		Description:           renderMarkdown(description),
		DurationLabel:         durationLabel(durMins, loc),
		HostName:              hosts[0].Name,
		HostInitial:           hosts[0].Initial,
		AvatarURL:             hosts[0].AvatarURL,
		Hosts:                 capHostFaces(hosts, maxHostFaces),
		HostsMore:             hostsOverflow(hosts, maxHostFaces),
		HostsLabel:            hostsLabel(hosts, loc),
		SoleHostName:          soleHostName(hosts),
		MinNoticeLabel:        noticeLabel(minNotice, loc),
		LocationLabel:         locationLabel(locType, locValue, loc),
		PriceLabel:            formatPrice(priceCents, currency),
		Locale:                loc.Code,
		T:                     loc.T,
		I18NJSON:              template.JS(i18nJSON), // #nosec G203 -- json.Marshal output, which escapes <,>,& by default; safe for embedding in a <script> block
		PriceCents:            priceCents,
		Currency:              currency,
		MaxFutureDays:         maxDays,
		NextAvailable:         showNext,
		Questions:             questions,
		BookingLogicJS:        template.JS(bookingLogicJS), // #nosec G203 -- our own bundled JS source constant, not user input
		AssistantEnabled:      h.getLLM() != nil && locType != phoneOutboundLocation,
		AssistantDisclosure:   loc.T("assistant_disclosure"),
		AssistantGreeting:     assistantGreeting(msgGreeting, loc),
		CSSVersion:            bookingCSSVersion,

		HeadHTML:         template.HTML(track.HeadHTML), // #nosec G203 -- admin-only "code injection" feature (Settings -> Tracking); intentionally raw, documented, gated by requireAdmin on the settings endpoint
		GTMContainerID:   track.GTMContainerID,
		GA4MeasurementID: track.GA4MeasurementID,
		DataLayerEnabled: track.DataLayerEnabled,
		DataLayerFields:  template.JS(dlFields), // #nosec G203 -- json.Marshal output, which escapes <,>,& by default; safe for embedding in a <script> block
		QuestionsJSON:    template.JS(qjson),    // #nosec G203 -- json.Marshal output, which escapes <,>,& by default; safe for embedding in a <script> block

		BusinessName:  brand.BusinessName,
		LogoURL:       brand.LogoURL,
		LogoHeight:    pageLogoHeight(brand.LogoHeight),
		LogoOpacity:   opacityCSS(brand.LogoOpacity),
		BannerURL:     brand.BannerURL,
		BannerOpacity: opacityCSS(brand.BannerOpacity),
		PrivacyURL:    brand.PrivacyURL,
		TermsURL:      brand.TermsURL,
		HidePoweredBy: brand.HidePoweredBy,
		DemoMode:      h.demoMode,
	}

	h.persistLangOverride(w, r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", publicCSP(track))
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// The body varies by resolved locale (Accept-Language, or the calnode_lang override
	// cookie) — without this, a shared cache/CDN in front of a self-hosted instance would
	// serve the first visitor's language to everyone. See internal-docs/i18n-plan.md.
	w.Header().Set("Vary", "Accept-Language, Cookie")
	if err := bookTmpl.Execute(w, data); err != nil {
		h.logger.ErrorContext(r.Context(), "book page: template", "error", err)
	}
}
