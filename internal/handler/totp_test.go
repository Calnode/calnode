package handler_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/handler"
	"github.com/calnode/calnode/internal/totp"
)

const (
	totpPassword  = "correct-horse-battery"
	sessionName   = "calnode_session"
	challengeName = "calnode_2fa"
)

func jsonReq(path, body string, cookies ...*http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name && c.Value != "" {
			return c
		}
	}
	return nil
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return m
}

func codeAt(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	c, err := totp.Code(secret, at)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// wrongCode is six digits that none of the currently accepted steps produce.
func wrongCode(t *testing.T, secret string) string {
	t.Helper()
	for _, c := range []string{"000000", "111111", "222222", "333333", "444444"} {
		if _, ok := totp.Verify(secret, c, time.Now()); !ok {
			return c
		}
	}
	t.Fatal("no wrong code found")
	return ""
}

func queryInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// signInSession logs in with the password on an account without 2FA.
func signInSession(t *testing.T, h *handler.Handler, email string) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	h.LoginEmail(rec, loginEmailReq(email, totpPassword))
	c := cookieNamed(rec, sessionName)
	if c == nil {
		t.Fatalf("sign in: %d %s", rec.Code, rec.Body.String())
	}
	return c
}

func seedMagicToken(t *testing.T, db *sql.DB, raw, userID string, expiresAt time.Time) {
	t.Helper()
	sum := sha256.Sum256([]byte(raw))
	mustExec(t, db, `INSERT INTO magic_link_tokens (token_hash,user_id,expires_at) VALUES (?,?,?)`,
		hex.EncodeToString(sum[:]), userID, expiresAt.UTC().Format(time.RFC3339))
}

// enrol turns 2FA on through the real endpoints and returns the secret, the
// recovery codes and the enrolling session.
func enrol(t *testing.T, h *handler.Handler, db *sql.DB, userID, email string) (string, []string, *http.Cookie) {
	t.Helper()
	seedPasswordUser(t, db, userID, email, totpPassword, 1)
	session := signInSession(t, h, email)

	rec := httptest.NewRecorder()
	h.RequireAuth(h.SetupTOTP)(rec, jsonReq("/v1/users/me/totp/setup", `{"password":"`+totpPassword+`"}`, session))
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	secret := body["secret"].(string)
	if !strings.HasPrefix(body["qr"].(string), "data:image/png;base64,") {
		t.Fatalf("qr = %.40q", body["qr"])
	}

	rec = httptest.NewRecorder()
	h.RequireAuth(h.EnableTOTP)(rec, jsonReq("/v1/users/me/totp/enable", `{"code":"`+codeAt(t, secret, time.Now())+`"}`, session))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body.String())
	}
	var codes []string
	for _, c := range decodeBody(t, rec)["recovery_codes"].([]any) {
		codes = append(codes, c.(string))
	}
	// Enabling consumed the current time step; let the tests use it again.
	mustExec(t, db, `UPDATE user_totp SET last_step = 0`)
	return secret, codes, session
}

// challenge passes the first factor and returns the challenge cookie.
func challenge(t *testing.T, h *handler.Handler, email string) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	h.LoginEmail(rec, loginEmailReq(email, totpPassword))
	c := cookieNamed(rec, challengeName)
	if c == nil {
		t.Fatalf("no challenge: %d %s", rec.Code, rec.Body.String())
	}
	return c
}

func verify(h *handler.Handler, code string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.VerifyLoginTOTP(rec, jsonReq("/v1/auth/totp/verify", `{"code":"`+code+`"}`, cookies...))
	return rec
}

func authStatusCode(h *handler.Handler, c *http.Cookie) int {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/users/me", nil)
	req.AddCookie(c)
	h.RequireAuth(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })(rec, req)
	return rec.Code
}

