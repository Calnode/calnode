package db

import (
	"database/sql"
	"fmt"
	"log/slog"
)

// ensureOwner gives an instance without an owner one. The browser claim created the
// first account as an admin only, and without an owner nobody can grant or revoke
// admin or hand ownership over. The earliest active admin is that first account,
// unless it has been archived since. An instance that has an owner is left alone.
func ensureOwner(db *sql.DB) error {
	res, err := db.Exec(`
		UPDATE users SET is_owner = 1
		WHERE id = (SELECT id FROM users WHERE is_admin = 1 AND archived_at IS NULL
		            ORDER BY created_at, id LIMIT 1)
		  AND NOT EXISTS (SELECT 1 FROM users WHERE is_owner = 1)`)
	if err != nil {
		return fmt.Errorf("ensure owner: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		slog.Info("this instance had no owner; made its earliest admin the owner")
	}
	return nil
}
