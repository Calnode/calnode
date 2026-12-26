package booking

import (
	"context"
	"fmt"
	"time"

	"github.com/calnode/calnode/internal/uid"
)

// ZoomDeleteJob is the worker job that deletes the Zoom meeting of a cancelled booking.
const ZoomDeleteJob = "zoom.delete"

// QueueZoomDeletion has the worker delete the booking's Zoom meeting, if the booking is
// cancelled and has one.
func QueueZoomDeletion(ctx context.Context, ex execer, bookingID string) error {
	if _, err := ex.ExecContext(ctx, `
		INSERT OR IGNORE INTO jobs (id, type, payload, run_at, status, attempts, max_attempts)
		SELECT ?, ?, json_object('booking_id', id), ?, 'pending', 0, ?
		FROM bookings WHERE id = ? AND status = 'cancelled' AND zoom_meeting_id != ''`,
		uid.New(), ZoomDeleteJob, time.Now().UTC().Format(time.RFC3339), deleteJobAttempts, bookingID); err != nil {
		return fmt.Errorf("booking: queue zoom deletion: %w", err)
	}
	return nil
}

// QueueLostZoomDeletion has the worker delete a meeting that no booking holds: its booking was
// deleted while the meeting was being created on hostID's account.
func QueueLostZoomDeletion(ctx context.Context, ex execer, bookingID, hostID, meetingID string) error {
	if _, err := ex.ExecContext(ctx, `
		INSERT OR IGNORE INTO jobs (id, type, payload, run_at, status, attempts, max_attempts)
		VALUES (?, ?, json_object('booking_id', ?, 'host_id', ?, 'meeting_id', ?), ?, 'pending', 0, ?)`,
		uid.New(), ZoomDeleteJob, bookingID, hostID, meetingID,
		time.Now().UTC().Format(time.RFC3339), deleteJobAttempts); err != nil {
		return fmt.Errorf("booking: queue zoom deletion: %w", err)
	}
	return nil
}
