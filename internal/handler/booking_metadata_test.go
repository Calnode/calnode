package handler_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/handler"
	"github.com/calnode/calnode/internal/webhook"
)

// postBookingWithMetadata posts a booking for slug at startAt, adding `"metadata": <metadata>`
// to the body unless metadata is empty.
func postBookingWithMetadata(h *handler.Handler, slug string, startAt time.Time, metadata string) *httptest.ResponseRecorder {
	extra := ""
	if metadata != "" {
		extra = `, "metadata": ` + metadata
	}
	body := fmt.Sprintf(`{"event_type_slug": %q, "start_at": %q, "name": "Ada", "email": "ada@example.com", "timezone": "UTC"%s}`,
		slug, startAt.UTC().Format(time.RFC3339), extra)
	req := httptest.NewRequest(http.MethodPost, "/v1/bookings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.CreateBooking(rec, req)
	return rec
}

// metadataSlot is a whole hour three days out, inside seedFullAvailability's schedule.
func metadataSlot(hoursLater int) time.Time {
	return time.Now().UTC().Truncate(time.Hour).Add(72*time.Hour + time.Duration(hoursLater)*time.Hour)
}

// An API caller sending bad metadata gets a 400 that says what is wrong, and no booking.
func TestCreateBooking_rejectsInvalidMetadata(t *testing.T) {
	h, database, apiKey, _ := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)

	for _, tc := range []struct{ metadata, want string }{
		{`["utm_source"]`, "metadata must be a JSON object"},
		{`{"utm_source":1}`, `metadata value for \"utm_source\" must be a string`},
		{`{"UTM_SOURCE":"x"}`, `metadata key \"UTM_SOURCE\" must be 1-40 characters of a-z, 0-9 and _`},
		{`{"utm_source":"` + strings.Repeat("x", 501) + `"}`, `metadata value for \"utm_source\" must be at most 500 characters`},
	} {
		rec := postBookingWithMetadata(h, slug, metadataSlot(0), tc.metadata)
		mustStatus(t, rec, http.StatusBadRequest, "create with metadata "+tc.metadata[:min(len(tc.metadata), 30)])
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("metadata %s: body = %s; want it to contain %s", tc.metadata[:min(len(tc.metadata), 30)], rec.Body.String(), tc.want)
		}
	}
	if n := countRows(t, database, `SELECT COUNT(*) FROM bookings`); n != 0 {
		t.Errorf("rejected requests created %d bookings", n)
	}
}

// The whole path: metadata posted to /v1/bookings is stored on the booking and reaches a
// webhook that selects the field as a JSON object, while a webhook on the default field
// set gets exactly the payload it got before the field existed.
func TestCreateBooking_metadataReachesSelectingWebhookOnly(t *testing.T) {
	h, database, apiKey, userID := setupWorkspaceWithDB(t)
	slug, _ := seedEventTypeHTTP(t, h, apiKey)
	ctx := context.Background()

	// Webhook rows written straight through the service: no URL validation (DNS) here,
	// and enqueue never reads the secret, so its own ephemeral key does not matter.
	whs, err := webhook.New(database, "")
	if err != nil {
		t.Fatalf("webhook.New: %v", err)
	}
	selecting, _, err := whs.Create(ctx, userID, "https://example.com/selecting", []string{"booking.created"})
	if err != nil {
		t.Fatalf("create selecting webhook: %v", err)
	}
	fields := []string{webhook.FieldID, webhook.FieldMetadata}
	if err := whs.Update(ctx, userID, selecting.ID, nil, &fields); err != nil {
		t.Fatalf("select fields: %v", err)
	}
	unconfigured, _, err := whs.Create(ctx, userID, "https://example.com/default", []string{"booking.created"})
	if err != nil {
		t.Fatalf("create default webhook: %v", err)
	}

	rec := postBookingWithMetadata(h, slug, metadataSlot(0), `{"utm_source":"linkedin","utm_campaign":"q1"}`)
	withID := mustString(t, mustCreated(t, rec, "create with metadata"), "id", "create with metadata")
	if strings.Contains(rec.Body.String(), "linkedin") {
		t.Errorf("the booking response must not echo metadata: %s", rec.Body.String())
	}
	rec = postBookingWithMetadata(h, slug, metadataSlot(1), `{}`)
	withoutID := mustString(t, mustCreated(t, rec, "create with empty metadata"), "id", "create with empty metadata")

	var stored sql.NullString
	if err := database.QueryRow(`SELECT metadata FROM bookings WHERE id = ?`, withID).Scan(&stored); err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	if want := `{"utm_campaign":"q1","utm_source":"linkedin"}`; stored.String != want {
		t.Errorf("stored metadata = %v; want %s", stored, want)
	}
	if err := database.QueryRow(`SELECT metadata FROM bookings WHERE id = ?`, withoutID).Scan(&stored); err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	if stored.Valid {
		t.Errorf("{} should store NULL, got %q", stored.String)
	}

	data := func(webhookID, bookingID string) map[string]any {
		t.Helper()
		var payload string
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			err := database.QueryRow(`SELECT payload FROM webhook_deliveries WHERE webhook_id = ? AND booking_id = ?`,
				webhookID, bookingID).Scan(&payload)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no delivery for webhook %s, booking %s: %v", webhookID, bookingID, err)
			}
		}
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
			t.Fatalf("decode payload %s: %v", payload, err)
		}
		return envelope.Data
	}

	got := data(selecting.ID, withID)
	meta, ok := got["metadata"].(map[string]any)
	if !ok || meta["utm_source"] != "linkedin" || meta["utm_campaign"] != "q1" || len(meta) != 2 {
		t.Errorf("selecting webhook metadata = %#v; want the posted object", got["metadata"])
	}
	if _, ok := data(selecting.ID, withoutID)["metadata"]; ok {
		t.Error("a booking without metadata must omit the field even when it is selected")
	}
	if _, ok := data(unconfigured.ID, withID)["metadata"]; ok {
		t.Error("the default field set must not include metadata")
	}
}
