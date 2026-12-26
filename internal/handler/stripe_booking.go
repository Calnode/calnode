package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/calnode/calnode/internal/payments"
	"github.com/calnode/calnode/internal/uid"
)

// checkoutHoldWindow is how long the slot is held while the booker pays. Stripe requires a
// Checkout session to expire between 30 minutes and 24 hours from creation.
const checkoutHoldWindow = 31 * time.Minute

// startBookingCheckout creates a payment session for a held (pending) booking, marks the
// booking pending_payment, and returns the hosted checkout URL to redirect the booker to.
func (h *Handler) startBookingCheckout(ctx context.Context, provider payments.Provider, bookingID string, priceCents int, currency, productName, slug, email string) (string, error) {
	if currency == "" {
		currency = "usd"
	}
	base := h.publicURL()
	sess, err := provider.CreateCheckout(ctx, payments.CheckoutRequest{
		AmountMinor:   int64(priceCents),
		Currency:      currency,
		ProductName:   productName,
		CustomerEmail: email,
		// Stripe substitutes {CHECKOUT_SESSION_ID}; the page shows a "payment received" banner.
		// booking_id lets the page hand the booking to an event type's post-booking
		// redirect (redirect_with_booking_id, #268), which it otherwise cannot know on
		// the return leg.
		SuccessURL: base + "/book/" + slug + "?paid=1&booking_id=" + url.QueryEscape(bookingID) + "&session_id={CHECKOUT_SESSION_ID}",
		CancelURL:  base + "/book/" + slug,
		ExpiresAt:  time.Now().Add(checkoutHoldWindow),
		Metadata:   map[string]string{"booking_id": bookingID},
	})
	if err != nil {
		return "", err
	}
	if _, err := h.db.ExecContext(ctx,
		`UPDATE bookings SET payment_status = 'pending', payment_provider = ?, payment_session_id = ?
		 WHERE id = ?`,
		provider.Name(), sess.ID, bookingID); err != nil {
		return "", err
	}
	return sess.URL, nil
}

// StripeWebhook handles POST /v1/stripe/webhook — Stripe's payment notifications. Public, but
// authenticated by the signing secret (no session cookie, so CSRF middleware doesn't apply).
func (h *Handler) StripeWebhook(w http.ResponseWriter, r *http.Request) {
	provider := h.getPaymentProvider()
	if provider == nil || !provider.Capabilities().Webhooks {
		h.writeError(w, http.StatusServiceUnavailable, "payments not configured")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		h.writeError(w, http.StatusBadRequest, "could not read body")
		return
	}
	ev, err := provider.ParseWebhook(body, r.Header, time.Now())
	if err != nil {
		// Bad signature → 400 so Stripe surfaces the failure (and a forged call is rejected).
		h.logger.WarnContext(r.Context(), "stripe webhook: verify failed", "error", err)
		h.writeError(w, http.StatusBadRequest, "signature verification failed")
		return
	}

	switch ev.Kind {
	case payments.EventCheckoutCompleted:
		if ev.Session != nil && ev.Session.Paid {
			if id := ev.Session.Metadata["booking_id"]; id != "" {
				h.confirmPaidBooking(context.Background(), id, ev.Session.PaymentRef, int(ev.Session.AmountMinor), ev.Session.Currency)
			}
		}
	case payments.EventCheckoutExpired:
		if ev.Session != nil {
			if id := ev.Session.Metadata["booking_id"]; id != "" {
				h.releaseUnpaidHold(context.Background(), id)
			}
		}
	}
	// Acknowledge so Stripe stops retrying (we've durably acted, or chosen to ignore).
	w.WriteHeader(http.StatusOK)
}

