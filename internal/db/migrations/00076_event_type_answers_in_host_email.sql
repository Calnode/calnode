-- +goose Up
-- Whether the host's new-booking email lists the attendee's intake answers, so the
-- context they gave (company, topic, phone number...) is where the host looks right
-- before the call instead of only in the admin UI. Requested in discussion #264.
--
-- Default 0: intake answers are often the sensitive part of a booking (a phone number,
-- free text about a person or a condition), and an email is a copy that leaves Calnode,
-- so it has to be chosen per event type and never inherited by surprise. Only the host's
-- own notification carries them. The attendee's emails and the calendar event do not:
-- the event description is visible to the attendee in their invite on Google, Microsoft
-- and CalDAV alike, which is why that half of #264 was not taken.
ALTER TABLE event_types ADD COLUMN answers_in_host_email INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE event_types DROP COLUMN answers_in_host_email;