func TestTOTP_passwordLoginNeedsCode(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, _ := enrol(t, h, db, "u1", "a@example.com")

	rec := httptest.NewRecorder()
	h.LoginEmail(rec, loginEmailReq("a@example.com", totpPassword))
	if rec.Code != http.StatusOK || decodeBody(t, rec)["totp_required"] != true {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	if cookieNamed(rec, sessionName) != nil {
		t.Fatal("password alone must not create a session")
	}
	c := cookieNamed(rec, challengeName)
	if c == nil || !c.HttpOnly || c.Path != "/v1/auth/totp" || c.MaxAge <= 0 || c.MaxAge > 300 {
		t.Fatalf("challenge cookie = %+v", c)
	}
	// The challenge is not a session, under either cookie name.
	if got := authStatusCode(h, c); got != http.StatusUnauthorized {
		t.Errorf("challenge cookie: %d; want 401", got)
	}
	if got := authStatusCode(h, &http.Cookie{Name: sessionName, Value: c.Value}); got != http.StatusUnauthorized {
		t.Errorf("challenge value as session: %d; want 401", got)
	}

	ok := verify(h, codeAt(t, secret, time.Now()), c)
	session := cookieNamed(ok, sessionName)
	if ok.Code != http.StatusOK || session == nil {
		t.Fatalf("verify: %d %s", ok.Code, ok.Body.String())
	}
	if got := authStatusCode(h, session); got != http.StatusOK {
		t.Errorf("session after code: %d; want 200", got)
	}
	// The challenge is spent.
	mustExec(t, db, `UPDATE user_totp SET last_step = 0`)
	if got := verify(h, codeAt(t, secret, time.Now()), c); got.Code != http.StatusUnauthorized {
		t.Errorf("reused challenge: %d; want 401", got.Code)
	}
}

func TestTOTP_magicLinkNeedsCode(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, _ := enrol(t, h, db, "u1", "a@example.com")
	seedMagicToken(t, db, "magictoken", "u1", time.Now().Add(time.Minute))

	rec := httptest.NewRecorder()
	h.VerifyMagicLink(rec, httptest.NewRequest(http.MethodGet, "/v1/auth/magic-link/verify?token=magictoken", nil))
	if loc := rec.Header().Get("Location"); !strings.HasSuffix(loc, "/admin/login?step=totp") {
		t.Fatalf("redirect = %q; want the code step", loc)
	}
	if cookieNamed(rec, sessionName) != nil {
		t.Fatal("a login link alone must not create a session")
	}
	c := cookieNamed(rec, challengeName)
	if c == nil {
		t.Fatal("no challenge cookie")
	}
	if got := verify(h, codeAt(t, secret, time.Now()), c); got.Code != http.StatusOK || cookieNamed(got, sessionName) == nil {
		t.Fatalf("verify: %d %s", got.Code, got.Body.String())
	}
}

func TestTOTP_passwordResetNeedsCode(t *testing.T) {
	h, db := newTestHandlerDB(t)
	_, _, oldSession := enrol(t, h, db, "u1", "a@example.com")
	stale := challenge(t, h, "a@example.com")
	seedResetToken(t, db, "resettoken", "u1", time.Now().Add(time.Hour))

	rec := httptest.NewRecorder()
	h.ResetPassword(rec, resetReq("resettoken", "a-new-password"))
	if rec.Code != http.StatusOK || decodeBody(t, rec)["totp_required"] != true {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body.String())
	}
	if cookieNamed(rec, sessionName) != nil {
		t.Fatal("a reset link alone must not create a session")
	}
	if cookieNamed(rec, challengeName) == nil {
		t.Fatal("no challenge cookie")
	}
	if n := queryInt(t, db, `SELECT COUNT(*) FROM sessions WHERE user_id = 'u1'`); n != 0 {
		t.Errorf("sessions after reset = %d; want 0", n)
	}
	if got := authStatusCode(h, oldSession); got != http.StatusUnauthorized {
		t.Errorf("old session: %d; want 401", got)
	}
	// A challenge opened with the old password is gone.
	if got := verify(h, "000000", stale); got.Code != http.StatusUnauthorized {
		t.Errorf("challenge from before the reset: %d; want 401", got.Code)
	}
}

