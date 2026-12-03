-- +goose Up
-- bookings.updated_at becomes a change feed for GET /v1/bookings?updated_since=, which
-- only works if every change to a booking moves it and every value compares correctly.
-- Neither held before:
--
-- * Only five of the UPDATEs on bookings set updated_at. Payment transitions, the
--   worker releasing an unpaid hold (a cancellation), Meet/Zoom/LiveKit links in
--   location_value, confirm_failed and invite fields all left it alone, and a poller
--   that misses a change never converges. Rather than audit every current and future
--   UPDATE, the triggers below own the column: any UPDATE of a bookings row stamps it,
--   whatever the statement set.
-- * Two formats were mixed in one TEXT column: the DEFAULT wrote
--   2026-01-02T10:00:00.123Z and Go wrote RFC3339Nano (10:00:00Z, 10:00:00.5Z, ...).
--   Comparison is lexicographic and '.' sorts below 'Z', so those don't order. The
--   column is now always whole-second RFC3339, the same form start_at uses and the
--   same string the API returns, so an item's updated_at is directly usable as a cursor.
--
-- Whole seconds produce ties, which the API breaks with (updated_at, id); the feed also
-- holds back the current second so a tie group is complete before anyone sees it
-- (booking.ListFilter.UpdatedSince).
UPDATE bookings SET updated_at = COALESCE(
    strftime('%Y-%m-%dT%H:%M:%SZ', updated_at),
    strftime('%Y-%m-%dT%H:%M:%SZ', created_at),
    strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));

-- Serves the feed's ORDER BY updated_at, id and its keyset condition.
CREATE INDEX IF NOT EXISTS idx_bookings_updated ON bookings (updated_at, id);

-- The column DEFAULT keeps milliseconds and SQLite can't ALTER a DEFAULT without a
-- rebuild of bookings (see 00071 for why that is avoided), so new rows are normalised here.
-- +goose StatementBegin
CREATE TRIGGER bookings_insert_updated_at AFTER INSERT ON bookings
FOR EACH ROW
WHEN NEW.updated_at IS NOT strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
BEGIN
    UPDATE bookings SET updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = NEW.id;
END;
-- +goose StatementEnd

-- 'now' is fixed for the whole statement, triggers included, so the inner UPDATE writes
-- exactly the value the WHEN compares against: it can't re-fire this trigger even with
-- recursive_triggers on.
-- +goose StatementBegin
CREATE TRIGGER bookings_touch_updated_at AFTER UPDATE ON bookings
FOR EACH ROW
WHEN NEW.updated_at IS NOT strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
BEGIN
    UPDATE bookings SET updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = NEW.id;
END;
-- +goose StatementEnd

-- The booker's RSVP lives on booking_attendees and is part of the listed booking
-- (rsvp_status), so an answer is a change to the booking too.
-- +goose StatementBegin
CREATE TRIGGER booking_attendees_touch_booking AFTER UPDATE ON booking_attendees
FOR EACH ROW
BEGIN
    UPDATE bookings SET updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = NEW.booking_id;
END;
-- +goose StatementEnd

-- +goose Down
-- The normalised values stay: older code reads updated_at with RFC3339Nano, which
-- parses them.
DROP TRIGGER IF EXISTS booking_attendees_touch_booking;
DROP TRIGGER IF EXISTS bookings_touch_updated_at;
DROP TRIGGER IF EXISTS bookings_insert_updated_at;
DROP INDEX IF EXISTS idx_bookings_updated;
