package main

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/calnode/calnode/internal/db"
)

func TestResetTOTP(t *testing.T) {
	database, err := db.Open("sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO users (id,email,name,iana_timezone) VALUES ('u1','a@example.com','A','UTC')`,
		`INSERT INTO user_totp (user_id, secret_enc, confirmed_at) VALUES ('u1', 'x', '2026-01-01T00:00:00Z')`,
		`INSERT INTO totp_recovery_codes (user_id, code_hash) VALUES ('u1', 'h')`,
	} {
		if _, err := database.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := resetTOTP(database, "nobody@example.com"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("unknown email: err = %v; want ErrNoRows", err)
	}
	if removed, err := resetTOTP(database, "a@example.com"); err != nil || !removed {
		t.Fatalf("reset: removed=%v err=%v", removed, err)
	}
	var codes int
	if err := database.QueryRow(`SELECT COUNT(*) FROM totp_recovery_codes`).Scan(&codes); err != nil {
		t.Fatal(err)
	}
	if codes != 0 {
		t.Errorf("recovery codes left = %d; want 0", codes)
	}
	if removed, err := resetTOTP(database, "a@example.com"); err != nil || removed {
		t.Errorf("second reset: removed=%v err=%v; want false, nil", removed, err)
	}
}
