package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/calnode/calnode/internal/config"
	"github.com/calnode/calnode/internal/db"
)

// runResetTOTP is invoked when the binary is called as:
//
//	calnode reset-totp <email>
//
// It turns off two-factor authentication for the named user, for when both the
// authenticator and the recovery codes are lost. The password is left alone; the
// user can set two-factor authentication up again after signing in.
func runResetTOTP(args []string) {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: calnode reset-totp <email>")
		os.Exit(1)
	}
	email := strings.TrimSpace(strings.ToLower(args[0]))

	cfg := config.Load()

	database, err := db.Open(cfg.DatabaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: failed to open database: %v\n", err)
		os.Exit(1)
	}
	defer database.Close()

	removed, err := resetTOTP(database, email)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fmt.Fprintf(os.Stderr, "error: no user found with email %q\n", email)
		os.Exit(1)
	case err != nil:
		fmt.Fprintf(os.Stderr, "error: database update failed: %v\n", err)
		os.Exit(1)
	case !removed:
		fmt.Printf("two-factor authentication was not set up for %s — nothing to do\n", email)
	default:
		fmt.Printf("two-factor authentication removed for %s — they can sign in without a code\n", email)
	}
}

// resetTOTP removes the user's enrolment; the recovery codes cascade with it. It
// returns sql.ErrNoRows for an unknown email.
func resetTOTP(database *sql.DB, email string) (removed bool, err error) {
	var userID string
	if err := database.QueryRow(`SELECT id FROM users WHERE email = ?`, email).Scan(&userID); err != nil {
		return false, err
	}
	res, err := database.Exec(`DELETE FROM user_totp WHERE user_id = ?`, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
