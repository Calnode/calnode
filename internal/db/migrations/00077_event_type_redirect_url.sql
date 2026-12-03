-- +goose Up
-- Where the booker goes after a confirmed booking: typically the operator's own thank-you
-- page, which is also where site analytics usually count the conversion. Requested in
-- discussion #268.
--
-- redirect_url is NULL when unset, and the booking page then shows its own final
-- confirmation. It is admin-configured, but it is still an open-redirect surface, so it
-- is validated when saved and again before the page navigates: an absolute https URL
-- with a host and no credentials, nothing else.
--
-- redirect_with_booking_id appends ?booking_id=<id> so the thank-you page can tie the
-- conversion to the booking. Off by default: the booking id is a lookup key
-- (GET /v1/bookings/{id} is public), so handing it to another site is the operator's call.
ALTER TABLE event_types ADD COLUMN redirect_url TEXT;
ALTER TABLE event_types ADD COLUMN redirect_with_booking_id INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE event_types DROP COLUMN redirect_with_booking_id;
ALTER TABLE event_types DROP COLUMN redirect_url;
