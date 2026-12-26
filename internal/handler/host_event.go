package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/calendar"
)

// hostEvent is a calendar event just created for one host of a booking.
type hostEvent struct {
	bookingID, hostID             string
	isPrimary                     bool
	eventID, calendarID, provider string
	link                          string // the meeting link made with it, if any
	start, end                    time.Time
}

// errSeatTaken: the host has another event for this booking by now, or no longer attends it.
var errSeatTaken = errors.New("the host has another event for the booking, or does not attend it any more")

// keepHostEvent saves a new event, and deletes it from the calendar again when that fails.
// Nothing would point at it, and the reconciler, which sees a host without an event, would
// create a second one. It reports whether the event was kept.
//
// ctx may be used up already by the call that created the event, so it is not used for its time.
func (h *Handler) keepHostEvent(ctx context.Context, gc *calendar.Service, e hostEvent) bool {
	ctx = context.WithoutCancel(ctx)
	err := h.saveHostEvent(ctx, e)
	if err == nil {
		return true
	}
	h.logger.Error("save calendar event; deleting it again", "error", err, "booking_id", e.bookingID, "host", e.hostID)
	callCtx, cancel := context.WithTimeout(ctx, deleteJobTimeout)
	defer cancel()
	if err := gc.CancelEvent(callCtx, e.hostID, e.calendarID, e.eventID, e.provider); err != nil {
		h.logger.Error("delete unsaved calendar event", "error", err, "booking_id", e.bookingID, "host", e.hostID)
		if err := booking.QueueEventDeletion(ctx, h.db, booking.EventRef{BookingID: e.bookingID, UserID: e.hostID,
			EventID: e.eventID, CalendarID: e.calendarID, Provider: e.provider}); err != nil {
			h.logger.Error("queue the deletion of an unsaved calendar event", "error", err, "booking_id", e.bookingID)
		}
	}
	return false
}

// saveHostEvent stores the event on the host's seat and, for the primary host, on the booking
// (kept there for back-compat) together with the meeting link: all of it or nothing. The seat
// records WHICH calendar the event is in too. Reschedule and cancel use that instead of
// re-resolving the host's destination, so changing that later cannot orphan the event (see
// migration 00055).
//
// The booking may have been rescheduled while the event was being created. That move found no
// event to move, so the event is flagged for the reconciler in the same transaction.
func (h *Handler) saveHostEvent(ctx context.Context, e hostEvent) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	res, err := tx.ExecContext(ctx, `
		UPDATE booking_hosts SET external_event_id = ?, external_calendar_id = ?, external_provider = ?
		WHERE booking_id = ? AND user_id = ? AND COALESCE(external_event_id, '') = ''`,
		e.eventID, e.calendarID, e.provider, e.bookingID, e.hostID)
	if err != nil {
		return fmt.Errorf("seat: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("seat: %w", err)
	} else if n == 0 {
		// A booking from before migration 00022 may have no seats; its event is on the booking alone.
		var seats int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM booking_hosts WHERE booking_id = ?`, e.bookingID).Scan(&seats); err != nil {
			return fmt.Errorf("seats: %w", err)
		}
		if seats > 0 || !e.isPrimary {
			return errSeatTaken
		}
	}
	if e.isPrimary {
		res, err := tx.ExecContext(ctx,
			`UPDATE bookings SET external_event_id = ?, location_value = COALESCE(NULLIF(?, ''), location_value)
			 WHERE id = ?`, e.eventID, e.link, e.bookingID)
		if err != nil {
			return fmt.Errorf("booking: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("booking: %w", err)
		} else if n == 0 {
			return errSeatTaken // the booking was deleted
		}
	}
	late, err := flagIfMoved(ctx, tx, e.bookingID, e.hostID, e.start, e.end)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if late {
		h.nudgeCalendarReconcile()
	}
	return nil
}

// flagIfMoved sets the needs_sync flag of a host whose event is at start to end: on if the
// booking is at another time by now, off if not. It reports which.
func flagIfMoved(ctx context.Context, tx *sql.Tx, bookingID, hostID string, start, end time.Time) (late bool, err error) {
	var startStr, endStr string
	if err := tx.QueryRowContext(ctx,
		`SELECT start_at, end_at FROM bookings WHERE id = ?`, bookingID).Scan(&startStr, &endStr); err != nil {
		return false, fmt.Errorf("read booking time: %w", err)
	}
	bookedStart, err1 := time.Parse(time.RFC3339Nano, startStr)
	bookedEnd, err2 := time.Parse(time.RFC3339Nano, endStr)
	late = err1 != nil || err2 != nil || !bookedStart.Equal(start) || !bookedEnd.Equal(end)
	if _, err := tx.ExecContext(ctx,
		`UPDATE booking_hosts SET needs_sync = ? WHERE booking_id = ? AND user_id = ?`, late, bookingID, hostID); err != nil {
		return false, fmt.Errorf("flag event: %w", err)
	}
	return late, nil
}

// eventMoved records that a host's event is at start to end now. Another reschedule may have
// moved the booking during the call, and the calendar may have applied the older of the two last,
// so an event that is not at the booking's time stays flagged. It reports whether that is so.
func (h *Handler) eventMoved(ctx context.Context, bookingID, hostID string, start, end time.Time) (late bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := h.db.BeginTx(ctx, nil)
	if err == nil {
		defer tx.Rollback() //nolint:errcheck
		if late, err = flagIfMoved(ctx, tx, bookingID, hostID, start, end); err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		h.logger.Error("record moved calendar event", "error", err, "booking_id", bookingID, "host", hostID)
	}
	return late
}
