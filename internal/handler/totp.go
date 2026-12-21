package handler

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"rsc.io/qr"

	"github.com/calnode/calnode/internal/secret"
	"github.com/calnode/calnode/internal/totp"
)

// Two-factor authentication (TOTP, RFC 6238). It is opt-in per user and covers
// the sign-ins this instance checks itself: password, emailed login link and
// password reset. Google/Microsoft sign-in relies on the provider's own second
// factor, and API keys and MCP tokens are not interactive sign-ins.

const (
	loginChallengeCookie = "calnode_2fa"
	loginChallengeTTL    = 5 * time.Minute

	// Six digits are guessable and the per-IP limit on the routes does not bound
	// an attacker with many addresses, so each account is capped as well: every
	// tenth wrong authenticator code in a row locks the account's code check, for
	// 15 minutes the first time and twice as long each time after, up to a day.
	totpMaxAttempts = 10
	totpLockMinutes = 15
	totpMaxLockMins = 24 * 60

	recoveryCodeCount = 10

	// freshSession is how recent a sign-in has to be to start enrolment on an
	// account that has no password to ask for.
	freshSession = 15 * time.Minute
)

var (
	errCodeWrong      = errors.New("incorrect code")
	errCodeLocked     = errors.New("too many attempts, try again later")
	errTOTPNotEnabled = errors.New("two-factor authentication is not enabled")
)

// signIn finishes a first factor that this instance checked itself. Without
// two-factor authentication it creates the session; with it, it creates only a
// short-lived challenge and reports codeRequired. A lookup error creates neither.
func (h *Handler) signIn(ctx context.Context, w http.ResponseWriter, userID string) (codeRequired bool, err error) {
	enabled, err := h.totpEnabled(ctx, userID)
	if err != nil {
		return false, err
	}
	if !enabled {
		return false, h.createSession(ctx, w, userID)
	}
	return true, h.startLoginChallenge(ctx, w, userID)
}

func (h *Handler) totpEnabled(ctx context.Context, userID string) (bool, error) {
	var n int
	err := h.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM user_totp WHERE user_id = ? AND confirmed_at IS NOT NULL`, userID).Scan(&n)
	return n > 0, err
}

func (h *Handler) startLoginChallenge(ctx context.Context, w http.ResponseWriter, userID string) error {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := hex.EncodeToString(raw)
	expiresAt := time.Now().UTC().Add(loginChallengeTTL).Format(time.RFC3339)
	if _, err := h.db.ExecContext(ctx,
		`INSERT INTO login_challenges (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
		hashAPIKey(token), userID, expiresAt); err != nil {
		return err
	}
	h.setLoginChallengeCookie(w, token, int(loginChallengeTTL.Seconds()))
	return nil
}

// setLoginChallengeCookie writes the challenge cookie; maxAge -1 clears it. A
// cookie rather than a response field so that the emailed login link, which ends
// in a redirect, works the same way as the two JSON sign-ins.
func (h *Handler) setLoginChallengeCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- HttpOnly/SameSite/Secure are all set; Secure is h.secureCookie (dynamic on BASE_URL scheme), which gosec's static check can't verify
		Name:     loginChallengeCookie,
		Value:    value,
		Path:     "/v1/auth/totp",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.secureCookie,
	})
}

// dropLoginChallenges cancels sign-ins that are waiting for a code. Best effort,
// like the session revocation it accompanies: they expire within minutes anyway.
func (h *Handler) dropLoginChallenges(ctx context.Context, userID string) {
	if _, err := h.db.ExecContext(ctx,
		`DELETE FROM login_challenges WHERE user_id = ?`, userID); err != nil {
		h.logger.ErrorContext(ctx, "drop login challenges", "error", err, "user_id", userID)
	}
}

