package totp

import (
	"encoding/base32"
	"strings"
	"testing"
	"time"
)

// The SHA-1 vectors from RFC 6238 appendix B, cut to the last six of their eight digits.
func TestCode_rfc6238Vectors(t *testing.T) {
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("12345678901234567890"))
	for unix, want := range map[int64]string{
		59:          "287082",
		1111111109:  "081804",
		1111111111:  "050471",
		1234567890:  "005924",
		2000000000:  "279037",
		20000000000: "353130",
	} {
		got, err := Code(secret, time.Unix(unix, 0))
		if err != nil {
			t.Fatalf("t=%d: %v", unix, err)
		}
		if got != want {
			t.Errorf("t=%d: code = %s; want %s", unix, got, want)
		}
	}
}

func TestVerify_window(t *testing.T) {
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_015, 0)
	for offset, want := range map[time.Duration]bool{
		-60 * time.Second: false,
		-30 * time.Second: true,
		0:                 true,
		30 * time.Second:  true,
		60 * time.Second:  false,
	} {
		code, err := Code(secret, now.Add(offset))
		if err != nil {
			t.Fatal(err)
		}
		matched, ok := Verify(secret, code, now)
		if ok != want {
			t.Errorf("offset %v: ok = %v; want %v", offset, ok, want)
		}
		if ok && matched != now.Add(offset).Unix()/30 {
			t.Errorf("offset %v: matched step = %d", offset, matched)
		}
	}
	if _, ok := Verify(secret, "12345", now); ok {
		t.Error("a short code must not verify")
	}
	if _, ok := Verify("not base32!", "123456", now); ok {
		t.Error("an unreadable secret must not verify")
	}
}

func TestURL(t *testing.T) {
	got := URL("Acme: Studio", "a@example.com", "ABC")
	want := "otpauth://totp/Acme%20Studio:a@example.com?secret=ABC&issuer=Acme%20Studio"
	if got != want {
		t.Errorf("URL = %s; want %s", got, want)
	}
	if strings.Contains(URL("A&B", "a@example.com", "ABC"), "issuer=A&B") {
		t.Error("an ampersand in the issuer must be escaped in the query")
	}
}
