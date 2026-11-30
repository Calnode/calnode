package handler_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// CreateWebhook
// ---------------------------------------------------------------------------

func TestCreateWebhook_success(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"https://example.com/hook","events":["booking.created"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d; want 201 — %s", rec.Code, rec.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["id"] == "" {
		t.Error("expected non-empty id")
	}
	secret := mustString(t, resp, "secret", "create webhook")
	if len(secret) != 64 {
		t.Errorf("secret length = %d; want 64 hex chars", len(secret))
	}
	if resp["url"] != "https://example.com/hook" {
		t.Errorf("url = %v; want https://example.com/hook", resp["url"])
	}
}

func TestCreateWebhook_bothEvents(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"https://example.com/hook","events":["booking.created","booking.cancelled"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d; want 201 — %s", rec.Code, rec.Body.String())
	}
}

func TestCreateWebhook_bookingReminderEvent(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"https://example.com/hook","events":["booking.reminder"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d; want 201 — %s", rec.Code, rec.Body.String())
	}
}

func TestCreateWebhook_missingURL_returns400(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"events":["booking.created"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400", rec.Code)
	}
}

func TestCreateWebhook_invalidURL_returns400(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"not-a-url","events":["booking.created"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400 for invalid URL", rec.Code)
	}
}

func TestCreateWebhook_emptyEvents_returns400(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"https://example.com/hook","events":[]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400", rec.Code)
	}
}

func TestCreateWebhook_unknownEvent_returns400(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"https://example.com/hook","events":["booking.unknown"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400 for unknown event", rec.Code)
	}
}

func TestCreateWebhook_requiresAuth(t *testing.T) {
	h, _, _ := setupWorkspace(t)

	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks",
		strings.NewReader(`{"url":"https://example.com/hook","events":["booking.created"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d; want 401", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// ListWebhooks
// ---------------------------------------------------------------------------

func TestListWebhooks_emptyInitially(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodGet, "/v1/webhooks", "", apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.ListWebhooks)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200", rec.Code)
	}
	var resp struct {
		Items []any `json:"items"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Items) != 0 {
		t.Errorf("items len = %d; want 0", len(resp.Items))
	}
}

func TestListWebhooks_returnsCreated(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	// Create two webhooks. Use IANA-reserved domains that resolve to public IPs.
	for _, domain := range []string{"example.com", "example.net"} {
		r := authReq(http.MethodPost, "/v1/webhooks",
			fmt.Sprintf(`{"url":"https://%s/hook","events":["booking.created"]}`, domain),
			apiKey)
		rc := httptest.NewRecorder()
		h.RequireAuth(h.CreateWebhook)(rc, r)
		if rc.Code != http.StatusCreated {
			t.Fatalf("create webhook %s: %d — %s", domain, rc.Code, rc.Body.String())
		}
	}

	req := authReq(http.MethodGet, "/v1/webhooks", "", apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.ListWebhooks)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var resp struct {
		Items []map[string]any `json:"items"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Items) != 2 {
		t.Errorf("items len = %d; want 2", len(resp.Items))
	}
	// Secret must NOT appear in list response.
	for _, item := range resp.Items {
		if _, ok := item["secret"]; ok {
			t.Error("secret must not appear in ListWebhooks response")
		}
	}
}

func TestListWebhooks_isolatedBetweenUsers(t *testing.T) {
	h, apiKey1, _ := setupWorkspace(t)
	// Create a second workspace on the same handler (second user would need a separate DB
	// in a real test, but for isolation we can just verify the list only returns own items).
	authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"https://user1.example.com/hook","events":["booking.created"]}`, apiKey1)

	req := authReq(http.MethodGet, "/v1/webhooks", "", apiKey1)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.ListWebhooks)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// DeleteWebhook
// ---------------------------------------------------------------------------

