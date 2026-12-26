package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/calnode/calnode/internal/booking"
)

// saveZoomMeeting stores a meeting just created on hostID's account. The booking may have been
// cancelled during the call, or even deleted after that. Neither found a meeting to delete, so
// the deletion is queued here then. ctx may be used up by that call, so it is not used for its time.
func (h *Handler) saveZoomMeeting(ctx context.Context, bookingID, hostID, joinURL, meetingID string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	res, err := tx.ExecContext(ctx,
		`UPDATE bookings SET location_value = ?, zoom_meeting_id = ? WHERE id = ?`,
		joinURL, meetingID, bookingID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		err = booking.QueueLostZoomDeletion(ctx, tx, bookingID, hostID, meetingID)
	} else {
		err = booking.QueueZoomDeletion(ctx, tx, bookingID)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// JobDeleteZoomMeeting (worker job zoom.delete) deletes the Zoom meeting of a cancelled booking, or
// the one the payload names when the booking is gone.
// The job is queued in the transaction that cancels the booking, so neither a failed call nor a
// restart leaves the meeting, and its join link, behind. Deleting one that is gone is harmless.
func (h *Handler) JobDeleteZoomMeeting(ctx context.Context, payload string) error {
	var p struct {
		BookingID string `json:"booking_id"`
		HostID    string `json:"host_id"`
		MeetingID string `json:"meeting_id"`
	}
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return fmt.Errorf("delete zoom meeting: parse payload: %w", err)
	}
	hostID, meetingID := p.HostID, p.MeetingID
	if meetingID == "" {
		err := h.db.QueryRowContext(ctx,
			`SELECT host_id, zoom_meeting_id FROM bookings WHERE id = ? AND status = 'cancelled'`,
			p.BookingID).Scan(&hostID, &meetingID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("delete zoom meeting: load booking: %w", err)
		}
	}
	if meetingID == "" {
		return nil
	}
	zc := h.getZoom()
	if zc == nil {
		return errors.New("delete zoom meeting: Zoom is not configured")
	}
	callCtx, cancel := context.WithTimeout(ctx, deleteJobTimeout)
	defer cancel()
	if err := zc.DeleteMeeting(callCtx, hostID, meetingID); err != nil {
		return err
	}
	if _, err := h.db.ExecContext(ctx,
		`UPDATE bookings SET zoom_meeting_id = '' WHERE id = ?`, p.BookingID); err != nil {
		return fmt.Errorf("delete zoom meeting: clear id: %w", err)
	}
	return nil
}
