package server

import (
	"context"
	"database/sql"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/calnode/calnode/frontend"
	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/caldav"
	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/calendar/microsoft"
	"github.com/calnode/calnode/internal/config"
	"github.com/calnode/calnode/internal/demo"
	"github.com/calnode/calnode/internal/gcal"
	"github.com/calnode/calnode/internal/handler"
	"github.com/calnode/calnode/internal/livekit"
	"github.com/calnode/calnode/internal/llm"
	"github.com/calnode/calnode/internal/mailer"
	"github.com/calnode/calnode/internal/secret"

	"github.com/calnode/calnode/internal/payments"
	"github.com/calnode/calnode/internal/webhook"
	"github.com/calnode/calnode/internal/worker"
	"github.com/calnode/calnode/internal/zoom"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// New builds the HTTP mux and starts background services. It returns the
// handler and a drain function that blocks until the background worker has
// finished its current poll cycle — call drain before httpServer.Shutdown.
// BuildHandler constructs the fully-wired Handler — mailer, webhook worker, calendar
// providers, OAuth — without registering HTTP routes or starting an HTTP server. New
// uses it to back the HTTP server; the `calnode mcp` subcommand uses it to serve the
// MCP server over stdio. The returned drain func blocks until the background worker
// has finished its current poll cycle.
// newMCPStreamableHandler builds the Streamable HTTP transport for POST /mcp.
//
// Stateless is deliberate, not a default that slipped through. The go-sdk only
// advertises and serves protocol 2026-07-28 (SEP-2575's server/discover flow) on a
// stateless transport: StreamableServerTransport.SupportsProtocolVersion filters
// every version >= 2026-07-28 out of a stateful one, so /mcp answered discovery
// with a list ending at 2025-11-25. ChatGPT's connector flow asks for 2026-07-28
// and does not fall back to an older version, so its action discovery failed
// (#170). Clients that negotiate down (MCP Inspector, MiniMax, plain SDK clients)
// were unaffected — which is why this went unnoticed.
//
// Calnode holds no MCP session state: each request is authenticated on its own by
// RequireBearerToken + MCPCallerMiddleware, and no tool sends server->client
// requests or notifications. The trade-off is that GET and DELETE /mcp answer 405,
// since there is no session to stream or terminate.
func newMCPStreamableHandler(srv *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true},
	)
}

// envEntry pairs one environment-sourced setting with the value the database
// resolved for the same thing. Only the name is ever surfaced — never a value.
type envEntry struct {
	name string
	env  string
	db   string
}

// shadowedEnv returns the names of environment variables that are set but overridden
// by stored settings, so boot can say so instead of ignoring them silently (#238).
// A variable that agrees with the database, or is unset, is not reported: only a real
// divergence is a surprise worth warning about. Fields whose environment default is
// non-empty (EMAIL_SMTP_PORT, EMAIL_FROM_ADDRESS) are deliberately not compared here —
// they would warn for values the operator never set.
func shadowedEnv(entries []envEntry) []string {
	var out []string
	for _, e := range entries {
		if e.env != "" && e.env != e.db {
			out = append(out, e.name)
		}
	}
	return out
}

