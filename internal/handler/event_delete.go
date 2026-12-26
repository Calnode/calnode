package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/calendar"
)

// deleteJobTimeout bounds one attempt of a deletion job. It stays well under the 30 s for which
// the worker locks a job.
const deleteJobTimeout = 15 * time.Second

// JobDeleteCalendarEvent (worker job calendar.delete) deletes the event a reassigned booking left
// on its former host's calendar. The job is queued in the transaction that moves the booking, so
// neither a failed call nor a restart loses the event. Deleting one that is gone is harmless.
func (h *Handler) JobDeleteCalendarEvent(ctx context.Context, payload string) error {
	var e booking.EventRef
	if err := json.Unmarshal([]byte(payload), &e); err != nil {
		return fmt.Errorf("delete calendar event: parse payload: %w", err)
	}
	gc := h.getCal()
	if gc == nil {
		return errors.New("delete calendar event: no calendar provider is configured")
	}
	ctx, cancel := context.WithTimeout(ctx, deleteJobTimeout)
	defer cancel()
	err := gc.CancelEvent(ctx, e.UserID, e.CalendarID, e.EventID, e.Provider)
	if errors.Is(err, calendar.ErrEventUnreachable) {
		// No retry can succeed, as in the reconciler.
		h.logger.Warn("not retrying the delete of an event no single account holds; it stays on its calendar",
			"error", err, "booking_id", e.BookingID, "host", e.UserID, "event_id", eventIDForLog(e.EventID))
		return nil
	}
	return err
}

// eventIDForLog is the event's id as it can go in a log. A CalDAV id is a URL and could carry
// userinfo, so it is redacted, or empty when it does not parse.
func eventIDForLog(id string) string {
	u, err := url.Parse(id)
	if err != nil {
		return ""
	}
	return u.Redacted()
}