// confirmPaidBooking flips a held booking to paid, records the charged amount, and fires the
// deferred confirmation side-effects. A payment for a booking that was cancelled in the
// meantime is recorded and refunded instead. Idempotent: the conditional UPDATE (payment_status=
// 'pending') ensures only the first delivery of a (possibly retried) webhook dispatches.
func (h *Handler) confirmPaidBooking(ctx context.Context, bookingID, paymentIntentID string, amountCents int, currency string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	refundRef, err := h.recordPayment(ctx, bookingID, paymentIntentID, amountCents, currency)
	if errors.Is(err, sql.ErrNoRows) {
		return // already processed (or not a pending paid booking) — don't double-dispatch
	}
	if err != nil {
		h.logger.ErrorContext(ctx, "stripe: mark booking paid", "error", err, "booking_id", bookingID)
		return
	}
	if refundRef != "" {
		h.logger.WarnContext(ctx, "stripe: payment for a cancelled booking; refunding", "booking_id", bookingID)
		h.refundClaimed(ctx, bookingID, refundRef)
		return
	}

	b, err := h.bookingSvc.Get(ctx, bookingID)
	if err != nil || b == nil {
		h.logger.ErrorContext(ctx, "stripe: load paid booking", "error", err, "booking_id", bookingID)
		return
	}
	if b.Status == "cancelled" {
		return // nothing to confirm
	}
	// Reconstruct the confirmation context from the booking's event type + organizer.
	var in bookingConfirmationInput
	if err := h.db.QueryRowContext(ctx, `
		SELECT et.name, et.slug, COALESCE(NULLIF(b.location_type, ''), et.location_type), a.name, a.email, a.iana_timezone, a.locale
		FROM bookings b
		JOIN event_types et ON et.id = b.event_type_id
		JOIN booking_attendees a ON a.booking_id = b.id AND a.is_organizer = 1
		WHERE b.id = ?`, bookingID).
		Scan(&in.EventTypeName, &in.EventTypeSlug, &in.LocationType, &in.OrganizerName, &in.OrganizerEmail, &in.OrganizerTimezone, &in.OrganizerLocale); err != nil {
		h.logger.ErrorContext(ctx, "stripe: load confirmation input", "error", err, "booking_id", bookingID)
		return
	}
	// Run the same side-effects a free booking gets (calendar, emails, Zoom/Meet, webhooks) in
	// the background, so the webhook is acknowledged immediately (well under Stripe's timeout).
	// dispatchBookingConfirmation manages its own context, so fire-and-forget is safe.
	go h.dispatchBookingConfirmation(b, in) // #nosec G118 -- deliberately its own context.Background(); see dispatchBookingConfirmation's doc comment
}

// recordPayment marks a pending booking paid. The hold can be gone by then: the worker
// releases it after 45 minutes, and a host can cancel it. The slot is free again and may be
// taken, so the money goes back: the refund is claimed in the same transaction, and the
// payment to refund is returned, else "". It returns sql.ErrNoRows when the booking is not pending.
func (h *Handler) recordPayment(ctx context.Context, bookingID, paymentIntentID string, amountCents int, currency string) (string, error) {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback() //nolint:errcheck

	var status, refundRef string
	if err := tx.QueryRowContext(ctx,
		`UPDATE bookings SET payment_status = 'paid', payment_ref = ?,
		     amount_paid_cents = ?, amount_paid_currency = ?
		 WHERE id = ? AND payment_status = 'pending'
		 RETURNING status`,
		paymentIntentID, amountCents, currency, bookingID).Scan(&status); err != nil {
		return "", err
	}
	if status == "cancelled" {
		if refundRef, err = h.claimRefund(ctx, tx, bookingID); err != nil {
			return "", err
		}
	}
	return refundRef, tx.Commit()
}

// releaseUnpaidHold cancels a still-pending booking whose Checkout session expired, freeing
// the slot. No-op if the booking already paid or was otherwise resolved.
func (h *Handler) releaseUnpaidHold(ctx context.Context, bookingID string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := h.db.ExecContext(ctx,
		`UPDATE bookings SET status = 'cancelled', cancellation_reason = 'payment not completed'
		 WHERE id = ? AND status = 'confirmed' AND payment_status = 'pending'`, bookingID)
	if err != nil {
		h.logger.ErrorContext(ctx, "stripe: release unpaid hold", "error", err, "booking_id", bookingID)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		h.logger.InfoContext(ctx, "stripe: released unpaid hold", "booking_id", bookingID)
	}
}

// jobPaymentRefund is the worker job that retries the refund of a cancelled booking.
const jobPaymentRefund = "payment.refund"

// refundBookingPayment refunds a PAID booking that has been cancelled.
// Two concurrent cancels must not double-refund, and a provider failure must not
// silently keep the money. The row is claimed with a conditional UPDATE (only one
// claimant wins), and the same transaction queues a retry job: the booking is already
// cancelled, so no later cancel will come along to try again. The job finds nothing to
// do when the attempt made here succeeds.
func (h *Handler) refundBookingPayment(ctx context.Context, bookingID string) {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		h.logger.ErrorContext(ctx, "stripe: claim refund", "error", err, "booking_id", bookingID)
		return
	}
	defer tx.Rollback() //nolint:errcheck
	paymentRef, err := h.claimRefund(ctx, tx, bookingID)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		h.logger.ErrorContext(ctx, "stripe: claim refund", "error", err, "booking_id", bookingID)
		return
	}
	if paymentRef == "" {
		return // already refunded/refunding, or never paid
	}
	h.refundClaimed(ctx, bookingID, paymentRef)
}