func BuildHandler(ctx context.Context, cfg *config.Config, db *sql.DB, logger *slog.Logger) (*handler.Handler, func()) {
	h := handler.New(db, logger)
	h.SetBaseURL(cfg.BaseURL)
	h.SetPublicBaseURL(cfg.PublicBaseURL)
	// DATA_DIR, defaulting to the relative "data" every deployment has always used.
	// The fallback is repeated here because tests build a Config literal that skips
	// Load, and an empty dir would put uploads beside the binary.
	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = "data"
	}
	h.SetDataDir(dataDir)
	h.SetEncKey(cfg.EncryptionKey)
	h.SetSMTPConnectAddress(cfg.SMTPConnectHost, cfg.SMTPConnectPort)
	h.SetDemoMode(cfg.DemoMode)
	h.SetDemoResetInterval(cfg.DemoResetInterval)

	if cfg.DemoMode {
		// There's no persistent volume in demo mode, so the DB is always empty on
		// boot — this seed doubles as "first boot" and "after a container restart".
		if err := demo.Seed(ctx, db); err != nil {
			logger.Error("demo: seed failed", "error", err)
		} else {
			logger.Info("demo: seeded")
		}
		h.SetDemoNextResetAt(time.Now().Add(cfg.DemoResetInterval))
		go func() {
			ticker := time.NewTicker(cfg.DemoResetInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := demo.Reset(ctx, db); err != nil {
						logger.Error("demo: scheduled reset failed", "error", err)
					} else {
						logger.Info("demo: scheduled reset complete")
					}
					h.SetDemoNextResetAt(time.Now().Add(cfg.DemoResetInterval))
				}
			}
		}()
	}

	encKey, _ := secret.ParseKey(cfg.EncryptionKey)

	// Create the hot-swappable mailer wrapper. All sends everywhere use this
	// reference, so changing SMTP settings in the UI takes effect immediately.
	live := mailer.NewLive(&mailer.Noop{})

	// DB settings take priority over env vars — they're what the UI controls.
	dbSMTP, dbErr := handler.LoadEmailSettingsFromDB(db, encKey)
	if dbErr != nil {
		logger.Warn("mailer: could not load settings from database", "error", dbErr)
	}

	switch {
	case dbSMTP != nil:
		// BuildMailer, not NewSMTP directly, so boot and the settings-save path pick the
		// transport by the same rule. A Resend API key here means HTTPS delivery.
		m, transport := h.BuildMailer(*dbSMTP)
		live.Swap(m)
		logger.Info("mailer: configured from database",
			"transport", string(transport), "host", dbSMTP.Host, "port", dbSMTP.Port)
		// Environment SMTP settings are ignored once the database holds a configuration
		// (they seeded it on first boot). Say which ones, so a redeploy that changes an
		// env var does not fail silently (#238).
		if ignored := shadowedEnv([]envEntry{
			{"EMAIL_SMTP_HOST", cfg.SMTPHost, dbSMTP.Host},
			{"EMAIL_SMTP_USER", cfg.SMTPUser, dbSMTP.User},
		}); len(ignored) > 0 {
			logger.Warn("mailer: ignoring environment settings — the database configuration takes precedence; change it in Settings → Email, or clear the stored settings there to fall back to the environment",
				"ignored", ignored)
		}

	case cfg.SMTPHost != "":
		m, _ := h.BuildMailer(handler.SMTPConfig{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser, Pass: cfg.SMTPPass,
			TLS: cfg.SMTPTLS, StartTLS: cfg.SMTPStartTLS, From: cfg.EmailFrom, FromName: cfg.EmailFromName,
		})
		live.Swap(m)
		logger.Info("mailer: configured from environment", "host", cfg.SMTPHost, "port", cfg.SMTPPort)
		// Seed env-var settings into DB so they appear in the UI on first boot.
		seedSMTPToDB(db, cfg, encKey, logger)

	default:
		logger.Info("mailer: not configured — configure SMTP in Settings or set EMAIL_SMTP_HOST")
	}

	h.SetMailer(live, cfg.BaseURL)

	drain := func() {}
	webhookAllowed := parseWebhookAllowedCIDRs(cfg.WebhookAllowedCIDRs, logger)
	h.SetWebhookAllowedCIDRs(webhookAllowed)
	whs, err := webhook.New(db, cfg.EncryptionKey)
	if err != nil {
		logger.Error("webhook: init failed", "error", err)
	} else {
		h.SetWebhookSvc(whs)
		// Pass live so the worker picks up SMTP changes automatically.
		// Reminder emails need the booker-facing host to make branding asset paths
		// absolute — mirror handler.publicURL()'s PUBLIC_BASE_URL → BaseURL fallback.
		publicURL := cfg.PublicBaseURL
		if publicURL == "" {
			publicURL = cfg.BaseURL
		}
		wrk := worker.New(db, whs, logger, worker.WithMailer(live), worker.WithPublicURL(publicURL),
			worker.WithWebhookAllowedCIDRs(webhookAllowed))
		// Delete what a booking left behind: the event on its old host's calendar after a
		// reassignment, and the Zoom meeting after a cancellation.
		wrk.RegisterHandler(booking.EventDeleteJob, h.JobDeleteCalendarEvent)
		wrk.RegisterHandler(booking.ZoomDeleteJob, h.JobDeleteZoomMeeting)
		// Notetaker jobs live in the handler package (they need LLM/S3/encKey).
		wrk.RegisterHandler("notetaker.transcribe", h.JobNotetakerTranscribe)
		wrk.RegisterHandler("notetaker.summarize", h.JobNotetakerSummarize)
		go wrk.Run(ctx)
		drain = wrk.Wait
		logger.Info("webhook worker started")
	}

	// DB Google settings take priority over env vars.
	googleClientID := cfg.GoogleClientID
	googleClientSecret := cfg.GoogleClientSecret
	if dbGoogle, dbGoogleErr := handler.LoadGoogleSettingsFromDB(db, encKey); dbGoogleErr != nil {
		logger.Warn("google settings: could not load from database", "error", dbGoogleErr)
	} else if dbGoogle != nil {
		googleClientID = dbGoogle.ClientID
		googleClientSecret = dbGoogle.ClientSecret
		logger.Info("Google OAuth: credentials loaded from database")
		// Same silent-override trap as SMTP above (#238).
		if ignored := shadowedEnv([]envEntry{
			{"GOOGLE_CLIENT_ID", cfg.GoogleClientID, dbGoogle.ClientID},
		}); len(ignored) > 0 {
			logger.Warn("Google OAuth: ignoring environment settings — the database configuration takes precedence; change it in Settings → Google, or clear the stored settings there to fall back to the environment",
				"ignored", ignored)
		}
	}

	// Build one calendar Service and register every configured provider into it.
	calSvc := calendar.NewService(db)
	calRedirect := cfg.BaseURL + "/v1/calendar/callback"

	if googleClientID != "" {
		authRedirect := cfg.BaseURL + "/v1/auth/callback"
		h.SetGoogleAuth(googleClientID, googleClientSecret, authRedirect, cfg.CookieSecure)
		logger.Info("Google OAuth login configured", "redirect_url", authRedirect)

		gc, err := gcal.New(db, googleClientID, googleClientSecret, calRedirect, cfg.EncryptionKey)
		if err != nil {
			logger.Error("gcal: init failed", "error", err)
		} else {
			calSvc.Register(gc)
			logger.Info("Google Calendar configured", "redirect_url", calRedirect)
		}
	} else {
		logger.Info("Google OAuth not configured — add credentials in Settings or set GOOGLE_CLIENT_ID")
	}

	if cfg.MicrosoftClientID != "" && cfg.MicrosoftClientSecret != "" {
		msAuthRedirect := cfg.BaseURL + "/v1/auth/microsoft/callback"
		h.SetMicrosoftAuth(cfg.MicrosoftClientID, cfg.MicrosoftClientSecret, cfg.MicrosoftTenant, msAuthRedirect, cfg.CookieSecure)
		logger.Info("Microsoft OAuth login configured", "redirect_url", msAuthRedirect)

		mc, err := microsoft.New(db, cfg.MicrosoftClientID, cfg.MicrosoftClientSecret, cfg.MicrosoftTenant, calRedirect, cfg.EncryptionKey)
		if err != nil {
			logger.Error("microsoft: init failed", "error", err)
		} else {
			calSvc.Register(mc)
			logger.Info("Microsoft 365 calendar configured", "tenant", cfg.MicrosoftTenant)
		}
	}

	// CalDAV (Apple iCloud / Fastmail / Nextcloud / generic): unlike Google/Microsoft it
	// needs no instance-level OAuth app — each host connects their own server with an
	// app-specific password — so it's always available. Registered last so it never displaces
	// Google/Microsoft as the OAuth-callback primary.
	if cdav, err := caldav.New(db, cfg.EncryptionKey); err != nil {
		logger.Error("caldav: init failed", "error", err)
	} else {
		calSvc.Register(cdav)
		logger.Info("CalDAV calendar configured")
	}

	if calSvc.Any() {
		h.SetCalendar(calSvc)
		h.StartCalendarReconciler(ctx)
	}

	// Optional LLM layer (PRD §8.11) — off unless configured + enabled in Settings.
	if llmCfg, err := handler.LoadLLMSettingsFromDB(db, encKey); err != nil {
		logger.Warn("llm: could not load settings from database", "error", err)
	} else if llmCfg != nil && llmCfg.Enabled && llmCfg.Endpoint != "" {
		h.SetLLM(llm.New(llm.Config{Endpoint: llmCfg.Endpoint, Model: llmCfg.Model, APIKey: llmCfg.APIKey}))
		logger.Info("LLM layer enabled", "endpoint", llmCfg.Endpoint, "model", llmCfg.Model)
	} else {
		logger.Info("LLM layer not enabled — configure it in Settings → AI")
	}

	// Optional Zoom integration — each host connects their own Zoom account to
	// auto-mint meeting links. DB settings take priority over env vars.
	zoomClientID := cfg.ZoomClientID
	zoomClientSecret := cfg.ZoomClientSecret
	if dbZoom, dbZoomErr := handler.LoadZoomSettingsFromDB(db, encKey); dbZoomErr != nil {
		logger.Warn("zoom settings: could not load from database", "error", dbZoomErr)
	} else if dbZoom != nil {
		zoomClientID = dbZoom.ClientID
		zoomClientSecret = dbZoom.ClientSecret
		logger.Info("Zoom OAuth: credentials loaded from database")
	}
	if zoomClientID != "" && zoomClientSecret != "" {
		zoomRedirect := cfg.BaseURL + "/v1/zoom/callback"
		if zc, err := zoom.New(db, zoomClientID, zoomClientSecret, zoomRedirect, cfg.EncryptionKey); err != nil {
			logger.Error("zoom: init failed", "error", err)
		} else {
			h.SetZoom(zc)
			logger.Info("Zoom integration configured", "redirect_url", zoomRedirect)
		}
	} else {
		logger.Info("Zoom not configured — add credentials in Settings → Zoom")
	}

	// Optional Stripe payments — paid bookings. Off unless configured in Settings → Payments.
	if dbStripe, dbStripeErr := handler.LoadStripeSettingsFromDB(db, encKey); dbStripeErr != nil {
		logger.Warn("stripe settings: could not load from database", "error", dbStripeErr)
	} else if dbStripe != nil {
		if sc, err := payments.NewStripe(dbStripe.SecretKey, dbStripe.PublishableKey, dbStripe.WebhookSecret); err != nil {
			logger.Error("stripe: init failed", "error", err)
		} else {
			h.SetPaymentProvider(sc)
			logger.Info("Stripe payments configured", "webhook_secret_set", dbStripe.WebhookSecret != "")
		}
	} else {
		logger.Info("Stripe not configured — add credentials in Settings → Payments")
	}

	// Optional LiveKit video — built-in meeting rooms. Off unless configured in Settings → Video.
	if dbLK, dbLKErr := handler.LoadLiveKitSettingsFromDB(db, encKey); dbLKErr != nil {
		logger.Warn("livekit settings: could not load from database", "error", dbLKErr)
	} else if dbLK != nil {
		h.SetLiveKit(livekit.New(dbLK.URL, dbLK.APIKey, dbLK.APISecret, encKey))
		logger.Info("LiveKit video configured", "url", dbLK.URL)
	} else {
		logger.Info("LiveKit not configured — add a server in Settings → Video")
	}

	return h, drain
}