func TestTOTP_codeCannotBeReused(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, _ := enrol(t, h, db, "u1", "a@example.com")
	code := codeAt(t, secret, time.Now())

	if got := verify(h, code, challenge(t, h, "a@example.com")); got.Code != http.StatusOK {
		t.Fatalf("first use: %d %s", got.Code, got.Body.String())
	}
	got := verify(h, code, challenge(t, h, "a@example.com"))
	if got.Code != http.StatusBadRequest || cookieNamed(got, sessionName) != nil {
		t.Errorf("replay: %d; want 400 and no session", got.Code)
	}
}

func TestTOTP_expiredCodeAndChallenge(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, _ := enrol(t, h, db, "u1", "a@example.com")
	c := challenge(t, h, "a@example.com")

	old := codeAt(t, secret, time.Now().Add(-5*time.Minute))
	if got := verify(h, old, c); got.Code != http.StatusBadRequest {
		t.Errorf("old code: %d; want 400", got.Code)
	}
	mustExec(t, db, `UPDATE login_challenges SET expires_at = ?`,
		time.Now().UTC().Add(-time.Second).Format(time.RFC3339))
	got := verify(h, codeAt(t, secret, time.Now()), c)
	if got.Code != http.StatusUnauthorized || cookieNamed(got, sessionName) != nil {
		t.Errorf("expired challenge: %d; want 401 and no session", got.Code)
	}
	if got := verify(h, codeAt(t, secret, time.Now())); got.Code != http.StatusUnauthorized {
		t.Errorf("no challenge cookie: %d; want 401", got.Code)
	}
}

func TestTOTP_archivedUserCannotFinishSignIn(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, _ := enrol(t, h, db, "u1", "a@example.com")
	c := challenge(t, h, "a@example.com")
	mustExec(t, db, `UPDATE users SET archived_at = '2026-01-01T00:00:00Z' WHERE id = 'u1'`)

	if got := verify(h, codeAt(t, secret, time.Now()), c); got.Code != http.StatusUnauthorized {
		t.Errorf("archived: %d; want 401", got.Code)
	}
}

func TestTOTP_recoveryCodeWorksOnce(t *testing.T) {
	h, db := newTestHandlerDB(t)
	_, codes, _ := enrol(t, h, db, "u1", "a@example.com")
	if len(codes) != 10 || len(codes[0]) != 11 {
		t.Fatalf("recovery codes = %v", codes)
	}
	if n := queryInt(t, db, `SELECT COUNT(*) FROM totp_recovery_codes WHERE code_hash IN (?, ?)`,
		codes[0], strings.ReplaceAll(codes[0], "-", "")); n != 0 {
		t.Fatal("recovery codes must not be stored in the clear")
	}

	// Typed the way people type: lower case, no dash.
	typed := strings.ToLower(strings.ReplaceAll(codes[0], "-", ""))
	if got := verify(h, typed, challenge(t, h, "a@example.com")); got.Code != http.StatusOK {
		t.Fatalf("recovery code: %d %s", got.Code, got.Body.String())
	}
	if got := verify(h, codes[0], challenge(t, h, "a@example.com")); got.Code != http.StatusBadRequest {
		t.Errorf("used recovery code: %d; want 400", got.Code)
	}
}

