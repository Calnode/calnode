package db_test

import (
	"testing"

	"github.com/calnode/calnode/internal/db"
)

// Every table that refers to a booking needs an index that starts with that column. Without
// one, deleting a booking reads the whole table to find the rows that hang on it.
func TestBookingChildren_areIndexed(t *testing.T) {
	database, err := db.Open("sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.Migrate(database); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Query(`
		SELECT m.name, EXISTS (
			SELECT 1 FROM pragma_index_list(m.name) i JOIN pragma_index_info(i.name) c
			WHERE i.partial = 0 AND c.seqno = 0 AND c.name = f."from")
		FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table' AND f."table" = 'bookings'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tables := 0
	for rows.Next() {
		var table string
		var indexed bool
		if err := rows.Scan(&table, &indexed); err != nil {
			t.Fatal(err)
		}
		tables++
		t.Logf("%s: indexed = %v", table, indexed)
		if !indexed {
			t.Errorf("%s has no index on its booking", table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if tables < 5 {
		t.Errorf("found %d tables that refer to a booking, want at least 5", tables)
	}
}