// New wires services via BuildHandler, then registers all HTTP routes. It returns the
// http.Handler and the worker drain func.
func New(ctx context.Context, cfg *config.Config, db *sql.DB, logger *slog.Logger) (http.Handler, func()) {
	h, drain := BuildHandler(ctx, cfg, db, logger)
	mux := http.NewServeMux()

	// Ops
	mux.HandleFunc("GET /healthz", h.Healthz)
	mux.HandleFunc("GET /readyz", h.Readyz)
	mux.HandleFunc("GET /version", h.Version)

	// Bootstrap — public, once-only
	mux.HandleFunc("POST /v1/setup", h.Setup)

	// Auth status (public — drives login page rendering).
	mux.HandleFunc("GET /v1/auth/status", h.AuthStatus)

	// First-user claim (public — only succeeds when no users exist).
	claimRL := RateLimit(5, time.Minute)
	mux.HandleFunc("POST /v1/auth/claim", claimRL(h.Claim))

	// Email + password login.
	loginRL := RateLimit(10, time.Minute)
	mux.HandleFunc("POST /v1/auth/login/email", loginRL(h.LoginEmail))
	mux.HandleFunc("POST /v1/auth/magic-link/request", loginRL(h.RequestMagicLink))
	mux.HandleFunc("GET /v1/auth/magic-link/verify", loginRL(h.VerifyMagicLink))
	mux.HandleFunc("POST /v1/auth/password/forgot", loginRL(h.RequestPasswordReset))
	mux.HandleFunc("POST /v1/auth/password/reset", loginRL(h.ResetPassword))
	// Second step of the three sign-ins above, for accounts with two-factor
	// authentication. Guesses are also capped per account (see totp.go).
	mux.HandleFunc("POST /v1/auth/totp/verify", loginRL(h.VerifyLoginTOTP))

	// OAuth login (browser sessions for admin UI).
	authRL := RateLimit(10, time.Minute)
	mux.HandleFunc("GET /v1/auth/login", authRL(h.LoginGoogle))
	mux.HandleFunc("GET /v1/auth/callback", authRL(h.CallbackGoogle))
	mux.HandleFunc("GET /v1/auth/microsoft/login", authRL(h.LoginMicrosoft))
	mux.HandleFunc("GET /v1/auth/microsoft/callback", authRL(h.CallbackMicrosoft))
	mux.HandleFunc("POST /v1/auth/logout", h.Logout)
	// Sign out everywhere. Own sessions for anyone; someone else's for an admin, which
	// is the offboarding half. Also cuts that user's MCP OAuth tokens.
	mux.HandleFunc("POST /v1/auth/sessions/revoke-all", h.RequireAuth(h.RevokeAllSessions))

	// MCP server (Model Context Protocol) — Streamable HTTP transport for remote
	// agents. One server instance reused across requests. Guarded by a bearer token:
	// an OAuth access token (the "Connect" flow) or a cno_ API key, both resolved by
	// verifyMCPBearer. A 401 advertises the OAuth discovery doc so clients can connect.
	mcpSrv := h.MCPServer()
	mcpHTTP := newMCPStreamableHandler(mcpSrv)
	mcpAuth := auth.RequireBearerToken(h.VerifyMCPBearer, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: cfg.BaseURL + "/.well-known/oauth-protected-resource",
	})
	// RequireBearerToken authenticates; MCPCallerMiddleware then binds the user+role so
	// the tools scope by role (members → only their own bookings).
	mux.Handle("/mcp", mcpAuth(h.MCPCallerMiddleware(mcpHTTP)))

	// OAuth 2.1 authorization server for MCP (discovery + dynamic client registration;
	// the interactive /oauth/authorize + /oauth/token live with the consent flow). All
	// public — the security gate is the user login + consent at /oauth/authorize.
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", h.OAuthProtectedResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", h.OAuthAuthServerMetadata)
	oauthRegRL := RateLimit(20, time.Minute)
	mux.HandleFunc("POST /oauth/register", oauthRegRL(h.RegisterOAuthClient))
	mux.HandleFunc("GET /oauth/authorize", h.AuthorizeMCP)
	mux.HandleFunc("POST /oauth/authorize", h.AuthorizeMCPDecision)
	tokenRL := RateLimit(30, time.Minute)
	mux.HandleFunc("POST /oauth/token", tokenRL(h.TokenMCP))

	// Password management.
	mux.HandleFunc("POST /v1/users/me/password", h.RequireAuth(h.ChangePassword))
	mux.HandleFunc("POST /v1/users/{id}/password", h.RequireAuth(h.AdminSetPassword))

	// Invite management.
	inviteRL := RateLimit(20, time.Minute)
	mux.HandleFunc("POST /v1/invites", inviteRL(h.RequireAuth(h.CreateInvite)))
	mux.HandleFunc("GET /v1/invites", h.RequireAuth(h.ListInvites))
	mux.HandleFunc("DELETE /v1/invites/{id}", h.RequireAuth(h.RevokeInvite))
	mux.HandleFunc("POST /v1/invites/{id}/resend", inviteRL(h.RequireAuth(h.ResendInvite)))
	mux.HandleFunc("GET /v1/invites/{token}", h.GetInvite)
	mux.HandleFunc("POST /v1/invites/{token}/claim", inviteRL(h.ClaimInvite))

	// Users
	mux.HandleFunc("GET /v1/users", h.RequireAuth(h.ListUsers))
	mux.HandleFunc("DELETE /v1/users/{id}", h.RequireAuth(h.DeleteUser))
	mux.HandleFunc("PATCH /v1/users/{id}/role", h.RequireAuth(h.SetUserRole))
	mux.HandleFunc("POST /v1/users/{id}/transfer-ownership", h.RequireAuth(h.TransferOwnership))
	mux.HandleFunc("POST /v1/users/{id}/archive", h.RequireAuth(h.ArchiveUser))
	mux.HandleFunc("POST /v1/users/{id}/restore", h.RequireAuth(h.RestoreUser))
	mux.HandleFunc("GET /v1/users/{id}/upcoming-bookings", h.RequireAuth(h.ListUserUpcomingBookings))

	// Teams
	mux.HandleFunc("POST /v1/teams", h.RequireAuth(h.CreateTeam))
	mux.HandleFunc("GET /v1/teams", h.RequireAuth(h.ListTeams))
	mux.HandleFunc("GET /v1/teams/{id}", h.RequireAuth(h.GetTeam))
	mux.HandleFunc("PATCH /v1/teams/{id}", h.RequireAuth(h.PatchTeam))
	mux.HandleFunc("DELETE /v1/teams/{id}", h.RequireAuth(h.DeleteTeam))
	mux.HandleFunc("POST /v1/teams/{id}/members", h.RequireAuth(h.AddTeamMember))
	mux.HandleFunc("PATCH /v1/teams/{id}/members/{userId}", h.RequireAuth(h.UpdateTeamMember))
	mux.HandleFunc("DELETE /v1/teams/{id}/members/{userId}", h.RequireAuth(h.RemoveTeamMember))
	totpRL := RateLimit(10, time.Minute)
	mux.HandleFunc("GET /v1/users/me/totp", h.RequireAuth(h.GetTOTP))
	mux.HandleFunc("POST /v1/users/me/totp/setup", totpRL(h.RequireAuth(h.SetupTOTP)))
	mux.HandleFunc("POST /v1/users/me/totp/enable", totpRL(h.RequireAuth(h.EnableTOTP)))
	mux.HandleFunc("POST /v1/users/me/totp/disable", totpRL(h.RequireAuth(h.DisableTOTP)))
	mux.HandleFunc("GET /v1/users/me", h.RequireAuth(h.GetMe))
	mux.HandleFunc("PATCH /v1/users/me", h.RequireAuth(h.PatchMe))
	avatarRL := RateLimit(20, time.Minute)
	mux.HandleFunc("POST /v1/users/me/avatar", avatarRL(h.RequireAuth(h.UploadAvatar)))
	mux.HandleFunc("DELETE /v1/users/me/avatar", avatarRL(h.RequireAuth(h.DeleteAvatar)))
	mux.HandleFunc("GET /avatars/{userID}", h.ServeAvatar)
	mux.HandleFunc("GET /branding/logo", h.ServeBrandingLogo)
	mux.HandleFunc("GET /branding/banner", h.ServeBrandingBanner)

	// Server settings — email (SMTP) and Google OAuth
	settingsRL := RateLimit(20, time.Minute)
	mux.HandleFunc("GET /v1/settings/email", h.RequireAuth(h.GetEmailSettings))
	mux.HandleFunc("PATCH /v1/settings/email", settingsRL(h.RequireAuth(h.PatchEmailSettings)))
	mux.HandleFunc("POST /v1/settings/email/test", settingsRL(h.RequireAuth(h.TestEmailConnection)))
	mux.HandleFunc("POST /v1/settings/email/rsvp-webhook", settingsRL(h.RequireAuth(h.SetupRSVPWebhook)))
	mux.HandleFunc("GET /v1/settings/google", h.RequireAuth(h.GetGoogleSettings))
	mux.HandleFunc("PATCH /v1/settings/google", settingsRL(h.RequireAuth(h.PatchGoogleSettings)))
	mux.HandleFunc("GET /v1/settings/zoom", h.RequireAuth(h.GetZoomSettings))
	mux.HandleFunc("PATCH /v1/settings/zoom", settingsRL(h.RequireAuth(h.PatchZoomSettings)))
	mux.HandleFunc("GET /v1/settings/livekit", h.RequireAuth(h.GetLiveKitSettings))
	mux.HandleFunc("PATCH /v1/settings/livekit", settingsRL(h.RequireAuth(h.PatchLiveKitSettings)))
	mux.HandleFunc("GET /v1/settings/storage", h.RequireAuth(h.GetStorageSettings))
	mux.HandleFunc("PATCH /v1/settings/storage", settingsRL(h.RequireAuth(h.PatchStorageSettings)))
	mux.HandleFunc("GET /v1/settings/notetaker", h.RequireAuth(h.GetNotetakerSettings))
	mux.HandleFunc("PATCH /v1/settings/notetaker", settingsRL(h.RequireAuth(h.PatchNotetakerSettings)))
	mux.HandleFunc("GET /v1/bookings/{id}/notes", h.RequireAuth(h.GetBookingNotes))
	mux.HandleFunc("POST /v1/bookings/{id}/notes/regenerate", h.RequireAuth(h.RegenerateBookingNotes))
	mux.HandleFunc("GET /v1/bookings/{id}/transcript", h.RequireAuth(h.GetBookingTranscript))
	mux.HandleFunc("GET /v1/settings/stripe", h.RequireAuth(h.GetStripeSettings))
	mux.HandleFunc("PATCH /v1/settings/stripe", settingsRL(h.RequireAuth(h.PatchStripeSettings)))
	mux.HandleFunc("GET /v1/settings/tracking", h.RequireAuth(h.GetTrackingSettings))
	mux.HandleFunc("PATCH /v1/settings/tracking", settingsRL(h.RequireAuth(h.PatchTrackingSettings)))
	mux.HandleFunc("GET /v1/settings/llm", h.RequireAuth(h.GetLLMSettings))
	mux.HandleFunc("PATCH /v1/settings/llm", settingsRL(h.RequireAuth(h.PatchLLMSettings)))
	mux.HandleFunc("POST /v1/settings/llm/test", settingsRL(h.RequireAuth(h.TestLLMSettings)))
	mux.HandleFunc("GET /v1/settings/branding", h.RequireAuth(h.GetBranding))
	mux.HandleFunc("PATCH /v1/settings/branding", settingsRL(h.RequireAuth(h.PatchBranding)))
	mux.HandleFunc("POST /v1/settings/branding/logo", settingsRL(h.RequireAuth(h.UploadBrandingLogo)))
	mux.HandleFunc("DELETE /v1/settings/branding/logo", h.RequireAuth(h.DeleteBrandingLogo))
	mux.HandleFunc("POST /v1/settings/branding/banner", settingsRL(h.RequireAuth(h.UploadBrandingBanner)))
	mux.HandleFunc("DELETE /v1/settings/branding/banner", h.RequireAuth(h.DeleteBrandingBanner))

	// Event types
	mux.HandleFunc("POST /v1/event-types", h.RequireAuth(h.CreateEventType))
	mux.HandleFunc("GET /v1/event-types", h.RequireAuth(h.ListEventTypes))
	mux.HandleFunc("GET /v1/event-types/{slug}", h.RequireAuth(h.GetEventType))
	mux.HandleFunc("PATCH /v1/event-types/{slug}", h.RequireAuth(h.PatchEventType))
	mux.HandleFunc("DELETE /v1/event-types/{slug}", h.RequireAuth(h.DeleteEventType))
	mux.HandleFunc("POST /v1/event-types/{slug}/duplicate", h.RequireAuth(h.DuplicateEventType))
	mux.HandleFunc("POST /v1/event-types/{slug}/transfer", h.RequireAuth(h.TransferEventType))
	mux.HandleFunc("GET /v1/event-types/{slug}/hosts", h.RequireAuth(h.ListEventTypeHosts))
	mux.HandleFunc("PUT /v1/event-types/{slug}/hosts", h.RequireAuth(h.SetEventTypeHosts))
	testEmailRL := RateLimit(10, time.Minute)
	mux.HandleFunc("POST /v1/event-types/{slug}/test-email", testEmailRL(h.RequireAuth(h.SendTestEmail)))

	// Availability rules
	mux.HandleFunc("POST /v1/availability-rules", h.RequireAuth(h.CreateAvailabilityRule))
	mux.HandleFunc("GET /v1/availability-rules", h.RequireAuth(h.ListAvailabilityRules))
	mux.HandleFunc("PATCH /v1/availability-rules/{id}", h.RequireAuth(h.UpdateAvailabilityRule))
	mux.HandleFunc("DELETE /v1/availability-rules/{id}", h.RequireAuth(h.DeleteAvailabilityRule))

	// Availability overrides
	mux.HandleFunc("POST /v1/availability-overrides", h.RequireAuth(h.CreateAvailabilityOverride))
	mux.HandleFunc("GET /v1/availability-overrides", h.RequireAuth(h.ListAvailabilityOverrides))
	mux.HandleFunc("PATCH /v1/availability-overrides/{id}", h.RequireAuth(h.UpdateAvailabilityOverride))
	mux.HandleFunc("DELETE /v1/availability-overrides/{id}", h.RequireAuth(h.DeleteAvailabilityOverride))
	mux.HandleFunc("DELETE /v1/availability-overrides/group/{groupId}", h.RequireAuth(h.DeleteAvailabilityOverrideGroup))

	// Slots — public, rate-limited per IP. Browsed more than booked (so a higher cap
	// than booking), but each call fans out Google free/busy per host, so leaving it
	// cors wraps the public booking endpoints so the embeddable widget can call them
	// cross-origin from a customer's site. Scoped to these unauthenticated routes
	// only — admin/auth routes never get CORS. Default (empty allowlist) = any origin.
	cors := PublicCORS(cfg.EmbedAllowedOrigins)

	// Public event-type display info for the widget (name/duration/location/brand).
	mux.HandleFunc("GET /v1/event-types/{slug}/public", cors(h.PublicEventType))

	// unthrottled is a CPU + API-quota abuse vector on an openly-public page.
	slotsRL := RateLimit(60, time.Minute)
	mux.HandleFunc("GET /v1/event-types/{slug}/slots", cors(slotsRL(h.GetSlots)))

	// Conversational booking assistant (optional AI; public, anonymous → tighter limit).
	assistantRL := RateLimit(15, time.Minute)
	mux.HandleFunc("POST /v1/event-types/{slug}/assistant", cors(assistantRL(h.BookingAssistant)))
	mux.HandleFunc("OPTIONS /v1/event-types/{slug}/assistant", cors(func(http.ResponseWriter, *http.Request) {}))

	// Intake questions
	mux.HandleFunc("GET /v1/event-types/{slug}/questions", cors(h.ListQuestions))
	mux.HandleFunc("GET /v1/event-types/{slug}/questions/admin", h.RequireAuth(h.ListQuestionsAdmin))
	mux.HandleFunc("POST /v1/event-types/{slug}/questions", h.RequireAuth(h.CreateQuestion))
	mux.HandleFunc("PATCH /v1/event-types/{slug}/questions/{id}", h.RequireAuth(h.UpdateQuestion))
	mux.HandleFunc("DELETE /v1/event-types/{slug}/questions/{id}", h.RequireAuth(h.DeleteQuestion))

	bookingRL := RateLimit(20, time.Minute)
	manageRL := RateLimit(30, time.Minute)

	// Bookings — public create is CORS-enabled for the widget; the JSON body makes it
	// a non-simple request, so the OPTIONS preflight is handled too.
	mux.HandleFunc("POST /v1/bookings", cors(bookingRL(h.CreateBooking)))
	mux.HandleFunc("OPTIONS /v1/bookings", cors(func(http.ResponseWriter, *http.Request) {}))
	mux.HandleFunc("GET /v1/bookings/{id}", bookingRL(h.GetBooking))
	mux.HandleFunc("GET /v1/bookings", h.RequireAuth(h.ListBookings))
	mux.HandleFunc("POST /v1/bookings/{id}/cancel", h.RequireAuth(h.CancelBooking))
	mux.HandleFunc("DELETE /v1/bookings/{id}", h.RequireAuth(h.DeleteBooking))
	mux.HandleFunc("PATCH /v1/bookings/{id}/reschedule", h.RequireAuth(h.RescheduleBooking))
	mux.HandleFunc("POST /v1/bookings/{id}/reassign", h.RequireAuth(h.ReassignBooking))
	mux.HandleFunc("GET /v1/bookings/{id}/answers", h.RequireAuth(h.GetBookingAnswers))

	// Public booking page
	mux.HandleFunc("GET /embed.js", h.EmbedJS)
	mux.HandleFunc("GET /booking.css", h.BookingCSS)
	mux.HandleFunc("GET /book/{slug}", h.BookPage)
	mux.HandleFunc("GET /u/{handle}", h.PersonPage)
	mux.HandleFunc("GET /team/{slug}", h.TeamPage)

	// Built-in LiveKit video room (public): the page, its vendored assets, and the token
	// exchange. The signed room token in the join URL is the capability — no auth.
	mux.HandleFunc("GET /room/{room}", h.LiveKitRoom)
	mux.HandleFunc("GET /assets/livekit-client.js", h.LiveKitSDKAsset)
	mux.HandleFunc("GET /assets/livekit-room.js", h.LiveKitRoomJSAsset)
	mux.HandleFunc("POST /v1/livekit/token", bookingRL(h.LiveKitToken))
	mux.HandleFunc("POST /v1/livekit/room/end", bookingRL(h.EndRoom))
	mux.HandleFunc("POST /v1/livekit/room/reassign-host", bookingRL(h.ReassignHost))
	mux.HandleFunc("POST /v1/livekit/room/screenshare", bookingRL(h.ScreenShareToggle))
	mux.HandleFunc("POST /v1/livekit/record/start", bookingRL(h.RecordStart))
	mux.HandleFunc("POST /v1/livekit/record/stop", bookingRL(h.RecordStop))
	mux.HandleFunc("POST /v1/livekit/consent", bookingRL(h.RecordConsent))
	mux.HandleFunc("POST /v1/livekit/webhook", h.LiveKitWebhook)
	mux.HandleFunc("POST /v1/livekit/egress-webhook", h.LiveKitWebhook) // legacy alias — keep old LiveKit registrations working
	mux.HandleFunc("GET /v1/recordings", h.RequireAuth(h.ListRecordings))
	mux.HandleFunc("DELETE /v1/recordings", h.RequireAuth(h.DeleteAllRecordings))
	mux.HandleFunc("GET /v1/recordings/{id}/consent", h.RequireAuth(h.ListRecordingConsent))
	mux.HandleFunc("GET /v1/recordings/{id}/download", h.RequireAuth(h.DownloadRecording))
	mux.HandleFunc("DELETE /v1/recordings/{id}", h.RequireAuth(h.DeleteRecording))

	// Manage booking (reschedule / cancel via token link)
	mux.HandleFunc("GET /manage/{token}", manageRL(h.ManagePage))
	mux.HandleFunc("POST /manage/{token}/reschedule", manageRL(h.RescheduleByToken))
	mux.HandleFunc("POST /manage/{token}/cancel", manageRL(h.CancelByToken))

	// Webhooks
	mux.HandleFunc("POST /v1/webhooks", h.RequireAuth(h.CreateWebhook))
	mux.HandleFunc("GET /v1/webhooks", h.RequireAuth(h.ListWebhooks))
	mux.HandleFunc("PATCH /v1/webhooks/{id}", h.RequireAuth(h.PatchWebhook))
	mux.HandleFunc("DELETE /v1/webhooks/{id}", h.RequireAuth(h.DeleteWebhook))
	mux.HandleFunc("GET /v1/webhooks/{id}/deliveries", h.RequireAuth(h.ListWebhookDeliveries))

	// Google Calendar — connect/callback/status/disconnect
	mux.HandleFunc("GET /v1/calendar/connect", h.RequireAuth(h.ConnectCalendar))
	mux.HandleFunc("GET /v1/calendar/callback", h.CalendarCallback)
	mux.HandleFunc("POST /v1/calendar/caldav/connect", h.RequireAuth(h.ConnectCalDAV))
	mux.HandleFunc("GET /v1/calendar/status", h.RequireAuth(h.CalendarStatus))
	mux.HandleFunc("POST /v1/calendar/connections/{id}/destination", h.RequireAuth(h.SetCalendarDestination))
	mux.HandleFunc("GET /v1/calendar/connections/{id}/calendars", h.RequireAuth(h.GetConnectionCalendars))
	mux.HandleFunc("PUT /v1/calendar/connections/{id}/calendars", h.RequireAuth(h.PutConnectionCalendars))
	mux.HandleFunc("DELETE /v1/calendar/connections/{id}", h.RequireAuth(h.DisconnectCalendarConnection))
	mux.HandleFunc("DELETE /v1/calendar", h.RequireAuth(h.DisconnectCalendar))

	// Zoom — per-host OAuth connect (auto-mint meeting links).
	mux.HandleFunc("GET /v1/zoom/connect", h.RequireAuth(h.ConnectZoom))
	mux.HandleFunc("GET /v1/zoom/callback", h.ZoomCallback)
	mux.HandleFunc("GET /v1/zoom/status", h.RequireAuth(h.ZoomStatus))
	mux.HandleFunc("DELETE /v1/zoom", h.RequireAuth(h.DisconnectZoom))

	// Stripe payment webhook — public, authenticated by the signing secret (no session
	// cookie, so the CSRF check doesn't apply). Must receive the raw body.
	mux.HandleFunc("POST /v1/stripe/webhook", h.StripeWebhook)
	// Resend inbound email (email.received): RSVPs to Calnode-sent invites. Public,
	// authenticated by the webhook signature.
	mux.HandleFunc("POST /v1/email/inbound/resend", h.InboundEmailResend)

	// API keys
	mux.HandleFunc("GET /v1/api-keys", h.RequireAuth(h.ListAPIKeys))
	mux.HandleFunc("POST /v1/api-keys", h.RequireAuth(h.CreateAPIKey))
	mux.HandleFunc("DELETE /v1/api-keys/{id}", h.RequireAuth(h.DeleteAPIKey))

	// Connected apps — MCP OAuth grants the user can review and revoke.
	mux.HandleFunc("GET /v1/oauth/connections", h.RequireAuth(h.ListOAuthConnections))
	mux.HandleFunc("DELETE /v1/oauth/connections/{id}", h.RequireAuth(h.RevokeOAuthConnection))

	// Demo instance only — one-click login, on-demand reset, and a disallow-all
	// robots.txt. Never registered on a real deployment.
	if cfg.DemoMode {
		mux.HandleFunc("GET /v1/demo/enter", h.DemoEnter)
		demoResetRL := RateLimit(2, time.Minute)
		mux.HandleFunc("POST /v1/demo/reset", demoResetRL(h.DemoReset))
		mux.HandleFunc("GET /robots.txt", h.Robots)
	}

	// Favicon at the root, shared by the public server-rendered pages and the
	// browser's default /favicon.ico probe — same embedded source as the admin SPA.
	favicon := frontend.FaviconHandler()
	mux.Handle("GET /favicon.svg", favicon)
	mux.Handle("GET /favicon.ico", favicon)

	// Admin SPA — served at /admin/* with SPA fallback for client-side routing.
	// FrameAncestors is applied here and nowhere else: FRAME_ANCESTORS is about embedding
	// the admin console, and the public pages' own DENY must not be reachable from a
	// config flag.
	adminSPA := FrameAncestors(cfg.FrameAncestors)(frontend.Handler())
	mux.Handle("GET /admin", http.RedirectHandler("/admin/", http.StatusMovedPermanently))
	mux.Handle("/admin/", http.StripPrefix("/admin", adminSPA))

	// Bare root → admin. The `{$}` anchor matches ONLY the exact path "/", so it
	// stays a no-op for every other unmatched path (those still 404). Public
	// visitors always arrive via a full /book/{slug} link, so this only affects
	// an operator landing on the domain root. 302 (not 301) so it isn't cached
	// permanently if a marketing landing page is ever added here.
	mux.Handle("GET /{$}", http.RedirectHandler("/admin/", http.StatusFound))

	// Trusted-proxy resolution wraps everything, so the per-IP limiters and anything else
	// asking for the client IP see one answer computed once. A bad CIDR is logged and
	// dropped rather than fatal: the consequence is that that hop's headers are not
	// believed, which costs shared rate-limit buckets, never a trusted forgery.
	trustedProxies, err := ParseTrustedProxies(cfg.TrustedProxyCIDRs)
	if err != nil {
		logger.Error("TRUSTED_PROXY_CIDRS: ignoring unparseable entries", "error", err)
	}
	if len(trustedProxies) > 0 {
		logger.Info("trusting forwarded headers from proxies", "cidrs", cfg.TrustedProxyCIDRs)
	}

	return TrustClientIP(trustedProxies)(RequestID(Logging(logger, Recover(logger, SameOriginCheck(mux))))), drain
}

