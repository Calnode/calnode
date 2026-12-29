-- +goose Up
-- RSVP tracking without an email service that can receive: the answers are read from a
-- mailbox over IMAP. When mail goes out over SMTP, an empty host and user follow from the
-- SMTP settings.
ALTER TABLE server_settings ADD COLUMN rsvp_imap_host TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN rsvp_imap_user TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN rsvp_imap_pass_enc TEXT NOT NULL DEFAULT '';
-- Which mailbox was read up to where (mailer.Mailbox.Poll). Empty until it was opened once.
ALTER TABLE server_settings ADD COLUMN rsvp_imap_cursor TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE server_settings DROP COLUMN rsvp_imap_cursor;
ALTER TABLE server_settings DROP COLUMN rsvp_imap_pass_enc;
ALTER TABLE server_settings DROP COLUMN rsvp_imap_user;
ALTER TABLE server_settings DROP COLUMN rsvp_imap_host;