func TestTOTP_guessesAreCappedPerAccount(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, _ := enrol(t, h, db, "u1", "a@example.com")
	wrong := wrongCode(t, secret)

	// New challenges do not buy new guesses.
	for i := range 10 {
		if got := verify(h, wrong, challenge(t, h, "a@example.com")); got.Code != http.StatusBadRequest {
			t.Fatalf("guess %d: %d; want 400", i+1, got.Code)
		}
	}
	got := verify(h, codeAt(t, secret, time.Now()), challenge(t, h, "a@example.com"))
	if got.Code != http.StatusTooManyRequests || cookieNamed(got, sessionName) != nil {
		t.Fatalf("locked account: %d; want 429 and no session", got.Code)
	}

	expireLock(t, db)
	if got := verify(h, codeAt(t, secret, time.Now()), challenge(t, h, "a@example.com")); got.Code != http.StatusOK {
		t.Errorf("after the lock: %d %s", got.Code, got.Body.String())
	}
	if n := queryInt(t, db, `SELECT attempts FROM user_totp`); n != 0 {
		t.Errorf("attempts after success = %d; want 0", n)
	}
}

func expireLock(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, `UPDATE user_totp SET locked_until = ?`,
		time.Now().UTC().Add(-time.Second).Format(time.RFC3339))
}

// Without a growing lock, ten guesses per quarter hour add up to better than even
// odds within a year.
func TestTOTP_lockGrowsWithEveryTenWrongCodes(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, _ := enrol(t, h, db, "u1", "a@example.com")
	wrong := wrongCode(t, secret)

	for round, want := range []time.Duration{
		15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour,
		8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour,
	} {
		for i := range 10 {
			if got := verify(h, wrong, challenge(t, h, "a@example.com")); got.Code != http.StatusBadRequest {
				t.Fatalf("round %d, guess %d: %d; want 400", round+1, i+1, got.Code)
			}
		}
		var until string
		if err := db.QueryRow(`SELECT locked_until FROM user_totp`).Scan(&until); err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339, until)
		if err != nil {
			t.Fatal(err)
		}
		if got := time.Until(at); got > want || got < want-time.Minute {
			t.Fatalf("round %d: locked for %v; want %v", round+1, got, want)
		}
		if got := verify(h, wrong, challenge(t, h, "a@example.com")); got.Code != http.StatusTooManyRequests {
			t.Fatalf("round %d: while locked: %d; want 429", round+1, got.Code)
		}
		expireLock(t, db)
	}
}

// The lock must not let whoever holds the password shut the owner out.
func TestTOTP_recoveryCodeWorksWhileLocked(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, codes, _ := enrol(t, h, db, "u1", "a@example.com")
	wrong := wrongCode(t, secret)
	for range 10 {
		verify(h, wrong, challenge(t, h, "a@example.com"))
	}
	got := verify(h, codes[0], challenge(t, h, "a@example.com"))
	if got.Code != http.StatusOK || cookieNamed(got, sessionName) == nil {
		t.Fatalf("recovery code while locked: %d %s", got.Code, got.Body.String())
	}
	if got := verify(h, codeAt(t, secret, time.Now().Add(30*time.Second)), challenge(t, h, "a@example.com")); got.Code != http.StatusOK {
		t.Errorf("authenticator code after it: %d; want the lock lifted", got.Code)
	}
}

func TestTOTP_secretStoredEncrypted(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, _ := enrol(t, h, db, "u1", "a@example.com")
	var enc string
	if err := db.QueryRow(`SELECT secret_enc FROM user_totp WHERE user_id = 'u1'`).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(enc, secret) {
		t.Error("secret stored in the clear")
	}
}

func TestTOTP_enableEndsOtherSessions(t *testing.T) {
	h, db := newTestHandlerDB(t)
	seedPasswordUser(t, db, "u1", "a@example.com", totpPassword, 1)
	other := signInSession(t, h, "a@example.com")
	current := signInSession(t, h, "a@example.com")

	rec := httptest.NewRecorder()
	h.RequireAuth(h.SetupTOTP)(rec, jsonReq("/setup", `{"password":"`+totpPassword+`"}`, current))
	secret := decodeBody(t, rec)["secret"].(string)

	// Until it is confirmed, nothing changes at sign-in.
	signInSession(t, h, "a@example.com")

	rec = httptest.NewRecorder()
	h.RequireAuth(h.EnableTOTP)(rec, jsonReq("/enable", `{"code":"`+wrongCode(t, secret)+`"}`, current))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong code: %d; want 400", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.RequireAuth(h.EnableTOTP)(rec, jsonReq("/enable", `{"code":"`+codeAt(t, secret, time.Now())+`"}`, current))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body.String())
	}
	if got := authStatusCode(h, other); got != http.StatusUnauthorized {
		t.Errorf("other session: %d; want 401", got)
	}
	if got := authStatusCode(h, current); got != http.StatusOK {
		t.Errorf("current session: %d; want 200", got)
	}
}

