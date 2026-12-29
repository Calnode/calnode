package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/calnode/calnode/internal/zoom"
)

// ConnectZoom handles GET /v1/zoom/connect (auth required). Redirects the host to Zoom's
// OAuth consent page so they can connect their own Zoom account.
func (h *Handler) ConnectZoom(w http.ResponseWriter, r *http.Request) {
	if h.demoMode {
		h.writeError(w, http.StatusServiceUnavailable, "not available in the demo")
		return
	}
	zc := h.getZoom()
	if zc == nil {
		h.writeError(w, http.StatusNotImplemented, "Zoom integration not configured")
		return
	}
	user, _ := userFromContext(r.Context())
	state, err := zc.EncryptState(user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "zoom connect: encrypt state", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	http.Redirect(w, r, zc.AuthURL(state), http.StatusFound)
}

// ZoomCallback handles GET /v1/zoom/callback (public — browser redirect from Zoom).
// Validates the encrypted state, exchanges the code, and persists the host's tokens, plus
// their Zoom Calendar when that is what they were connecting.
func (h *Handler) ZoomCallback(w http.ResponseWriter, r *http.Request) {
	zc := h.getZoom()
	if zc == nil {
		h.writeError(w, http.StatusNotImplemented, "Zoom integration not configured")
		return
	}
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		h.writeError(w, http.StatusBadRequest, "OAuth error: "+errParam)
		return
	}
	// Zoom Calendar shares this redirect URL; ConnectCalendar marks its state with the provider.
	raw, err := zc.DecryptState(r.URL.Query().Get("state"))
	userID, forCalendar := strings.CutPrefix(raw, zoom.CalendarProvider+stateSep)
	if err != nil || userID == "" {
		h.writeError(w, http.StatusBadRequest, "invalid or missing state")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		h.writeError(w, http.StatusBadRequest, "missing code")
		return
	}
	cal := zoom.NewCalendar(zc)
	hasCalendar, err := cal.Connected(r.Context(), userID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "zoom callback: load calendar", "error", err, "user_id", userID)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// A reconnect for meeting links may be a different Zoom account, and the calendar uses the
	// same tokens, so refresh it too.
	if forCalendar || hasCalendar {
		err = cal.Exchange(r.Context(), userID, code, "")
	} else {
		err = zc.Exchange(r.Context(), userID, code)
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "zoom callback: exchange", "error", err, "user_id", userID)
		if errors.Is(err, zoom.ErrNoCalendarAccess) {
			h.writeError(w, http.StatusBadRequest, "Zoom is connected for meeting links, but its calendar could not be read: add the calendar scopes to the Zoom app (Settings → Zoom lists them), check that this account uses Zoom Calendar, then connect again")
			return
		}
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	done := "zoom=connected"
	if forCalendar {
		done = "connected=true"
	}
	http.Redirect(w, r, h.baseURL+"/admin/calendar?"+done, http.StatusFound)
}

// ZoomStatus handles GET /v1/zoom/status (auth required) — whether Zoom is configured for
// the instance and whether the current host has connected their account.
func (h *Handler) ZoomStatus(w http.ResponseWriter, r *http.Request) {
	zc := h.getZoom()
	if zc == nil {
		h.writeJSON(w, http.StatusOK, map[string]any{"configured": false, "connected": false})
		return
	}
	user, _ := userFromContext(r.Context())
	connected, err := zc.Connected(r.Context(), user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "zoom status", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{"configured": true, "connected": connected})
}

// DisconnectZoom handles DELETE /v1/zoom (auth required). It also disconnects Zoom Calendar,
// which cannot work without these tokens and would otherwise fail every availability check.
func (h *Handler) DisconnectZoom(w http.ResponseWriter, r *http.Request) {
	zc := h.getZoom()
	if zc == nil {
		h.writeError(w, http.StatusNotImplemented, "Zoom integration not configured")
		return
	}
	user, _ := userFromContext(r.Context())
	if svc := h.getCal(); svc != nil {
		conns, err := svc.Connections(r.Context(), user.ID)
		for _, c := range conns {
			if err == nil && c.Provider == zoom.CalendarProvider {
				err = svc.DisconnectOne(r.Context(), user.ID, c.Provider, c.AccountEmail)
			}
		}
		if err != nil {
			h.logger.ErrorContext(r.Context(), "zoom disconnect: calendar", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if err := zc.Disconnect(r.Context(), user.ID); err != nil {
		h.logger.ErrorContext(r.Context(), "zoom disconnect", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
