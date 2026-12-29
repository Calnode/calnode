package handler

import (
	"encoding/hex"

	"github.com/calnode/calnode/internal/caldav"
	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/calendar/microsoft"
	"github.com/calnode/calnode/internal/gcal"
	"github.com/calnode/calnode/internal/zoom"
)

// OAuthEnv holds the Google and Microsoft app credentials set through environment
// variables. Credentials saved in Settings take precedence over them.
type OAuthEnv struct {
	GoogleClientID, GoogleClientSecret                        string
	MicrosoftClientID, MicrosoftClientSecret, MicrosoftTenant string

	CookieSecure bool // BASE_URL is https
}

// SetOAuthEnv stores the environment's credentials for ReloadCalendarProviders.
func (h *Handler) SetOAuthEnv(env OAuthEnv) { h.oauthEnv = env }

// ReloadCalendarProviders builds the calendar service and the Google and Microsoft sign-in
// from the current settings. It is the only place that decides which providers exist: boot
// and the Google, Microsoft and Zoom settings pages all call it, so that saving one
// provider's credentials cannot drop the others. Call it after SetZoom.
func (h *Handler) ReloadCalendarProviders() {
	env := h.oauthEnv
	encKeyHex := hex.EncodeToString(h.encKey[:])
	calRedirect := h.baseURL + "/v1/calendar/callback"
	svc := calendar.NewService(h.db)

	if stored, err := LoadGoogleSettingsFromDB(h.db, h.encKey); err != nil {
		h.logger.Warn("google settings: could not load from database", "error", err)
	} else if stored != nil {
		env.GoogleClientID, env.GoogleClientSecret = stored.ClientID, stored.ClientSecret
	}
	if env.GoogleClientID != "" && env.GoogleClientSecret != "" {
		h.SetGoogleAuth(env.GoogleClientID, env.GoogleClientSecret, h.baseURL+"/v1/auth/callback", env.CookieSecure)
		if gc, err := gcal.New(h.db, env.GoogleClientID, env.GoogleClientSecret, calRedirect, encKeyHex); err != nil {
			h.logger.Error("gcal: init failed", "error", err)
		} else {
			svc.Register(gc)
		}
	} else {
		h.authMu.Lock()
		h.googleAuth = nil
		h.authMu.Unlock()
	}

	if stored, err := LoadMicrosoftSettingsFromDB(h.db, h.encKey); err != nil {
		h.logger.Warn("microsoft settings: could not load from database", "error", err)
	} else if stored != nil {
		env.MicrosoftClientID, env.MicrosoftClientSecret, env.MicrosoftTenant = stored.ClientID, stored.ClientSecret, stored.Tenant
	}
	if env.MicrosoftClientID != "" && env.MicrosoftClientSecret != "" {
		h.SetMicrosoftAuth(env.MicrosoftClientID, env.MicrosoftClientSecret, env.MicrosoftTenant, h.baseURL+"/v1/auth/microsoft/callback", env.CookieSecure)
		if mc, err := microsoft.New(h.db, env.MicrosoftClientID, env.MicrosoftClientSecret, env.MicrosoftTenant, calRedirect, encKeyHex); err != nil {
			h.logger.Error("microsoft: init failed", "error", err)
		} else {
			svc.Register(mc)
		}
	} else {
		h.authMu.Lock()
		h.microsoftAuth = nil
		h.authMu.Unlock()
	}

	if zc := h.getZoom(); zc != nil {
		svc.Register(zoom.NewCalendar(zc))
	}

	// CalDAV needs no instance-level app: each host connects their own server with an app
	// password, so it is always available. Last, so it is never the OAuth-callback primary
	// while another provider is configured.
	if cd, err := caldav.New(h.db, encKeyHex); err != nil {
		h.logger.Error("caldav: init failed", "error", err)
	} else {
		svc.Register(cd)
	}

	h.SetCalendar(svc)
	h.logger.Info("calendar providers configured", "providers", svc.ProviderNames())
}