func TestTOTP_setupNeedsReconfirmation(t *testing.T) {
	h, db := newTestHandlerDB(t)
	seedPasswordUser(t, db, "u1", "a@example.com", totpPassword, 1)
	session := signInSession(t, h, "a@example.com")
	setup := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.RequireAuth(h.SetupTOTP)(rec, jsonReq("/setup", body, session))
		return rec
	}

	for _, body := range []string{`{}`, `{"password":"not-the-password"}`} {
		if got := setup(body); got.Code != http.StatusBadRequest {
			t.Errorf("setup %s: %d; want 400", body, got.Code)
		}
	}
	if n := queryInt(t, db, `SELECT COUNT(*) FROM user_totp`); n != 0 {
		t.Fatalf("enrolments = %d; want 0", n)
	}
	h.SetDemoMode(true)
	if got := setup(`{"password":"` + totpPassword + `"}`); got.Code != http.StatusForbidden {
		t.Errorf("demo: %d; want 403", got.Code)
	}
}

func TestTOTP_setupWithoutPasswordNeedsFreshSignIn(t *testing.T) {
	h, db := newTestHandlerDB(t)
	mustExec(t, db, `INSERT INTO users (id,email,name,iana_timezone) VALUES ('u1','a@example.com','A','UTC')`)
	seedMagicToken(t, db, "magictoken", "u1", time.Now().Add(time.Minute))
	rec := httptest.NewRecorder()
	h.VerifyMagicLink(rec, httptest.NewRequest(http.MethodGet, "/verify?token=magictoken", nil))
	session := cookieNamed(rec, sessionName)
	if session == nil {
		t.Fatal("no session")
	}
	setup := func() int {
		rec := httptest.NewRecorder()
		h.RequireAuth(h.SetupTOTP)(rec, jsonReq("/setup", `{}`, session))
		return rec.Code
	}

	if got := setup(); got != http.StatusOK {
		t.Errorf("fresh session: %d; want 200", got)
	}
	mustExec(t, db, `UPDATE sessions SET created_at = ?`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano))
	if got := setup(); got != http.StatusForbidden {
		t.Errorf("old session: %d; want 403", got)
	}
}

func TestTOTP_cannotReplaceWithoutTurningOff(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, session := enrol(t, h, db, "u1", "a@example.com")

	rec := httptest.NewRecorder()
	h.RequireAuth(h.SetupTOTP)(rec, jsonReq("/setup", `{"password":"`+totpPassword+`"}`, session))
	if rec.Code != http.StatusConflict {
		t.Errorf("setup while on: %d; want 409", rec.Code)
	}
	if got := verify(h, codeAt(t, secret, time.Now()), challenge(t, h, "a@example.com")); got.Code != http.StatusOK {
		t.Errorf("the original secret must still work: %d", got.Code)
	}
}

