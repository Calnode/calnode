package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/calnode/calnode/internal/caldav"
	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/calendar/microsoft"
)

// stateSep separates the provider name from the userID inside the (encrypted)
// OAuth state, so the shared callback can route to the right provider.
const stateSep = "\x1f"

// ConnectCalendar handles GET /v1/calendar/connect (auth required).
// Redirects the browser to the chosen provider's OAuth consent page.
// Optional ?provider=<name> selects a provider; defaults to the primary.
func (h *Handler) ConnectCalendar(w http.ResponseWriter, r *http.Request) {
	if h.demoMode {
		h.writeError(w, http.StatusServiceUnavailable, "not available in the demo")
		return
	}
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeError(w, http.StatusNotImplemented, "Calendar integration not configured")
		return
	}
	p := svc.Primary()
	if name := r.URL.Query().Get("provider"); name != "" {
		if pr := svc.Provider(name); pr != nil {
			p = pr
		} else {
			h.writeError(w, http.StatusBadRequest, "unknown calendar provider")
			return
		}
	}
	user, _ := userFromContext(r.Context())
	// Encode the provider in the state so the shared callback routes correctly.
	state, err := p.EncryptState(p.Name() + stateSep + user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "calendar connect: encrypt state", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	http.Redirect(w, r, p.AuthURL(state), http.StatusFound) // #nosec G710 -- AuthURL is the provider's own fixed OAuth authorize endpoint (oauth2.Config.AuthCodeURL); only our own encrypted state is appended, no attacker-controlled destination
}

// CalendarCallback handles GET /v1/calendar/callback (public — browser redirect from the provider).
// Validates the encrypted state, exchanges the auth code, and persists tokens.
//
// The provider is encoded in the state. Zoom Calendar returns to ZoomCallback instead, the
// redirect URL its app already has.
func (h *Handler) CalendarCallback(w http.ResponseWriter, r *http.Request) {
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeError(w, http.StatusNotImplemented, "Calendar integration not configured")
		return
	}

	if errParam := r.URL.Query().Get("error"); errParam != "" {
		h.writeError(w, http.StatusBadRequest, "OAuth error: "+errParam)
		return
	}

	// All providers share the encryption key, so any provider's DecryptState
	// recovers the state; we then resolve the provider it encodes.
	raw, err := svc.Primary().DecryptState(r.URL.Query().Get("state"))
	if err != nil || raw == "" {
		h.writeError(w, http.StatusBadRequest, "invalid or missing state")
		return
	}
	p := svc.Primary()
	userID := raw
	if i := strings.Index(raw, stateSep); i >= 0 {
		if pr := svc.Provider(raw[:i]); pr != nil {
			p = pr
		}
		userID = raw[i+1:]
	}
	if userID == "" {
		h.writeError(w, http.StatusBadRequest, "invalid or missing state")
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		h.writeError(w, http.StatusBadRequest, "missing code")
		return
	}

	if err := p.Exchange(r.Context(), userID, code, "primary"); err != nil {
		h.logger.ErrorContext(r.Context(), "calendar callback: exchange", "error", err, "user_id", userID)
		if errors.Is(err, microsoft.ErrNoAccountIdentity) {
			h.writeError(w, http.StatusBadRequest, "Microsoft did not identify the account: add the profile and email scopes (or the ID-token email optional claim) in the Entra app registration, then connect again")
			return
		}
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Multi-calendar: connecting is additive. The first connection becomes the destination
	// (handled in the provider's saveToken); subsequent ones are conflict-check only.

	http.Redirect(w, r, h.baseURL+"/admin/calendar?connected=true", http.StatusFound)
}

