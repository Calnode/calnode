package handler

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/calnode/calnode/internal/worker"
)

// Stripe can accept a refund without having made it: some payment methods take days, and
// the refund can still fail. Until Stripe says it succeeded the booking is not refunded.
func TestCancelBooking_pendingRefundIsNotRefunded(t *testing.T) {
	for _, status := range []string{"pending", "requires_action"} {
		t.Run(status, func(t *testing.T) {
			h, database, _ := newRefundTestSetup(t)
			seedRefundAttendee(t, database)
			refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"id":"re_test","status":"` + status + `"}`))
			})

			cancelPaidBooking(t, h)
			if got := paymentStatus(t, database); got != "refunding" {
				t.Fatalf("payment_status = %q for a %s refund; want refunding", got, status)
			}
		})
	}
}

// The worker looks at a pending refund until Stripe says how it ended.
func TestJobPaymentRefund_followsPendingRefund(t *testing.T) {
	for _, tc := range []struct{ end, want string }{
		{"succeeded", "refunded"},
		{"failed", "paid"},
		{"canceled", "paid"},
	} {
		t.Run(tc.end, func(t *testing.T) {
			h, database, _ := newRefundTestSetup(t)
			seedRefundAttendee(t, database)
			status, created := "", 0
			refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && created > 0:
					_, _ = w.Write([]byte(`{"data":[{"id":"re_test","status":"` + status + `"}]}`))
				case r.Method == http.MethodGet:
					_, _ = w.Write([]byte(`{"data":[]}`))
				case created > 0:
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"code":"charge_already_refunded","message":"no"}}`))
				case status == "": // Stripe is down while the booking is cancelled
					w.WriteHeader(http.StatusInternalServerError)
				default:
					created++
					_, _ = w.Write([]byte(`{"id":"re_test","status":"` + status + `"}`))
				}
			})
			cancelPaidBooking(t, h)

			wrk := worker.New(database, nil, slog.Default())
			wrk.RegisterHandler(jobPaymentRefund, h.JobPaymentRefund)
			runJob := func() (live int) {
				t.Helper()
				if _, err := database.Exec(`UPDATE jobs SET run_at = '2020-01-01T00:00:00Z' WHERE type = ?`, jobPaymentRefund); err != nil {
					t.Fatal(err)
				}
				wrk.Poll(context.Background())
				if err := database.QueryRow(`SELECT COUNT(*) FROM jobs WHERE type = ? AND status = 'pending'`, jobPaymentRefund).Scan(&live); err != nil {
					t.Fatal(err)
				}
				return live
			}

			status = "pending"
			for i := 1; i <= 3; i++ { // the first run makes the refund, the others look at it
				if live := runJob(); live != 1 || paymentStatus(t, database) != "refunding" {
					t.Fatalf("run %d: %d jobs, payment_status %q; want 1, refunding", i, live, paymentStatus(t, database))
				}
			}
			status = tc.end
			if live := runJob(); live != 0 || paymentStatus(t, database) != tc.want {
				t.Fatalf("after %s: %d jobs, payment_status %q; want 0, %s", tc.end, live, paymentStatus(t, database), tc.want)
			}
			if created != 1 {
				t.Errorf("%d refunds made; want 1", created)
			}
		})
	}
}