func TestTOTP_disableNeedsCode(t *testing.T) {
	h, db := newTestHandlerDB(t)
	secret, _, session := enrol(t, h, db, "u1", "a@example.com")
	disable := func(code string) int {
		rec := httptest.NewRecorder()
		h.RequireAuth(h.DisableTOTP)(rec, jsonReq("/disable", `{"code":"`+code+`"}`, session))
		return rec.Code
	}

	for _, code := range []string{"", wrongCode(t, secret), "AAAAA-AAAAA"} {
		if got := disable(code); got != http.StatusBadRequest {
			t.Errorf("disable %q: %d; want 400", code, got)
		}
	}
	if got := disable(codeAt(t, secret, time.Now())); got != http.StatusOK {
		t.Fatalf("disable: %d", got)
	}
	if n := queryInt(t, db, `SELECT COUNT(*) FROM totp_recovery_codes`); n != 0 {
		t.Errorf("recovery codes left = %d; want 0", n)
	}
	signInSession(t, h, "a@example.com")
}

func TestTOTP_apiKeyCannotManage(t *testing.T) {
	h, _, apiKey, _ := setupWorkspaceWithDB(t)
	for name, fn := range map[string]http.HandlerFunc{
		"setup": h.SetupTOTP, "enable": h.EnableTOTP, "disable": h.DisableTOTP,
	} {
		req := jsonReq("/"+name, `{"code":"123456"}`)
		req.Header.Set("X-API-Key", apiKey)
		rec := httptest.NewRecorder()
		h.RequireAuth(fn)(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s with API key: %d; want 403", name, rec.Code)
		}
	}
}

func TestTOTP_otherRevocationsDropChallenges(t *testing.T) {
	h, db := newTestHandlerDB(t)
	_, _, session := enrol(t, h, db, "u1", "a@example.com")

	steps := map[string]func(){
		"revoke all": func() {
			rec := httptest.NewRecorder()
			h.RequireAuth(h.RevokeAllSessions)(rec, jsonReq("/revoke-all", ``, session))
		},
		"change password": func() {
			rec := httptest.NewRecorder()
			h.RequireAuth(h.ChangePassword)(rec, jsonReq("/password",
				`{"current_password":"`+totpPassword+`","new_password":"`+totpPassword+`"}`, session))
		},
	}
	for name, revoke := range steps {
		c := challenge(t, h, "a@example.com")
		revoke()
		if got := verify(h, "000000", c); got.Code != http.StatusUnauthorized {
			t.Errorf("%s: pending challenge: %d; want 401", name, got.Code)
		}
	}
}

// A copy of the database alone must not be enough to search for recovery codes.
func TestTOTP_recoveryCodeHashNeedsTheVaultKey(t *testing.T) {
	h, db := newTestHandlerDB(t)
	_, codes, _ := enrol(t, h, db, "u1", "a@example.com")
	plain := strings.ReplaceAll(codes[0], "-", "")
	sum := sha256.Sum256([]byte(plain))
	if n := queryInt(t, db, `SELECT COUNT(*) FROM totp_recovery_codes WHERE code_hash = ?`,
		hex.EncodeToString(sum[:])); n != 0 {
		t.Fatal("recovery codes are stored as a bare SHA-256")
	}
}

func TestTOTP_pendingEnrolmentDroppedAfterTenWrongCodes(t *testing.T) {
	h, db := newTestHandlerDB(t)
	seedPasswordUser(t, db, "u1", "a@example.com", totpPassword, 1)
	session := signInSession(t, h, "a@example.com")
	rec := httptest.NewRecorder()
	h.RequireAuth(h.SetupTOTP)(rec, jsonReq("/v1/users/me/totp/setup", `{"password":"`+totpPassword+`"}`, session))
	secret := decodeBody(t, rec)["secret"].(string)

	enable := func(code string) int {
		rec := httptest.NewRecorder()
		h.RequireAuth(h.EnableTOTP)(rec, jsonReq("/v1/users/me/totp/enable", `{"code":"`+code+`"}`, session))
		return rec.Code
	}
	for i := range 10 {
		if got := enable(wrongCode(t, secret)); got != http.StatusBadRequest {
			t.Fatalf("guess %d: %d; want 400", i+1, got)
		}
	}
	if got := enable(codeAt(t, secret, time.Now())); got != http.StatusConflict {
		t.Errorf("after ten wrong codes: %d; want 409", got)
	}
}
