package handler

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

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

			runJob := refundJobRunner(t, h, database)

			status = "pending"
			for i := 1; i <= 3; i++ { // the first run makes the refund, the others look at it
				if live, _ := runJob(); live != 1 || paymentStatus(t, database) != "refunding" {
					t.Fatalf("run %d: %d jobs, payment_status %q; want 1, refunding", i, live, paymentStatus(t, database))
				}
			}
			status = tc.end
			if live, _ := runJob(); live != 0 || paymentStatus(t, database) != tc.want {
				t.Fatalf("after %s: %d jobs, payment_status %q; want 0, %s", tc.end, live, paymentStatus(t, database), tc.want)
			}
			if created != 1 {
				t.Errorf("%d refunds made; want 1", created)
			}
		})
	}
}

// refundJobRunner returns a function that runs the refund job as if its time had come, and
// reports how many live jobs are left and how long until the next one.
func refundJobRunner(t *testing.T, h *Handler, database *sql.DB) func() (live int, wait time.Duration) {
	t.Helper()
	wrk := worker.New(database, nil, slog.Default())
	wrk.RegisterHandler(jobPaymentRefund, h.JobPaymentRefund)
	return func() (live int, wait time.Duration) {
		t.Helper()
		if _, err := database.Exec(`UPDATE jobs SET run_at = '2020-01-01T00:00:00Z' WHERE type = ? AND status = 'pending'`, jobPaymentRefund); err != nil {
			t.Fatal(err)
		}
		wrk.Poll(context.Background())
		var next string
		if err := database.QueryRow(`SELECT COUNT(*), COALESCE(MIN(run_at), '') FROM jobs WHERE type = ? AND status = 'pending'`, jobPaymentRefund).Scan(&live, &next); err != nil {
			t.Fatal(err)
		}
		if at, err := time.Parse(time.RFC3339, next); err == nil {
			wait = time.Until(at)
		}
		return live, wait
	}
}

// A refund can be pending for days, so following it must outlast an outage that is longer
// than the job's own attempts, and Stripe being disconnected in the meantime.
func TestJobPaymentRefund_pendingSurvivesOutage(t *testing.T) {
	for _, disconnected := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnected=%v", disconnected), func(t *testing.T) {
			h, database, _ := newRefundTestSetup(t)
			seedRefundAttendee(t, database)
			status, down, posts := "pending", false, 0
			refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case down:
					w.WriteHeader(http.StatusInternalServerError)
				case r.Method == http.MethodGet:
					_, _ = w.Write([]byte(`{"data":[{"id":"re_test","status":"` + status + `"}]}`))
				case posts > 0:
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"code":"charge_already_refunded","message":"no"}}`))
				default:
					posts++
					_, _ = w.Write([]byte(`{"id":"re_test","status":"pending"}`))
				}
			})
			provider := h.getPaymentProvider()
			cancelPaidBooking(t, h)

			run := refundJobRunner(t, h, database)
			if down = true; disconnected {
				h.SetPaymentProvider(nil)
			}
			shortest := 2 * time.Hour
			for i := 1; i <= 15; i++ {
				live, wait := run()
				if live != 1 || paymentStatus(t, database) != "refunding" {
					t.Fatalf("outage, run %d: %d live jobs, payment_status %q; want 1, refunding", i, live, paymentStatus(t, database))
				}
				shortest = min(shortest, wait)
			}
			if shortest < 50*time.Minute {
				t.Errorf("outage: looked again after %s; want about an hour", shortest)
			}

			down, status = false, "succeeded"
			h.SetPaymentProvider(provider)
			if live, _ := run(); live != 0 || paymentStatus(t, database) != "refunded" {
				t.Fatalf("after the outage: %d live jobs, payment_status %q; want 0, refunded", live, paymentStatus(t, database))
			}
		})
	}
}

// Making the refund stays limited to the job's ten attempts.
func TestJobPaymentRefund_refusedRefundIsBounded(t *testing.T) {
	h, database, _ := newRefundTestSetup(t)
	seedRefundAttendee(t, database)
	posts := 0
	refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		posts++
		w.WriteHeader(http.StatusInternalServerError)
	})
	cancelPaidBooking(t, h)
	run := refundJobRunner(t, h, database)
	for i := 0; i < 15; i++ {
		run()
	}
	if live, _ := run(); live != 0 || posts != 11 || paymentStatus(t, database) != "paid" {
		t.Errorf("%d live jobs, %d refund requests, payment_status %q; want 0, 11 (the cancel and ten attempts), paid", live, posts, paymentStatus(t, database))
	}
}

// A refund whose status is missing or not one we know is not done. It is looked at again,
// and no second refund is asked for while it is there.
func TestCancelBooking_unknownRefundStatusIsNotRefunded(t *testing.T) {
	for _, status := range []string{`null`, `""`, `"on_its_way"`} {
		t.Run(status, func(t *testing.T) {
			h, database, _ := newRefundTestSetup(t)
			seedRefundAttendee(t, database)
			answer, posts := status, 0
			refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet:
					_, _ = w.Write([]byte(`{"data":[{"id":"re_test","status":` + answer + `}]}`))
				case answer == status:
					posts++
					_, _ = w.Write([]byte(`{"id":"re_test","status":` + answer + `}`))
				default:
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"code":"charge_already_refunded","message":"no"}}`))
				}
			})
			cancelPaidBooking(t, h)
			if got := paymentStatus(t, database); got != "refunding" {
				t.Errorf("after the cancel: payment_status = %q; want refunding", got)
			}
			run := refundJobRunner(t, h, database)
			for i := 1; i <= 3; i++ {
				if live, _ := run(); live != 1 || paymentStatus(t, database) != "refunding" {
					t.Fatalf("run %d: %d live jobs, payment_status %q; want 1, refunding", i, live, paymentStatus(t, database))
				}
			}
			answer = `"succeeded"`
			if live, _ := run(); live != 0 || paymentStatus(t, database) != "refunded" {
				t.Errorf("once it succeeded: %d live jobs, payment_status %q; want 0, refunded", live, paymentStatus(t, database))
			}
			if posts != 1 {
				t.Errorf("%d refunds asked for; want 1", posts)
			}
		})
	}
}

// Stripe refuses a second refund, but the refund it means cannot be found yet or has no
// status: not done either.
func TestCancelBooking_alreadyRefundedWithoutStatusIsNotRefunded(t *testing.T) {
	for _, list := range []string{`[]`, `[{"id":"re_test","status":null}]`} {
		t.Run(list, func(t *testing.T) {
			h, database, _ := newRefundTestSetup(t)
			seedRefundAttendee(t, database)
			answer := list
			refundTestClient(t, h, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"data":` + answer + `}`))
					return
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"charge_already_refunded","message":"no"}}`))
			})
			cancelPaidBooking(t, h)
			run := refundJobRunner(t, h, database)
			for i := 1; i <= 2; i++ {
				if live, _ := run(); live != 1 || paymentStatus(t, database) != "refunding" {
					t.Fatalf("run %d: %d live jobs, payment_status %q; want 1, refunding", i, live, paymentStatus(t, database))
				}
			}
			answer = `[{"id":"re_test","status":"succeeded"}]`
			if live, _ := run(); live != 0 || paymentStatus(t, database) != "refunded" {
				t.Errorf("once it succeeded: %d live jobs, payment_status %q; want 0, refunded", live, paymentStatus(t, database))
			}
		})
	}
}
