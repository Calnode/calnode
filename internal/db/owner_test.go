package db

import "testing"

func TestMigrate_givesAnOwnerlessInstanceItsOwner(t *testing.T) {
	database, err := Open("sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	// An instance claimed in the browser before the fix: admins, but no owner.
	// The earliest account was archived by a later admin in the meantime.
	if _, err := database.Exec(`
		INSERT INTO users (id, email, name, is_admin, created_at, archived_at) VALUES
			('gone',   'gone@example.com',   'Gone',   1, '2026-01-01T00:00:00Z', '2026-02-01T00:00:00Z'),
			('member', 'member@example.com', 'Member', 0, '2026-01-02T00:00:00Z', NULL),
			('first',  'first@example.com',  'First',  1, '2026-01-03T00:00:00Z', NULL),
			('second', 'second@example.com', 'Second', 1, '2026-01-04T00:00:00Z', NULL)`); err != nil {
		t.Fatal(err)
	}
	owners := func() (ids string) {
		t.Helper()
		if err := database.QueryRow(
			`SELECT COALESCE(group_concat(id), '') FROM users WHERE is_owner = 1`).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}

	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	if got := owners(); got != "first" {
		t.Fatalf("owners = %q; want the earliest active admin, %q", got, "first")
	}

	// An existing owner is never replaced or joined by a second one.
	if _, err := database.Exec(`UPDATE users SET is_owner = (id = 'second')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	if got := owners(); got != "second" {
		t.Errorf("owners = %q; want %q to stay the only owner", got, "second")
	}
}
