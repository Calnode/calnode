package handler

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/db"
	"github.com/calnode/calnode/internal/payments"
	"github.com/calnode/calnode/internal/worker"
)

func newRefundTestSetup(t *testing.T) (*Handler, *sql.DB, string) {
	t.Helper()
	database, err := db.Open("sqlite://:memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := db.Migrate(database); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	h := New(database, slog.Default())
	setupRec := httptest.NewRecorder()
	h.Setup(setupRec, httptest.NewRequest(http.MethodPost, "/v1/setup",
		strings.NewReader(`{"name":"Test Host","email":"host@example.com","timezone":"UTC"}`)))
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup: %d — %s", setupRec.Code, setupRec.Body.String())
	}
	var ownerID string
	if err := database.QueryRow(`SELECT id FROM users WHERE email='host@example.com'`).Scan(&ownerID); err != nil {
		t.Fatalf("owner lookup: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO event_types (id,user_id,slug,name,duration_minutes) VALUES ('et-pay',?,'et-pay','E',30)`, ownerID); err != nil {
		t.Fatalf("event type: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO bookings (id,event_type_id,host_id,start_at,end_at,status,payment_status,payment_ref)
		VALUES ('b-pay','et-pay',?,'2099-01-01T10:00:00Z','2099-01-01T10:30:00Z','confirmed','paid','pi_test_123')`, ownerID); err != nil {
		t.Fatalf("booking: %v", err)
	}
	return h, database, ownerID
}

func refundTestClient(t *testing.T, h *Handler, handler func(w http.ResponseWriter, r *http.Request)) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	sc, err := payments.NewStripe("sk_test_x", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sc.SetAPIBase(srv.URL)
	h.SetPaymentProvider(sc)
}

// TestRefundBookingPayment_claimsOnce proves two cancels for the same paid booking
// produce a single Stripe refund call: the conditional claim UPDATE lets exactly one
// claimant through, and the Stripe call carries an idempotency key.
func TestRefundBookingPayment_claimsOnce(t *testing.T) {
	h, database, _ := newRefundTestSetup(t)

	var calls atomic.Int32
	var idemKey string
	refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		idemKey = r.Header.Get("Idempotency-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"re_test","status":"succeeded"}`))
	})

	ctx := context.Background()
	h.refundBookingPayment(ctx, "b-pay")
	h.refundBookingPayment(ctx, "b-pay") // second cancel: must not hit Stripe again

	if calls.Load() != 1 {
		t.Fatalf("Stripe refund called %d times; want 1", calls.Load())
	}
	if idemKey != "refund:b-pay" {
		t.Fatalf("Idempotency-Key = %q; want refund:b-pay", idemKey)
	}
	var status string
	database.QueryRow(`SELECT payment_status FROM bookings WHERE id='b-pay'`).Scan(&status)
	if status != "refunded" {
		t.Fatalf("payment_status = %q; want refunded", status)
	}
}

// TestRefundBookingPayment_failureRevertsClaim proves a Stripe error leaves the
// booking owed a refund: the claim reverts to paid instead of silently keeping the money.
func TestRefundBookingPayment_failureRevertsClaim(t *testing.T) {
	h, database, _ := newRefundTestSetup(t)

	refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	})

	h.refundBookingPayment(context.Background(), "b-pay")
	var status string
	database.QueryRow(`SELECT payment_status FROM bookings WHERE id='b-pay'`).Scan(&status)
	if status != "paid" {
		t.Fatalf("payment_status = %q after Stripe failure; want paid (claim reverted)", status)
	}
}

// A refund that fails while the booking is being cancelled must leave a job behind: the
// booking is cancelled already, so no later cancel can come along and try it again.
func TestCancelBooking_failedRefundQueuesRetry(t *testing.T) {
	h, database, _ := newRefundTestSetup(t)
	seedRefundAttendee(t, database)
	refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	})

	cancelPaidBooking(t, h)
	if err := h.bookingSvc.CancelByID(context.Background(), "b-pay", "again"); !errors.Is(err, booking.ErrAlreadyCancelled) {
		t.Fatalf("second cancel: err = %v; want ErrAlreadyCancelled", err)
	}

	var jobs int
	if err := database.QueryRow(`SELECT COUNT(*) FROM jobs
		WHERE type = 'payment.refund' AND status = 'pending' AND json_extract(payload, '$.booking_id') = 'b-pay'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 1 {
		t.Fatalf("pending refund jobs = %d; want 1: nothing will retry the refund", jobs)
	}
}

// The queued job keeps trying until Stripe accepts the refund, each time with a new
// idempotency key: Stripe replays the saved answer, even a 500, for a repeated one.
func TestJobPaymentRefund_retriesUntilRefunded(t *testing.T) {
	h, database, _ := newRefundTestSetup(t)
	seedRefundAttendee(t, database)
	keys := map[string]bool{}
	failing := true
	refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		keys[r.Header.Get("Idempotency-Key")] = true
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"id":"re_test","status":"succeeded"}`))
	})
	cancelPaidBooking(t, h)

	wrk := worker.New(database, nil, slog.Default())
	wrk.RegisterHandler(jobPaymentRefund, h.JobPaymentRefund)
	runJob := func() (status string) {
		t.Helper()
		if _, err := database.Exec(`UPDATE jobs SET run_at = '2020-01-01T00:00:00Z' WHERE type = ?`, jobPaymentRefund); err != nil {
			t.Fatal(err)
		}
		wrk.Poll(context.Background())
		if err := database.QueryRow(`SELECT status FROM jobs WHERE type = ?`, jobPaymentRefund).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}

	if job := runJob(); job != "pending" || paymentStatus(t, database) != "paid" {
		t.Fatalf("while Stripe fails: job %s, payment %s; want pending, paid", job, paymentStatus(t, database))
	}
	failing = false
	if job := runJob(); job != "done" || paymentStatus(t, database) != "refunded" {
		t.Fatalf("once Stripe works: job %s, payment %s; want done, refunded", job, paymentStatus(t, database))
	}
	if len(keys) != 3 {
		t.Errorf("idempotency keys = %v; want 3 different ones", keys)
	}
}