// VerifyLoginTOTP handles POST /v1/auth/totp/verify — the second step of a
// sign-in. Body: `{"code": "..."}`, an authenticator code or a recovery code.
// 401 means the challenge is gone and the sign-in starts over.
func (h *Handler) VerifyLoginTOTP(w http.ResponseWriter, r *http.Request) {
	code, ok := h.readCode(w, r)
	if !ok {
		return
	}
	expired := func() {
		h.setLoginChallengeCookie(w, "", -1)
		h.writeError(w, http.StatusUnauthorized, "sign-in expired, please start again")
	}
	cookie, err := r.Cookie(loginChallengeCookie)
	if err != nil || cookie.Value == "" {
		expired()
		return
	}
	tokenHash := hashAPIKey(cookie.Value)

	var userID string
	err = h.db.QueryRowContext(r.Context(), `
		SELECT c.user_id FROM login_challenges c JOIN users u ON u.id = c.user_id
		WHERE c.token_hash = ? AND c.expires_at > ? AND u.archived_at IS NULL`,
		tokenHash, time.Now().UTC().Format(time.RFC3339)).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		expired()
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "totp verify: load challenge", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	switch err := h.checkSecondFactor(r.Context(), userID, code); {
	case errors.Is(err, errTOTPNotEnabled):
		expired()
		return
	case err != nil:
		h.writeCodeError(w, r, err)
		return
	}

	// Consume the challenge; of two concurrent requests only one gets a session.
	res, err := h.db.ExecContext(r.Context(),
		`DELETE FROM login_challenges WHERE token_hash = ?`, tokenHash)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "totp verify: consume challenge", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		expired()
		return
	}
	if err := h.createSession(r.Context(), w, userID); err != nil {
		h.logger.ErrorContext(r.Context(), "totp verify: create session", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.setLoginChallengeCookie(w, "", -1)
	h.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// checkSecondFactor accepts an authenticator code or an unused recovery code and
// consumes it. Authenticator codes count against the account's cap and success
// resets it. Recovery codes (50 random bits) cannot be guessed, so they stay
// usable while the account is locked: someone who has the first factor can lock
// the code check, but cannot shut the owner out.
func (h *Handler) checkSecondFactor(ctx context.Context, userID, code string) error {
	enabled, err := h.totpEnabled(ctx, userID)
	if err != nil {
		return err
	}
	if !enabled {
		return errTOTPNotEnabled
	}

	now := time.Now().UTC()
	code = normalizeCode(code)
	if !isTOTPCode(code) {
		if err := h.consumeRecoveryCode(ctx, userID, code, now); err != nil {
			return err
		}
		return h.resetAttempts(ctx, userID)
	}

	// Reserve the attempt before looking at the code, in one statement, so that
	// parallel requests cannot all read the same remaining budget.
	stamp := now.Format(time.RFC3339)
	res, err := h.db.ExecContext(ctx, `
		UPDATE user_totp SET
			attempts     = attempts + 1,
			locked_until = CASE WHEN (attempts + 1) % ? = 0
				THEN strftime('%Y-%m-%dT%H:%M:%SZ', ?,
					'+' || min(? << min((attempts + 1) / ? - 1, 7), ?) || ' minutes')
				END
		WHERE user_id = ? AND confirmed_at IS NOT NULL
		  AND (locked_until IS NULL OR locked_until <= ?)`,
		totpMaxAttempts, stamp, totpLockMinutes, totpMaxAttempts, totpMaxLockMins, userID, stamp)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errCodeLocked
	}

	if err := h.consumeTOTPCode(ctx, userID, code, now); err != nil {
		if errors.Is(err, errCodeWrong) {
			h.logLockout(ctx, userID)
		}
		return err
	}
	return h.resetAttempts(ctx, userID)
}

func (h *Handler) resetAttempts(ctx context.Context, userID string) error {
	_, err := h.db.ExecContext(ctx,
		`UPDATE user_totp SET attempts = 0, locked_until = NULL WHERE user_id = ?`, userID)
	return err
}

// logLockout leaves a trace for the operator when a wrong code locked the
// account: it means someone got past the first factor.
func (h *Handler) logLockout(ctx context.Context, userID string) {
	var attempts int
	var until sql.NullString
	if err := h.db.QueryRowContext(ctx,
		`SELECT attempts, locked_until FROM user_totp WHERE user_id = ?`, userID).
		Scan(&attempts, &until); err != nil || !until.Valid {
		return
	}
	h.logger.WarnContext(ctx, "two-factor codes locked after repeated wrong codes",
		"user_id", userID, "attempts", attempts, "locked_until", until.String)
}

func (h *Handler) consumeTOTPCode(ctx context.Context, userID, code string, now time.Time) error {
	var enc string
	if err := h.db.QueryRowContext(ctx,
		`SELECT secret_enc FROM user_totp WHERE user_id = ?`, userID).Scan(&enc); err != nil {
		return err
	}
	plain, err := secret.Decrypt(h.encKey, enc)
	if err != nil {
		return err
	}
	step, ok := totp.Verify(plain, code, now)
	if !ok {
		return errCodeWrong
	}
	// A code is good for about ninety seconds; accept each time step only once.
	res, err := h.db.ExecContext(ctx,
		`UPDATE user_totp SET last_step = ? WHERE user_id = ? AND last_step < ?`, step, userID, step)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errCodeWrong
	}
	return nil
}

