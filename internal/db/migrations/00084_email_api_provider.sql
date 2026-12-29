-- +goose Up
-- Sending through an email service's HTTP API, next to SMTP and the Resend key from 00054.
-- email_provider is what the admin chose: 'smtp', 'resend' or an ID from
-- mailer.APIProviders. Empty means no choice was made yet, and the transport follows from
-- the stored credentials as before.
--
-- One set of columns, not one per service: only one can deliver at a time, and changing the
-- provider clears the stored credentials so a key never reaches a service it is not for.
ALTER TABLE server_settings ADD COLUMN email_provider TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN email_api_key_enc TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE server_settings DROP COLUMN email_api_key_enc;
ALTER TABLE server_settings DROP COLUMN email_provider;
