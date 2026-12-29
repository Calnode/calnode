-- +goose Up
-- Microsoft 365 app credentials, configurable from Settings like the Google ones. The
-- MICROSOFT_* environment variables stay the fallback.
ALTER TABLE server_settings ADD COLUMN microsoft_client_id TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN microsoft_client_secret_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN microsoft_tenant TEXT NOT NULL DEFAULT 'common';

-- +goose Down
ALTER TABLE server_settings DROP COLUMN microsoft_tenant;
ALTER TABLE server_settings DROP COLUMN microsoft_client_secret_enc;
ALTER TABLE server_settings DROP COLUMN microsoft_client_id;
