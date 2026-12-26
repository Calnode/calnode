package booking

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/calnode/calnode/internal/uid"
)

// EventDeleteJob is the worker job that deletes a calendar event no booking points at any more.
const EventDeleteJob = "calendar.delete"

// deleteJobAttempts bounds the retries. With the worker's backoff, ten attempts cover about
// three quarters of an hour. A job that runs out is failed, with the last error.
const deleteJobAttempts = 10

// EventRef names a calendar event completely. It is the payload of an EventDeleteJob, because
// nothing else remembers the event.
type EventRef struct {
	BookingID  string `json:"booking_id"`
	UserID     string `json:"user_id"` // whose calendar it is on
	EventID    string `json:"event_id"`
	CalendarID string `json:"calendar_id"`
	Provider   string `json:"provider"`
}

// execer is what *sql.DB and *sql.Tx have in common for a write.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// QueueEventDeletion has the worker delete a calendar event.
func QueueEventDeletion(ctx context.Context, ex execer, e EventRef) error {
	payload, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("booking: queue event deletion: %w", err)
	}
	if _, err := ex.ExecContext(ctx, `
		INSERT OR IGNORE INTO jobs (id, type, payload, run_at, status, attempts, max_attempts)
		VALUES (?, ?, ?, ?, 'pending', 0, ?)`,
		uid.New(), EventDeleteJob, string(payload), time.Now().UTC().Format(time.RFC3339), deleteJobAttempts); err != nil {
		return fmt.Errorf("booking: queue event deletion: %w", err)
	}
	return nil
}