// seedSMTPToDB writes env-var SMTP settings into the DB on first boot so they
// appear in the UI. Uses WHERE smtp_host = ” to avoid a check-then-act race
// and to never overwrite settings the user has already saved via the UI.
func seedSMTPToDB(db *sql.DB, cfg *config.Config, encKey [32]byte, logger *slog.Logger) {
	var passEnc string
	if cfg.SMTPPass != "" {
		enc, err := secret.Encrypt(encKey, cfg.SMTPPass)
		if err != nil {
			logger.Warn("mailer: seed — could not encrypt password", "error", err)
			return
		}
		passEnc = enc
	}

	boolToInt := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	res, err := db.Exec(`
		UPDATE server_settings SET
		  smtp_host = ?, smtp_port = ?, smtp_user = ?, smtp_pass_enc = ?,
		  smtp_tls = ?, smtp_starttls = ?,
		  email_from = ?, email_from_name = ?,
		  updated_at = datetime('now')
		WHERE id = 1 AND smtp_host = ''`,
		cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, passEnc,
		boolToInt(cfg.SMTPTLS), boolToInt(cfg.SMTPStartTLS),
		cfg.EmailFrom, cfg.EmailFromName)
	if err != nil {
		logger.Warn("mailer: seed to database failed", "error", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		logger.Info("mailer: seeded SMTP settings from env vars into database (env vars can now be removed)")
	}
}

// parseWebhookAllowedCIDRs parses WEBHOOK_ALLOWED_CIDRS with the same rules as
// TRUSTED_PROXY_CIDRS (a bare address is one host). A bad entry is logged and dropped,
// which fails closed: that network simply stays blocked. An entry covering the cloud
// metadata address gets a warning, because it reads as if it unblocked it and it does
// not (netutil.ResolveSafeAllowing refuses link-local first).
func parseWebhookAllowedCIDRs(entries []string, logger *slog.Logger) []*net.IPNet {
	allowed, err := ParseTrustedProxies(entries)
	if err != nil {
		logger.Error("WEBHOOK_ALLOWED_CIDRS: ignoring unparseable entries", "error", err)
	}
	metadata := net.ParseIP("169.254.169.254")
	for _, n := range allowed {
		if n.Contains(metadata) {
			logger.Warn("WEBHOOK_ALLOWED_CIDRS: link-local / cloud metadata addresses stay blocked whatever is listed", "cidr", n.String())
		}
	}
	if len(allowed) > 0 {
		// Log what was parsed, not what was written: a dropped entry must not read as allowed.
		cidrs := make([]string, len(allowed))
		for i, n := range allowed {
			cidrs[i] = n.String()
		}
		logger.Info("webhooks may be delivered to these private networks", "cidrs", cidrs)
	}
	return allowed
}
