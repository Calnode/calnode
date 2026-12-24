package db_test

import (
	"os"
	"testing"

	"github.com/calnode/calnode/internal/db"
	"github.com/pressly/goose/v3"
)

// 00085 rebuilds calendar_connections: every column of an existing connection must survive,
// 'zoom' must be accepted and an unknown provider still rejected.
func TestMigrate_zoomCalendarKeepsConnections(t *testing.T) {
	database, err := db.Open("sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	goose.SetBaseFS(os.DirFS("."))
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(database, "migrations", 83); err != nil {
		t.Fatal(err)
	}
	const all = `SELECT id||'|'||user_id||'|'||provider||'|'||access_token_enc||'|'||refresh_token_enc||'|'||
		calendar_id||'|'||check_conflicts||'|'||is_destination||'|'||sync_token||'|'||channel_expires_at||'|'||
		created_at||'|'||expiry_at||'|'||account_kind||'|'||account_email||'|'||caldav_home_url
		FROM calendar_connections WHERE id = 'c1'`
	for _, q := range []string{
		`INSERT INTO users (id,email,name) VALUES ('owner','owner@example.com','Owner')`,
		`INSERT INTO calendar_connections VALUES ('c1','owner','caldav','tok','ref','cal',0,1,'sync','chan','made','exp','kind','mail','home')`,
	} {
		if _, err := database.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	var before, after string
	if err := database.QueryRow(all).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(database); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(all).Scan(&after); err != nil || after != before {
		t.Fatalf("connection after migrating = %q (%v); want %q", after, err, before)
	}

	add := `INSERT INTO calendar_connections (id,user_id,provider,access_token_enc,calendar_id) VALUES (?,'owner',?,'','x')`
	if _, err := database.Exec(add, "c2", "zoom"); err != nil {
		t.Errorf("zoom connection rejected: %v", err)
	}
	if _, err := database.Exec(add, "c3", "carrier-pigeon"); err == nil {
		t.Error("unknown provider accepted; want the CHECK to reject it")
	}

	goose.SetBaseFS(os.DirFS("."))
	if err := goose.DownTo(database, "migrations", 83); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := database.QueryRow(`SELECT COUNT(*) FROM calendar_connections`).Scan(&left); err != nil || left != 1 {
		t.Errorf("connections after rolling back = %d (%v); want only the CalDAV one", left, err)
	}
}
