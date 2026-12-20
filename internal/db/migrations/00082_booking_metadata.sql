-- +goose Up
-- Integration data attached to a booking by the embed widget or an API client, such as
-- UTM values, ad click ids and the landing page, so the site's CRM can record where the
-- lead came from. A flat JSON object of string values, validated before it is written
-- (booking.EncodeMetadata), and delivered only in webhooks that select the "metadata"
-- field. Never shown to the attendee.
--
-- Nullable with no default: existing rows, and new bookings without metadata, read as
-- none. Reschedule, reassign and cancel update the row in place and leave it unchanged.
ALTER TABLE bookings ADD COLUMN metadata TEXT;

-- +goose Down
ALTER TABLE bookings DROP COLUMN metadata;