// claimRefund flips a paid booking to refunding, queues the retry job, and returns the
// payment to refund. It returns "" when there is nothing to refund, or no way to.
func (h *Handler) claimRefund(ctx context.Context, tx *sql.Tx, bookingID string) (string, error) {
	if p := h.getPaymentProvider(); p != nil && !p.Capabilities().Refunds {
		return "", nil
	}
	var paymentRef string
	err := tx.QueryRowContext(ctx,
		`UPDATE bookings SET payment_status = 'refunding'
		 WHERE id = ? AND payment_status = 'paid' AND COALESCE(payment_ref, '') != ''
		 RETURNING payment_ref`, bookingID).Scan(&paymentRef)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(map[string]string{"booking_id": bookingID})
	if err != nil {
		return "", err
	}
	// Ten attempts with the worker's backoff cover an outage of about 40 minutes.
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO jobs (id, type, payload, run_at, status, attempts, max_attempts)
		VALUES (?, ?, ?, ?, 'pending', 0, 10)`,
		uid.New(), jobPaymentRefund, string(payload),
		time.Now().UTC().Add(time.Minute).Format(time.RFC3339)); err != nil {
		return "", err
	}
	return paymentRef, nil
}

// refundClaimed makes the first attempt at a refund that claimRefund has claimed.
func (h *Handler) refundClaimed(ctx context.Context, bookingID, paymentRef string) {
	if err := h.sendRefund(ctx, bookingID, paymentRef, "refund:"+bookingID); err != nil {
		h.logger.ErrorContext(ctx, "stripe: refund failed; will retry", "error", err, "booking_id", bookingID)
	}
}

// sendRefund asks the provider to refund a booking and records the outcome. On failure the
// booking goes back to paid: the refund is still owed.
func (h *Handler) sendRefund(ctx context.Context, bookingID, paymentRef, idempotencyKey string) error {
	provider := h.getPaymentProvider()
	if provider == nil {
		h.setRefundOutcome(ctx, bookingID, "paid")
		return errors.New("payments not configured")
	}
	if err := provider.Refund(ctx, payments.RefundRequest{PaymentRef: paymentRef, IdempotencyKey: idempotencyKey}); err != nil {
		// If this write fails the row stays 'refunding', which the retry job also picks up.
		h.setRefundOutcome(ctx, bookingID, "paid")
		return err
	}
	h.setRefundOutcome(ctx, bookingID, "refunded")
	return nil
}

func (h *Handler) setRefundOutcome(ctx context.Context, bookingID, status string) {
	if _, err := h.db.ExecContext(ctx,
		`UPDATE bookings SET payment_status = ?
		 WHERE id = ? AND payment_status IN ('paid', 'refunding')`, status, bookingID); err != nil {
		h.logger.ErrorContext(ctx, "stripe: record refund outcome", "error", err, "booking_id", bookingID, "payment_status", status)
	}
}

// JobPaymentRefund retries the refund of a cancelled booking. An error makes the worker
// try again; a booking that is not owed a refund is left alone.
func (h *Handler) JobPaymentRefund(ctx context.Context, payload string) error {
	var p struct {
		BookingID string `json:"booking_id"`
	}
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return fmt.Errorf("payment refund: parse payload: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	// 'refunding' too: an earlier attempt may have stopped before it recorded its outcome.
	var paymentRef string
	err := h.db.QueryRowContext(ctx,
		`SELECT payment_ref FROM bookings
		 WHERE id = ? AND status = 'cancelled' AND payment_status IN ('paid', 'refunding')
		   AND COALESCE(payment_ref, '') != ''`, p.BookingID).Scan(&paymentRef)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("payment refund: load booking: %w", err)
	}
	// A new key for every retry: Stripe answers a repeated key with the saved response of
	// the first request for a day, a 500 included. It cannot refund twice, because Stripe
	// refuses to refund a payment beyond its amount.
	key := fmt.Sprintf("refund:%s:%s", p.BookingID, uid.New())
	if err := h.sendRefund(ctx, p.BookingID, paymentRef, key); err != nil {
		return fmt.Errorf("payment refund: booking %s: %w", p.BookingID, err)
	}
	return nil
}