// ConnectCalDAV handles POST /v1/calendar/caldav/connect (auth required). CalDAV is
// credential-based (no OAuth redirect): the host supplies a server (a preset like "icloud"/
// "fastmail" or a full server URL for Nextcloud/custom), their username, and an app-specific
// password. We discover their calendar, validate the credentials, and store the connection.
// Body: {"preset": "...", "server_url": "...", "username": "...", "app_password": "..."}.
func (h *Handler) ConnectCalDAV(w http.ResponseWriter, r *http.Request) {
	if h.demoMode {
		h.writeError(w, http.StatusServiceUnavailable, "not available in the demo")
		return
	}
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeError(w, http.StatusNotImplemented, "Calendar integration not configured")
		return
	}
	cc, ok := svc.Provider("caldav").(*caldav.Client)
	if !ok || cc == nil {
		h.writeError(w, http.StatusNotImplemented, "CalDAV is not available")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var req struct {
		Preset    string `json:"preset"`
		ServerURL string `json:"server_url"`
		Username  string `json:"username"`
		Password  string `json:"app_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	server := strings.TrimSpace(req.ServerURL)
	if server == "" {
		if p, okp := caldav.Presets[strings.ToLower(strings.TrimSpace(req.Preset))]; okp {
			server = p
			if strings.EqualFold(strings.TrimSpace(req.Preset), "yahoo") {
				// Yahoo shows its app passwords in groups of four and rejects the spaces.
				req.Password = strings.ReplaceAll(req.Password, " ", "")
			}
		}
	}
	if server == "" {
		h.writeError(w, http.StatusBadRequest, "choose a provider or enter a server URL")
		return
	}
	// SSRF guard: a self-hosted CalDAV server on the operator's own private network (or
	// localhost) is a legitimate destination, so this only blocks the cloud-metadata
	// range — see validateBYOServerURL (shared with the BYO-LLM and LiveKit URL checks).
	// The caldav.Client's own http.Client re-validates at dial time
	// (internal/caldav/caldav.go); dial-time transport is the real enforcement, and a
	// save-time DNS failure returns nil rather than an error, so an unreachable host
	// surfaces below as a generic connect failure, not a DNS-specific one.
	if err := validateBYOServerURL(r.Context(), server, "server URL", "http", "https"); err != nil {
		h.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	user, _ := userFromContext(r.Context())
	email, _, err := cc.Connect(r.Context(), user.ID, server, req.Username, req.Password)
	if err != nil {
		// Deliberately generic: connection-refused vs timeout vs TLS vs auth failure
		// are distinguishable, and verbatim errors would turn this self-service form
		// into a LAN scan oracle for any authenticated member (#104). Detail is logged.
		h.logger.ErrorContext(r.Context(), "caldav connect failed", "error", err, "user_id", user.ID)
		h.writeError(w, http.StatusBadRequest, "could not connect: check the server URL, username and app password")
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{"connected": true, "account_email": email})
}

// unconfiguredProviders reports which OAuth calendar providers Calnode supports but this
// instance hasn't registered — so the admin UI can show "not set up yet" rather than
// silently omitting them. svc may be nil (calendar entirely unconfigured), in which case
// every OAuth provider is unconfigured. CalDAV needs no instance-level credentials (each
// host supplies their own at connect-time), so it's never listed here.
func unconfiguredProviders(svc *calendar.Service) []string {
	var out []string
	if svc == nil || svc.Provider("google") == nil {
		out = append(out, "google")
	}
	if svc == nil || svc.Provider("microsoft") == nil {
		out = append(out, "microsoft")
	}
	if svc == nil || svc.Provider("zoom") == nil {
		out = append(out, "zoom")
	}
	return out
}

// CalendarStatus handles GET /v1/calendar/status (auth required). Returns the user's full
// list of connected calendars (many may be checked for conflicts; exactly one is the
// destination), which providers are available to connect, and which supported providers
// this instance hasn't been configured with credentials for yet.
func (h *Handler) CalendarStatus(w http.ResponseWriter, r *http.Request) {
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeJSON(w, http.StatusOK, map[string]any{
			"connected": false, "configured": false, "connections": []any{},
			"unconfigured_providers": unconfiguredProviders(svc),
		})
		return
	}
	user, _ := userFromContext(r.Context())
	conns, err := svc.Connections(r.Context(), user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "calendar status", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if conns == nil {
		conns = []calendar.Connection{}
	}
	// Back-compat fields: `connected` + `provider` reflect the destination connection.
	var destProvider string
	for _, c := range conns {
		if c.IsDestination {
			destProvider = c.Provider
		}
	}
	resp := map[string]any{
		"connected":              len(conns) > 0,
		"configured":             true,
		"providers":              svc.ProviderNames(),
		"connections":            conns,
		"unconfigured_providers": unconfiguredProviders(svc),
	}
	if destProvider != "" {
		resp["provider"] = destProvider
	}
	h.writeJSON(w, http.StatusOK, resp)
}

// SetCalendarDestination handles POST /v1/calendar/connections/{id}/destination (auth) —
// choose which connected calendar bookings are written to.
func (h *Handler) SetCalendarDestination(w http.ResponseWriter, r *http.Request) {
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeError(w, http.StatusNotImplemented, "Calendar integration not configured")
		return
	}
	user, _ := userFromContext(r.Context())
	// Account identity, not the {id} path value: that id is recreated on every token
	// refresh, and opening the calendar picker can trigger one, so a page loaded moments
	// earlier holds a dead id. The {id} stays in the route for URL shape only.
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var destReq struct {
		Provider string `json:"provider"`
		Account  string `json:"account_email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&destReq); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if destReq.Provider == "" {
		h.writeError(w, http.StatusBadRequest, "provider is required")
		return
	}
	if err := svc.SetDestination(r.Context(), user.ID, destReq.Provider, destReq.Account); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			h.writeError(w, http.StatusNotFound, "calendar connection not found")
			return
		}
		h.logger.ErrorContext(r.Context(), "calendar set destination", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DisconnectCalendarConnection handles DELETE /v1/calendar/connections/{id} (auth) —
// disconnect one calendar; promotes another to destination if this was it.
func (h *Handler) DisconnectCalendarConnection(w http.ResponseWriter, r *http.Request) {
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeError(w, http.StatusNotImplemented, "Calendar integration not configured")
		return
	}
	user, _ := userFromContext(r.Context())
	// Account identity, not the volatile {id} - same reason as SetCalendarDestination.
	provider := r.URL.Query().Get("provider")
	if provider == "" {
		h.writeError(w, http.StatusBadRequest, "provider is required")
		return
	}
	if err := svc.DisconnectOne(r.Context(), user.ID, provider, r.URL.Query().Get("account")); err != nil {
		h.logger.ErrorContext(r.Context(), "calendar disconnect one", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DisconnectCalendar handles DELETE /v1/calendar (auth required) — disconnects ALL of the
// user's calendars (kept for convenience / "remove everything").
func (h *Handler) DisconnectCalendar(w http.ResponseWriter, r *http.Request) {
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeError(w, http.StatusNotImplemented, "Calendar integration not configured")
		return
	}
	user, _ := userFromContext(r.Context())
	if err := svc.Disconnect(r.Context(), user.ID); err != nil {
		h.logger.ErrorContext(r.Context(), "calendar disconnect", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetConnectionCalendars handles GET /v1/calendar/connections/{id}/calendars (auth) —
// lists the account's calendars, each with the user's saved conflict/destination choice.
func (h *Handler) GetConnectionCalendars(w http.ResponseWriter, r *http.Request) {
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeError(w, http.StatusNotImplemented, "Calendar integration not configured")
		return
	}
	user, _ := userFromContext(r.Context())
	// Keyed on account identity, not the {id} path value: a calendar_connections.id is
	// volatile (recreated on token refresh, which listing calendars can itself trigger).
	provider := r.URL.Query().Get("provider")
	account := r.URL.Query().Get("account")
	if provider == "" {
		h.writeError(w, http.StatusBadRequest, "provider is required")
		return
	}
	cals, err := svc.AccountCalendars(r.Context(), user.ID, provider, account)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			h.writeError(w, http.StatusNotFound, "calendar connection not found")
			return
		}
		if calendar.IsReauthErr(err) {
			// The stored OAuth grant is dead (revoked/expired/security interrupt) — this is a
			// reconnect, not an outage. 409 so the UI can flag the account distinctly.
			h.writeError(w, http.StatusConflict, "This calendar needs reconnecting — disconnect it and connect again.")
			return
		}
		h.logger.ErrorContext(r.Context(), "list connection calendars", "error", err)
		h.writeError(w, http.StatusBadGateway, "could not reach the calendar provider")
		return
	}
	if cals == nil {
		cals = []calendar.CalendarSelection{}
	}
	h.writeJSON(w, http.StatusOK, map[string]any{"calendars": cals})
}

// PutConnectionCalendars handles PUT /v1/calendar/connections/{id}/calendars (auth) —
// saves which of the account's calendars count for conflicts and which is the write target.
func (h *Handler) PutConnectionCalendars(w http.ResponseWriter, r *http.Request) {
	svc := h.getCal()
	if svc == nil || !svc.Any() {
		h.writeError(w, http.StatusNotImplemented, "Calendar integration not configured")
		return
	}
	user, _ := userFromContext(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req struct {
		Provider  string                       `json:"provider"`
		Account   string                       `json:"account_email"`
		Calendars []calendar.CalendarSelection `json:"calendars"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.Provider == "" {
		h.writeError(w, http.StatusBadRequest, "provider is required")
		return
	}
	// Account identity, not the volatile {id} path value (see GetConnectionCalendars).
	if err := svc.SetAccountCalendars(r.Context(), user.ID, req.Provider, req.Account, req.Calendars); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			h.writeError(w, http.StatusNotFound, "calendar connection not found")
			return
		}
		h.logger.ErrorContext(r.Context(), "set connection calendars", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
