-- +goose Up
-- Who booked or moved this booking into a time the public calendar would not have
-- offered (#270). An owner or admin can do that through the MCP tools with
-- skip_availability, which skips minimum notice, the booking window and the hosts'
-- availability windows, never the double-booking check.
--
-- NULL means the booking sits in a normally bookable slot; otherwise it holds the id
-- of the user who used the override. The column describes where the booking currently
-- sits, so a later normal reschedule sets it back to NULL.
--
-- Nullable with no default, so existing rows read as "no override". No foreign key on
-- purpose: removing a user must neither be blocked by this record nor silently erase it.
ALTER TABLE bookings ADD COLUMN availability_override_by TEXT;

-- +goose Down
ALTER TABLE bookings DROP COLUMN availability_override_by;
