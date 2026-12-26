package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/payments"
	"github.com/calnode/calnode/internal/worker"
)

// checkoutCompleted delivers a signed checkout.session.completed for b-pay.
func checkoutCompleted(t *testing.T, h *Handler) {
	t.Helper()
	body := `{"id":"evt_1","type":"checkout.session.completed","data":{"object":{"id":"cs_1",
		"payment_status":"paid","payment_intent":"pi_late","amount_total":5000,"currency":"usd",
		"metadata":{"booking_id":"b-pay"}}}}`
	now := time.Now().Unix()
	mac := hmac.New(sha256.New, []byte("whsec_test"))
	fmt.Fprintf(mac, "%d.%s", now, body)
	req := httptest.NewRequest(http.MethodPost, "/v1/stripe/webhook", strings.NewReader(body))
	req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", now, hex.EncodeToString(mac.Sum(nil))))
	rec := httptest.NewRecorder()
	h.StripeWebhook(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("webhook: %d - %s", rec.Code, rec.Body.String())
	}
}

// The worker releases an unpaid hold after 45 minutes. When the notification of a payment
// made in time arrives after that, the slot is free again and may belong to someone else,
// so the booking must stay cancelled, nothing may be confirmed, and the money goes back.
func TestStripeWebhook_paymentAfterHoldReleasedIsRefunded(t *testing.T) {
	h, database, _ := newRefundTestSetup(t)
	seedRefundAttendee(t, database)
	mail := &captureMailer{}
	h.SetMailer(mail, "https://book.example.com")

	refunded := lateRefundProvider(t, h)
	releaseUnpaidHoldByWorker(t, database)

	checkoutCompleted(t, h)
	checkoutCompleted(t, h) // a redelivery changes nothing

	select {
	case ref := <-refunded:
		if ref != "pi_late" {
			t.Errorf("refunded %q; want pi_late", ref)
		}
	case <-time.After(2 * time.Second):
		t.Error("the late payment was not refunded")
	}
	var status string
	var amount int
	if err := database.QueryRow(`SELECT status, amount_paid_cents FROM bookings WHERE id = 'b-pay'`).Scan(&status, &amount); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" || amount != 5000 {
		t.Errorf("booking = %s, %d paid; want cancelled with the 5000 recorded", status, amount)
	}
	if got := paymentStatus(t, database); got != "refunded" {
		t.Errorf("payment_status = %q; want refunded", got)
	}
	if got := mail.recipients(); len(got) != 0 {
		t.Errorf("mail sent to %v for a cancelled booking", got)
	}
	if len(refunded) != 0 {
		t.Error("the payment was refunded twice")
	}
}

// Recording the late payment and queueing its refund happen together. If the process stops
// before both are stored, the next delivery of the webhook must find the payment unrecorded
// and do it all again.
func TestStripeWebhook_latePaymentInterruptedIsRetried(t *testing.T) {
	h, database, _ := newRefundTestSetup(t)
	seedRefundAttendee(t, database)
	refunded := lateRefundProvider(t, h)
	releaseUnpaidHoldByWorker(t, database)

	// The refund cannot be queued: as good as stopping right before it.
	if _, err := database.Exec(`CREATE TRIGGER no_jobs BEFORE INSERT ON jobs BEGIN SELECT RAISE(ABORT, 'stopped'); END`); err != nil {
		t.Fatal(err)
	}
	checkoutCompleted(t, h)
	if _, err := database.Exec(`DROP TRIGGER no_jobs`); err != nil {
		t.Fatal(err)
	}
	if got := paymentStatus(t, database); got != "pending" || len(refunded) != 0 {
		t.Errorf("interrupted: payment_status = %q, %d refunds; want pending, 0", got, len(refunded))
	}

	checkoutCompleted(t, h)
	if got := paymentStatus(t, database); got != "refunded" || len(refunded) != 1 {
		t.Errorf("next delivery: payment_status = %q, %d refunds; want refunded, 1", got, len(refunded))
	}
}

// lateRefundProvider connects a fake Stripe that accepts refunds and reports each one.
func lateRefundProvider(t *testing.T, h *Handler) chan string {
	t.Helper()
	refunded := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		refunded <- r.PostForm.Get("payment_intent")
		_, _ = w.Write([]byte(`{"id":"re_test","status":"succeeded"}`))
	}))
	t.Cleanup(srv.Close)
	sc, err := payments.NewStripe("sk_test_x", "", "whsec_test")
	if err != nil {
		t.Fatal(err)
	}
	sc.SetAPIBase(srv.URL)
	h.SetPaymentProvider(sc)
	return refunded
}

// releaseUnpaidHoldByWorker makes b-pay an unpaid hold from an hour ago and lets the worker
// release it.
func releaseUnpaidHoldByWorker(t *testing.T, database *sql.DB) {
	t.Helper()
	if _, err := database.Exec(`UPDATE bookings SET payment_status = 'pending', payment_ref = '', created_at = ?
		WHERE id = 'b-pay'`, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	worker.New(database, nil, slog.Default()).Poll(context.Background())
}