func TestJobPaymentRefund_onlyRefundsWhatIsOwed(t *testing.T) {
	for _, tc := range []struct {
		status, payment, ref string
		refund               bool
	}{
		{"cancelled", "paid", "pi_1", true},
		{"cancelled", "refunding", "pi_1", true}, // stopped before the outcome was recorded
		{"cancelled", "refunded", "pi_1", false},
		{"cancelled", "pending", "", false},
		{"cancelled", "none", "", false},
		{"confirmed", "paid", "pi_1", false},
	} {
		t.Run(tc.status+"_"+tc.payment, func(t *testing.T) {
			h, database, _ := newRefundTestSetup(t)
			calls := 0
			refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"data":[]}`))
					return
				}
				calls++
				_, _ = w.Write([]byte(`{"id":"re_test","status":"succeeded"}`))
			})
			if _, err := database.Exec(`UPDATE bookings SET status = ?, payment_status = ?, payment_ref = ? WHERE id = 'b-pay'`,
				tc.status, tc.payment, tc.ref); err != nil {
				t.Fatal(err)
			}
			if err := h.JobPaymentRefund(context.Background(), `{"booking_id":"b-pay"}`); err != nil {
				t.Fatal(err)
			}
			want := tc.payment
			if tc.refund {
				want = "refunded"
			}
			if got := paymentStatus(t, database); got != want || (calls == 1) != tc.refund {
				t.Errorf("payment_status = %q after %d refund calls; want %q", got, calls, want)
			}
		})
	}
}

// Stripe disconnected at the moment of the cancel: the refund stays owed and is retried.
func TestCancelBooking_refundQueuedWithoutProvider(t *testing.T) {
	h, database, _ := newRefundTestSetup(t)
	seedRefundAttendee(t, database)
	cancelPaidBooking(t, h)
	if got := paymentStatus(t, database); got != "paid" {
		t.Fatalf("payment_status = %q; want paid", got)
	}
	if err := h.JobPaymentRefund(context.Background(), `{"booking_id":"b-pay"}`); err == nil {
		t.Fatal("job without a provider: want an error, so the worker tries again")
	}
	refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"re_test","status":"succeeded"}`))
	})
	if err := h.JobPaymentRefund(context.Background(), `{"booking_id":"b-pay"}`); err != nil {
		t.Fatal(err)
	}
	if got := paymentStatus(t, database); got != "refunded" {
		t.Errorf("payment_status = %q; want refunded", got)
	}
}

func seedRefundAttendee(t *testing.T, database *sql.DB) {
	t.Helper()
	if _, err := database.Exec(`INSERT INTO booking_attendees (id, booking_id, name, email, iana_timezone, is_organizer)
		VALUES ('a-pay', 'b-pay', 'Guest', 'guest@example.com', 'UTC', 1)`); err != nil {
		t.Fatalf("attendee: %v", err)
	}
}

// cancelPaidBooking cancels b-pay the way every cancel path does, side effects included.
func cancelPaidBooking(t *testing.T, h *Handler) {
	t.Helper()
	ctx := context.Background()
	if err := h.bookingSvc.CancelByID(ctx, "b-pay", "test"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	b, err := h.bookingSvc.Get(ctx, "b-pay")
	if err != nil {
		t.Fatalf("load booking: %v", err)
	}
	h.cancelSideEffects(*b)
}

func paymentStatus(t *testing.T, database *sql.DB) string {
	t.Helper()
	var s string
	if err := database.QueryRow(`SELECT payment_status FROM bookings WHERE id = 'b-pay'`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}
