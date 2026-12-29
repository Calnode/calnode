-- +goose Up
-- What some email services in mailer.APIProviders need besides the API key from 00084:
-- a secret key, a region, or an address other than the service's default.
ALTER TABLE server_settings ADD COLUMN email_api_secret_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN email_api_region TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN email_api_url TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE server_settings DROP COLUMN email_api_url;
ALTER TABLE server_settings DROP COLUMN email_api_region;
ALTER TABLE server_settings DROP COLUMN email_api_secret_enc;