func (h *Handler) consumeRecoveryCode(ctx context.Context, userID, code string, now time.Time) error {
	res, err := h.db.ExecContext(ctx, `
		UPDATE totp_recovery_codes SET used_at = ?
		WHERE user_id = ? AND code_hash = ? AND used_at IS NULL`,
		now.Format(time.RFC3339), userID, h.hashRecoveryCode(userID, code))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errCodeWrong
	}
	return nil
}

// normalizeCode drops the spaces and dashes codes are displayed with and
// upper-cases recovery codes.
func normalizeCode(code string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(code))
}

func isTOTPCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	return strings.Trim(code, "0123456789") == ""
}

// hashRecoveryCode keys the hash with the vault key. Fifty bits under a bare
// SHA-256 could be searched by anyone holding a copy of the database.
func (h *Handler) hashRecoveryCode(userID, code string) string {
	mac := hmac.New(sha256.New, h.encKey[:])
	mac.Write([]byte("totp-recovery:" + userID + ":" + code))
	return hex.EncodeToString(mac.Sum(nil))
}

// newRecoveryCodes returns codes of the form XXXXX-XXXXX, 50 random bits each.
func newRecoveryCodes() ([]string, error) {
	codes := make([]string, recoveryCodeCount)
	for i := range codes {
		b := make([]byte, 7)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		s := base32.StdEncoding.EncodeToString(b)[:10]
		codes[i] = s[:5] + "-" + s[5:]
	}
	return codes, nil
}

func (h *Handler) readCode(w http.ResponseWriter, r *http.Request) (string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return "", false
	}
	return req.Code, true
}

