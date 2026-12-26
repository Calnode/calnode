-- +goose Up
-- A booking's attendees, answers and webhook deliveries are looked up by booking_id when it is
-- read and when it is deleted, and none of the three tables had an index on it, so each lookup
-- read the whole table.
CREATE INDEX IF NOT EXISTS idx_booking_attendees_booking ON booking_attendees (booking_id);
CREATE INDEX IF NOT EXISTS idx_booking_answers_booking ON booking_answers (booking_id);
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_booking ON webhook_deliveries (booking_id);

-- +goose Down
DROP INDEX IF EXISTS idx_webhook_deliveries_booking;
DROP INDEX IF EXISTS idx_booking_answers_booking;
DROP INDEX IF EXISTS idx_booking_attendees_booking;
