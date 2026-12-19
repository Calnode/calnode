-- +goose Up
-- Lets the operator hide the "Powered by Calnode" notice on public booking surfaces.
-- 0 keeps the notice, so existing installations look the same after upgrading.
ALTER TABLE server_settings ADD COLUMN hide_powered_by INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE server_settings DROP COLUMN hide_powered_by;
