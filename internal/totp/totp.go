// Package totp implements time-based one-time passwords (RFC 6238) with the
// parameters every authenticator app supports: HMAC-SHA1, 6 digits, 30 seconds.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- HMAC-SHA1 is what RFC 6238 and authenticator apps use
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	digits    = 6
	period    = 30 // seconds per time step
	secretLen = 20 // bytes, the HMAC-SHA1 key size RFC 4226 recommends
	// skew is how many steps either side of the current one are accepted, to
	// tolerate a phone clock that drifts and a code typed as it rolls over.
	skew = 1
)

var encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a random shared secret, base32-encoded as authenticator
// apps expect it.
func NewSecret() (string, error) {
	b := make([]byte, secretLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return encoding.EncodeToString(b), nil
}

// Code returns the code for secret at time t.
func Code(secret string, t time.Time) (string, error) {
	key, err := encoding.DecodeString(secret)
	if err != nil {
		return "", fmt.Errorf("totp: decode secret: %w", err)
	}
	return hotp(key, step(t)), nil
}

// Verify reports whether code is valid for secret at time t, and the time step it
// matched. A code stays valid for longer than one request, so the caller has to
// remember that step and refuse it (and any earlier one) afterwards.
func Verify(secret, code string, t time.Time) (matched int64, ok bool) {
	key, err := encoding.DecodeString(secret)
	if err != nil || len(code) != digits {
		return 0, false
	}
	now := step(t)
	for s := now - skew; s <= now+skew; s++ {
		if subtle.ConstantTimeCompare([]byte(hotp(key, s)), []byte(code)) == 1 {
			matched, ok = s, true
		}
	}
	return matched, ok
}

// URL returns the otpauth:// URI an authenticator app reads from a QR code.
func URL(issuer, account, secret string) string {
	// The colon separates issuer from account in the label, so neither may hold one.
	issuer = strings.ReplaceAll(issuer, ":", "")
	account = strings.ReplaceAll(account, ":", "")
	// QueryEscape so an "&" cannot end the parameter; %20 because some apps show "+".
	q := "secret=" + secret + "&issuer=" + strings.ReplaceAll(url.QueryEscape(issuer), "+", "%20")
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) + "?" + q
}

func step(t time.Time) int64 { return t.Unix() / period }

// hotp is RFC 4226: an HMAC over the counter, truncated to six decimal digits.
func hotp(key []byte, counter int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter)) // #nosec G115 -- Unix time steps are positive
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000)
}