// writeCodeError answers a failed checkSecondFactor. A wrong code is 400, not
// 401: the admin app treats 401 as "signed out".
func (h *Handler) writeCodeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errCodeWrong):
		h.writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errCodeLocked):
		h.writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, errTOTPNotEnabled):
		h.writeError(w, http.StatusConflict, err.Error())
	default:
		h.logger.ErrorContext(r.Context(), "totp: check code", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// totpUser returns the caller for a change to their two-factor settings. Those
// need a browser session: an API key is a credential that never passes the
// second factor, so it must not be able to change it.
func (h *Handler) totpUser(w http.ResponseWriter, r *http.Request) (AuthUser, bool) {
	user, ok := userFromContext(r.Context())
	if !ok || extractAPIKey(r) != "" {
		h.writeError(w, http.StatusForbidden, "sign in to the admin interface to manage two-factor authentication")
		return AuthUser{}, false
	}
	return user, true
}

// passwordHash returns the hash the user signs in with, or "" for an account
// without password sign-in (created by API setup, or Google/Microsoft only).
func (h *Handler) passwordHash(ctx context.Context, userID string) (string, error) {
	var hash string
	var emailLogin int
	err := h.db.QueryRowContext(ctx,
		`SELECT COALESCE(password_hash,''), email_login FROM users WHERE id = ?`, userID).
		Scan(&hash, &emailLogin)
	if err != nil || emailLogin == 0 {
		return "", err
	}
	return hash, nil
}

// GetTOTP handles GET /v1/users/me/totp.
func (h *Handler) GetTOTP(w http.ResponseWriter, r *http.Request) {
	user, _ := userFromContext(r.Context())
	enabled, err := h.totpEnabled(r.Context(), user.ID)
	var left int
	if err == nil {
		err = h.db.QueryRowContext(r.Context(),
			`SELECT COUNT(*) FROM totp_recovery_codes WHERE user_id = ? AND used_at IS NULL`, user.ID).Scan(&left)
	}
	var hash string
	if err == nil {
		hash, err = h.passwordHash(r.Context(), user.ID)
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "totp status", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{
		"available":           !h.demoMode,
		"enabled":             enabled,
		"recovery_codes_left": left,
		"password_required":   hash != "",
	})
}

// SetupTOTP handles POST /v1/users/me/totp/setup — starts enrolment and returns
// the secret. Nothing is asked for at sign-in until EnableTOTP confirms it.
//
// The caller proves it is them again, with `{"password": "..."}` or, on an
// account without one, a recent sign-in: otherwise a stolen session could enrol
// its own authenticator and lock the owner out.
func (h *Handler) SetupTOTP(w http.ResponseWriter, r *http.Request) {
	user, ok := h.totpUser(w, r)
	if !ok {
		return
	}
	// The demo account is shared; one visitor must not lock out the rest.
	if h.demoMode {
		h.writeError(w, http.StatusForbidden, "two-factor authentication is not available in the demo")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	fail := func(msg string, err error) {
		h.logger.ErrorContext(r.Context(), "totp setup: "+msg, "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
	}

	enabled, err := h.totpEnabled(r.Context(), user.ID)
	if err != nil {
		fail("status", err)
		return
	}
	if enabled {
		h.writeError(w, http.StatusConflict, "two-factor authentication is already on; turn it off first")
		return
	}

	hash, err := h.passwordHash(r.Context(), user.ID)
	if err != nil {
		fail("load password", err)
		return
	}
	if hash != "" {
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
			h.writeError(w, http.StatusBadRequest, "current password is incorrect")
			return
		}
	} else if !h.sessionIsFresh(r, user.ID) {
		h.writeError(w, http.StatusForbidden, "sign out and in again, then set up two-factor authentication")
		return
	}

	plain, err := totp.NewSecret()
	if err != nil {
		fail("new secret", err)
		return
	}
	enc, err := secret.Encrypt(h.encKey, plain)
	if err != nil {
		fail("encrypt", err)
		return
	}
	// The WHERE keeps a concurrent confirmation from being overwritten.
	if _, err := h.db.ExecContext(r.Context(), `
		INSERT INTO user_totp (user_id, secret_enc) VALUES (?, ?)
		ON CONFLICT(user_id) DO UPDATE SET secret_enc = excluded.secret_enc, attempts = 0
		WHERE user_totp.confirmed_at IS NULL`, user.ID, enc); err != nil {
		fail("store", err)
		return
	}

	issuer := h.loadBranding(r.Context()).BusinessName
	if issuer == "" {
		issuer = "Calnode"
	}
	uri := totp.URL(issuer, user.Email, plain)
	code, err := qr.Encode(uri, qr.M)
	if err != nil {
		fail("qr", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(w, http.StatusOK, map[string]any{
		"secret":      plain,
		"otpauth_url": uri,
		"qr":          "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG()),
	})
}

// sessionIsFresh reports whether the request's session was created recently.
func (h *Handler) sessionIsFresh(r *http.Request, userID string) bool {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return false
	}
	var createdAt string
	if err := h.db.QueryRowContext(r.Context(),
		`SELECT created_at FROM sessions WHERE id = ? AND user_id = ?`, c.Value, userID).Scan(&createdAt); err != nil {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, createdAt)
	return err == nil && time.Since(t) < freshSession
}

// EnableTOTP handles POST /v1/users/me/totp/enable — confirms enrolment with a
// code from the app and returns the recovery codes, which are shown this once.
// The user's other sessions are ended.
func (h *Handler) EnableTOTP(w http.ResponseWriter, r *http.Request) {
	user, ok := h.totpUser(w, r)
	if !ok {
		return
	}
	if h.demoMode {
		h.writeError(w, http.StatusForbidden, "two-factor authentication is not available in the demo")
		return
	}
	code, ok := h.readCode(w, r)
	if !ok {
		return
	}
	fail := func(msg string, err error) {
		h.logger.ErrorContext(r.Context(), "totp enable: "+msg, "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
	}

	var enc string
	err := h.db.QueryRowContext(r.Context(),
		`SELECT secret_enc FROM user_totp WHERE user_id = ? AND confirmed_at IS NULL`, user.ID).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		h.writeError(w, http.StatusConflict, "start the setup again")
		return
	}
	if err != nil {
		fail("load", err)
		return
	}
	plain, err := secret.Decrypt(h.encKey, enc)
	if err != nil {
		fail("decrypt", err)
		return
	}
	step, valid := totp.Verify(plain, normalizeCode(code), time.Now())
	if !valid {
		if err := h.countFailedEnrolment(r.Context(), user.ID); err != nil {
			fail("count attempt", err)
			return
		}
		h.writeError(w, http.StatusBadRequest, errCodeWrong.Error())
		return
	}
	codes, err := newRecoveryCodes()
	if err != nil {
		fail("recovery codes", err)
		return
	}

	tx, err := h.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail("begin", err)
		return
	}
	defer tx.Rollback() //nolint:errcheck
	// secret_enc pins the secret the code was checked against.
	res, err := tx.ExecContext(r.Context(), `
		UPDATE user_totp SET confirmed_at = ?, last_step = ?, attempts = 0, locked_until = NULL
		WHERE user_id = ? AND confirmed_at IS NULL AND secret_enc = ?`,
		time.Now().UTC().Format(time.RFC3339), step, user.ID, enc)
	if err != nil {
		fail("confirm", err)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		h.writeError(w, http.StatusConflict, "start the setup again")
		return
	}
	for _, c := range codes {
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO totp_recovery_codes (user_id, code_hash) VALUES (?, ?)`,
			user.ID, h.hashRecoveryCode(user.ID, normalizeCode(c))); err != nil {
			fail("store recovery code", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail("commit", err)
		return
	}
	// Sessions opened with one factor should not outlive the switch to two.
	h.revokeOtherSessions(r, user.ID)

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(w, http.StatusOK, map[string]any{"recovery_codes": codes})
}

// countFailedEnrolment discards a pending enrolment after too many wrong codes,
// so that an abandoned one cannot be confirmed by guessing. Setting up again
// asks for the password again.
func (h *Handler) countFailedEnrolment(ctx context.Context, userID string) error {
	if _, err := h.db.ExecContext(ctx,
		`UPDATE user_totp SET attempts = attempts + 1 WHERE user_id = ? AND confirmed_at IS NULL`,
		userID); err != nil {
		return err
	}
	_, err := h.db.ExecContext(ctx,
		`DELETE FROM user_totp WHERE user_id = ? AND confirmed_at IS NULL AND attempts >= ?`,
		userID, totpMaxAttempts)
	return err
}

// DisableTOTP handles POST /v1/users/me/totp/disable — turns two-factor
// authentication off, given a current authenticator or recovery code. Setting it
// up with another device goes through here first.
func (h *Handler) DisableTOTP(w http.ResponseWriter, r *http.Request) {
	user, ok := h.totpUser(w, r)
	if !ok {
		return
	}
	code, ok := h.readCode(w, r)
	if !ok {
		return
	}
	if err := h.checkSecondFactor(r.Context(), user.ID, code); err != nil {
		h.writeCodeError(w, r, err)
		return
	}
	// The recovery codes cascade.
	if _, err := h.db.ExecContext(r.Context(),
		`DELETE FROM user_totp WHERE user_id = ?`, user.ID); err != nil {
		h.logger.ErrorContext(r.Context(), "totp disable", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
