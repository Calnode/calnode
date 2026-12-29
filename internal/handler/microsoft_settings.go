package handler

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/calnode/calnode/internal/secret"
)

// MicrosoftOAuthConfig holds decrypted Microsoft OAuth settings loaded from the DB.
type MicrosoftOAuthConfig struct {
	ClientID, ClientSecret, Tenant string
}

// microsoftTenantRe matches what Entra accepts as a tenant: "common", "organizations",
// "consumers", a directory ID or a domain. The value becomes part of the sign-in URL.
var microsoftTenantRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)

// LoadMicrosoftSettingsFromDB reads the Microsoft OAuth credentials from server_settings and
// decrypts the client secret. Returns nil (not an error) when none are stored.
func LoadMicrosoftSettingsFromDB(db *sql.DB, encKey [32]byte) (*MicrosoftOAuthConfig, error) {
	var c MicrosoftOAuthConfig
	var secretEnc string
	err := db.QueryRow(`
		SELECT microsoft_client_id, microsoft_client_secret_enc, microsoft_tenant
		FROM server_settings WHERE id = 1`).Scan(&c.ClientID, &secretEnc, &c.Tenant)
	if err == sql.ErrNoRows || (err == nil && c.ClientID == "") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if c.ClientSecret, err = secret.Decrypt(encKey, secretEnc); err != nil {
		return nil, fmt.Errorf("decrypt microsoft client secret: %w", err)
	}
	return &c, nil
}

// envMicrosoftTenant is the tenant until one is saved: moving the credentials from the
// environment to the settings must not widen who can sign in.
func (h *Handler) envMicrosoftTenant() string {
	if h.oauthEnv.MicrosoftTenant != "" {
		return h.oauthEnv.MicrosoftTenant
	}
	return "common"
}

// GetMicrosoftSettings handles GET /v1/settings/microsoft (admin only).
func (h *Handler) GetMicrosoftSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r); !ok {
		return
	}
	var clientID, secretEnc, tenant string
	if err := h.db.QueryRowContext(r.Context(), `
		SELECT microsoft_client_id, microsoft_client_secret_enc, microsoft_tenant
		FROM server_settings WHERE id = 1`).
		Scan(&clientID, &secretEnc, &tenant); err != nil && err != sql.ErrNoRows {
		h.logger.ErrorContext(r.Context(), "microsoft settings: query", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	active := h.getMicrosoftAuth() != nil
	if clientID == "" {
		tenant = h.envMicrosoftTenant()
	}
	h.writeJSON(w, http.StatusOK, map[string]any{
		"client_id":         clientID,
		"client_secret_set": secretEnc != "",
		"tenant":            tenant,
		"configured":        active,
		// Working on MICROSOFT_* environment variables, which is why the form is empty.
		"from_env": active && clientID == "",
		// The host the redirect URIs to register in Entra are built from.
		"base_url": h.baseURL,
	})
}

// PatchMicrosoftSettings handles PATCH /v1/settings/microsoft (admin only). An empty
// client_id removes the stored credentials, an empty or omitted client_secret keeps the
// stored one. Takes effect immediately.
func (h *Handler) PatchMicrosoftSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAdmin(w, r); !ok {
		return
	}
	if h.demoMode {
		h.writeError(w, http.StatusServiceUnavailable, "not available in the demo")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var req struct {
		ClientID     string  `json:"client_id"`
		ClientSecret string  `json:"client_secret"`
		Tenant       *string `json:"tenant"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	var storedID, secretEnc, tenant string
	if err := h.db.QueryRowContext(r.Context(),
		`SELECT microsoft_client_id, microsoft_client_secret_enc, microsoft_tenant FROM server_settings WHERE id = 1`).
		Scan(&storedID, &secretEnc, &tenant); err != nil && err != sql.ErrNoRows {
		h.logger.ErrorContext(r.Context(), "microsoft settings: read", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	clientID, clientSecret := strings.TrimSpace(req.ClientID), strings.TrimSpace(req.ClientSecret)
	if storedID == "" {
		tenant = h.envMicrosoftTenant()
	}
	if req.Tenant != nil {
		tenant = strings.TrimSpace(*req.Tenant)
	}
	if tenant == "" {
		tenant = "common"
	}
	switch {
	case clientID == "":
		secretEnc, tenant = "", "common"
	case !microsoftTenantRe.MatchString(tenant):
		h.writeError(w, http.StatusBadRequest, `tenant must be "common", a directory (tenant) ID or a domain name`)
		return
	case clientSecret != "":
		var err error
		if secretEnc, err = secret.Encrypt(h.encKey, clientSecret); err != nil {
			h.logger.ErrorContext(r.Context(), "microsoft settings: encrypt secret", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	case secretEnc == "":
		h.writeError(w, http.StatusBadRequest, "client_secret is required")
		return
	}
	if _, err := h.db.ExecContext(r.Context(), `
		UPDATE server_settings SET
		  microsoft_client_id = ?, microsoft_client_secret_enc = ?, microsoft_tenant = ?,
		  updated_at = datetime('now')
		WHERE id = 1`, clientID, secretEnc, tenant); err != nil {
		h.logger.ErrorContext(r.Context(), "microsoft settings: update", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// As in PatchGoogleSettings: the reload only logs credentials it cannot load.
	if _, err := LoadMicrosoftSettingsFromDB(h.db, h.encKey); err != nil {
		h.logger.ErrorContext(r.Context(), "microsoft settings: load saved credentials", "error", err)
		h.writeError(w, http.StatusInternalServerError, "the saved client secret could not be read; enter it again")
		return
	}
	h.ReloadCalendarProviders()
	h.GetMicrosoftSettings(w, r)
}