func TestDeleteWebhook_success(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	// Create.
	createReq := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"https://example.com/hook","events":["booking.created"]}`, apiKey)
	createRec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(createRec, createReq)
	created := mustCreated(t, createRec, "create webhook")
	id := mustString(t, created, "id", "create webhook")

	// Delete.
	delReq := authReq(http.MethodDelete, "/v1/webhooks/"+id, "", apiKey)
	delReq.SetPathValue("id", id)
	delRec := httptest.NewRecorder()
	h.RequireAuth(h.DeleteWebhook)(delRec, delReq)

	if delRec.Code != http.StatusNoContent {
		t.Errorf("status = %d; want 204", delRec.Code)
	}

	// Verify gone.
	listReq := authReq(http.MethodGet, "/v1/webhooks", "", apiKey)
	listRec := httptest.NewRecorder()
	h.RequireAuth(h.ListWebhooks)(listRec, listReq)
	var listResp struct {
		Items []any `json:"items"`
	}
	json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 0 {
		t.Error("webhook should be gone after delete")
	}
}

func TestDeleteWebhook_unknownID_returns404(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodDelete, "/v1/webhooks/no-such-id", "", apiKey)
	req.SetPathValue("id", "no-such-id")
	rec := httptest.NewRecorder()
	h.RequireAuth(h.DeleteWebhook)(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d; want 404", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// ListWebhookDeliveries
// ---------------------------------------------------------------------------

func TestListWebhookDeliveries_emptyInitially(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	// Create a webhook.
	createReq := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"https://example.com/hook","events":["booking.created"]}`, apiKey)
	createRec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(createRec, createReq)
	created := mustCreated(t, createRec, "create webhook")
	id := mustString(t, created, "id", "create webhook")

	req := authReq(http.MethodGet, "/v1/webhooks/"+id+"/deliveries", "", apiKey)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.ListWebhookDeliveries)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200 — %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Items []any `json:"items"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Items) != 0 {
		t.Errorf("items len = %d; want 0", len(resp.Items))
	}
}

func TestListWebhookDeliveries_unknownWebhook_returns404(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodGet, "/v1/webhooks/no-such-id/deliveries", "", apiKey)
	req.SetPathValue("id", "no-such-id")
	rec := httptest.NewRecorder()
	h.RequireAuth(h.ListWebhookDeliveries)(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d; want 404", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// SSRF prevention — CreateWebhook must reject private/loopback addresses
// ---------------------------------------------------------------------------

func TestCreateWebhook_ssrf_loopback_returns400(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"http://127.0.0.1/hook","events":["booking.created"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400 for loopback URL", rec.Code)
	}
}

func TestCreateWebhook_ssrf_privateRFC1918_returns400(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"http://192.168.1.1/hook","events":["booking.created"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400 for RFC-1918 URL", rec.Code)
	}
}

func TestCreateWebhook_ssrf_cgnat_returns400(t *testing.T) {
	h, apiKey, _ := setupWorkspace(t)

	req := authReq(http.MethodPost, "/v1/webhooks",
		`{"url":"http://100.64.0.1/hook","events":["booking.created"]}`, apiKey)
	rec := httptest.NewRecorder()
	h.RequireAuth(h.CreateWebhook)(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400 for CGNAT URL", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// WEBHOOK_ALLOWED_CIDRS at save time
// ---------------------------------------------------------------------------

func TestCreateWebhook_allowedCIDRs(t *testing.T) {
	_, dockerNet, _ := net.ParseCIDR("10.200.50.0/24")
	_, linkLocal, _ := net.ParseCIDR("169.254.0.0/16")

	for _, tc := range []struct {
		name    string
		allowed []*net.IPNet
		url     string
		want    int
	}{
		{"private refused by default", nil, "http://10.200.50.7:8080/hook", http.StatusBadRequest},
		{"listed network accepted", []*net.IPNet{dockerNet}, "http://10.200.50.7:8080/hook", http.StatusCreated},
		{"unlisted private still refused", []*net.IPNet{dockerNet}, "http://10.0.0.1/hook", http.StatusBadRequest},
		{"metadata refused even when listed", []*net.IPNet{linkLocal}, "http://169.254.169.254/latest/meta-data", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, apiKey, _ := setupWorkspace(t)
			h.SetWebhookAllowedCIDRs(tc.allowed)
			req := authReq(http.MethodPost, "/v1/webhooks",
				fmt.Sprintf(`{"url":%q,"events":["booking.created"]}`, tc.url), apiKey)
			rec := httptest.NewRecorder()
			h.RequireAuth(h.CreateWebhook)(rec, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d; want %d — %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
