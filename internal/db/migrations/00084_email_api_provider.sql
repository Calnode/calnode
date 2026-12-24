-- +goose Up
-- Sending through an email service's HTTP API (Brevo, Amazon SES, Postmark, ...), next to
-- SMTP and the Resend key from 00054. email_provider is what the admin chose: 'smtp',
-- 'resend' or an ID from mailer.APIProviders. Empty means no choice was made yet, and the
-- transport follows from the stored credentials as before.
--
-- One set of columns, not one per service: only one can deliver at a time, and changing the
-- provider clears the stored credentials so a key never reaches a service it is not for.
ALTER TABLE server_settings ADD COLUMN email_provider TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN email_api_key_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN email_api_secret_enc TEXT NOT NULL DEFAULT '';
-- Region, sending domain or project ID, depending on the service.
ALTER TABLE server_settings ADD COLUMN email_api_account TEXT NOT NULL DEFAULT '';
-- Overrides the service's default API address: another region, or a self-hosted instance.
ALTER TABLE server_settings ADD COLUMN email_api_url TEXT NOT NULL DEFAULT '';
-- Send over SMTP what the chosen email service fails to send.
ALTER TABLE server_settings ADD COLUMN email_smtp_fallback INTEGER NOT NULL DEFAULT 0;

-- RSVP tracking without Resend: when mail goes out over SMTP, the replies are read from a
-- mailbox over IMAP. Empty host and user follow from the SMTP settings.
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
ALTER TABLE server_settings DROP COLUMN email_smtp_fallback;
ALTER TABLE server_settings DROP COLUMN email_api_url;
ALTER TABLE server_settings DROP COLUMN email_api_account;
ALTER TABLE server_settings DROP COLUMN email_api_secret_enc;
ALTER TABLE server_settings DROP COLUMN email_api_key_enc;
ALTER TABLE server_settings DROP COLUMN email_provider;
