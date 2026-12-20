package booking_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/booking"
)

func TestEncodeMetadata_accepts(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"absent":       {"", ""},
		"null":         {"null", ""},
		"empty object": {"{}", ""},
		"utm values":   {`{"utm_source":"linkedin","utm_campaign":"q1"}`, `{"utm_campaign":"q1","utm_source":"linkedin"}`},
		"empty value":  {`{"gclid":""}`, `{"gclid":""}`},
		"no html escaping": {`{"landing_page":"https://example.com/?a=1&b=<2>"}`,
			`{"landing_page":"https://example.com/?a=1&b=<2>"}`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := booking.EncodeMetadata([]byte(tc.in))
			if err != nil {
				t.Fatalf("EncodeMetadata(%s): %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("EncodeMetadata(%s) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestEncodeMetadata_limits(t *testing.T) {
	keys := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = fmt.Sprintf(`"k%d":"v"`, i)
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	// 9 keys of 9 characters with 450-character values serialise to over 4096 bytes
	// while every single value stays within its own 500-character limit.
	big := func() string {
		parts := make([]string, 9)
		for i := range parts {
			parts[i] = fmt.Sprintf(`"key_%05d":%q`, i, strings.Repeat("x", 450))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}()

	if _, err := booking.EncodeMetadata([]byte(keys(20))); err != nil {
		t.Errorf("20 keys should be accepted: %v", err)
	}
	if _, err := booking.EncodeMetadata([]byte(`{"v":"` + strings.Repeat("é", 500) + `"}`)); err != nil {
		t.Errorf("a 500-character value should be accepted, counting characters not bytes: %v", err)
	}
	if _, err := booking.EncodeMetadata([]byte(`{"` + strings.Repeat("a", 40) + `":"v"}`)); err != nil {
		t.Errorf("a 40-character key should be accepted: %v", err)
	}

	for name, tc := range map[string]struct{ in, want string }{
		"array":            {`["a"]`, "metadata must be a JSON object"},
		"string":           {`"utm_source=x"`, "metadata must be a JSON object"},
		"malformed":        {`{"a":`, "metadata must be a JSON object"},
		"number value":     {`{"a":1}`, `metadata value for "a" must be a string`},
		"null value":       {`{"a":null}`, `metadata value for "a" must be a string`},
		"nested value":     {`{"a":{"b":"c"}}`, `metadata value for "a" must be a string`},
		"too many keys":    {keys(21), "metadata may have at most 20 keys"},
		"uppercase key":    {`{"UTM":"x"}`, `metadata key "UTM" must be 1-40 characters of a-z, 0-9 and _`},
		"dash in key":      {`{"utm-source":"x"}`, `metadata key "utm-source" must be 1-40 characters of a-z, 0-9 and _`},
		"empty key":        {`{"":"x"}`, `metadata key "" must be 1-40 characters of a-z, 0-9 and _`},
		"41-character key": {`{"` + strings.Repeat("a", 41) + `":"x"}`, `metadata key "` + strings.Repeat("a", 41) + `" must be 1-40 characters of a-z, 0-9 and _`},
		"long value":       {`{"a":"` + strings.Repeat("x", 501) + `"}`, `metadata value for "a" must be at most 500 characters`},
		"too big":          {big, "metadata must be at most 4096 bytes when serialized"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := booking.EncodeMetadata([]byte(tc.in))
			if err == nil || err.Error() != tc.want {
				t.Errorf("EncodeMetadata error = %v; want %q", err, tc.want)
			}
		})
	}
}

// Metadata is written with the booking and describes where it came from, not where it
// sits: reschedule, reassign and cancel update the same row and must leave it as it was.
func TestMetadata_storedOnCreateAndKeptThroughRescheduleReassignAndCancel(t *testing.T) {
	database := newTestDB(t)
	svc := booking.New(database)
	hostID := seedHost(t, database)
	etID := seedEventType(t, database, hostID)
	const meta = `{"utm_campaign":"q1","utm_source":"linkedin"}`

	stored := func(id string) sql.NullString {
		t.Helper()
		var v sql.NullString
		if err := database.QueryRow(`SELECT metadata FROM bookings WHERE id = ?`, id).Scan(&v); err != nil {
			t.Fatalf("read metadata: %v", err)
		}
		return v
	}

	b, err := svc.Create(context.Background(), booking.CreateParams{
		EventTypeID: etID, HostIDs: []string{hostID},
		StartAt: slot(9, 0), EndAt: slot(9, 30),
		Organizer: booking.Attendee{Name: "Alice", Email: "alice@example.com"},
		Metadata:  meta,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := stored(b.ID); got.String != meta {
		t.Fatalf("stored metadata = %v; want %s", got, meta)
	}
	if _, err := svc.Reschedule(context.Background(), b.ID, slot(10, 0), slot(10, 30), ""); err != nil {
		t.Fatalf("Reschedule: %v", err)
	}
	if got := stored(b.ID); got.String != meta {
		t.Errorf("metadata after reschedule = %v; want %s", got, meta)
	}
	if _, err := svc.ReassignHost(context.Background(), b.ID, seedHost(t, database)); err != nil {
		t.Fatalf("ReassignHost: %v", err)
	}
	if got := stored(b.ID); got.String != meta {
		t.Errorf("metadata after reassign = %v; want %s", got, meta)
	}
	if err := svc.CancelByID(context.Background(), b.ID, "no longer needed"); err != nil {
		t.Fatalf("CancelByID: %v", err)
	}
	if got := stored(b.ID); got.String != meta {
		t.Errorf("metadata after cancel = %v; want %s", got, meta)
	}

	plain, err := svc.Create(context.Background(), booking.CreateParams{
		EventTypeID: etID, HostIDs: []string{hostID},
		StartAt: slot(11, 0), EndAt: slot(11, 30),
		Organizer: booking.Attendee{Name: "Bob", Email: "bob@example.com"},
	})
	if err != nil {
		t.Fatalf("Create without metadata: %v", err)
	}
	if got := stored(plain.ID); got.Valid {
		t.Errorf("a booking without metadata should store NULL, got %q", got.String)
	}
}
