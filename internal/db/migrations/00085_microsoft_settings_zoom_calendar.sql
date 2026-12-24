-- +goose Up
-- Microsoft 365 app credentials, configurable from Settings like the Google ones. The
-- MICROSOFT_* environment variables stay the fallback.
ALTER TABLE server_settings ADD COLUMN microsoft_client_id TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN microsoft_client_secret_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE server_settings ADD COLUMN microsoft_tenant TEXT NOT NULL DEFAULT 'common';

-- Zoom Calendar as a provider: widening a CHECK needs a table rebuild. Nothing references
-- calendar_connections (00049 explains why), so unlike 00073 this can stay in a transaction.
CREATE TABLE calendar_connections_new (
    id                 TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider           TEXT NOT NULL CHECK (provider IN ('google', 'microsoft', 'caldav', 'zoom')),
    access_token_enc   TEXT NOT NULL, -- '' for zoom, whose tokens live in zoom_connections
    refresh_token_enc  TEXT,
    calendar_id        TEXT NOT NULL,
    check_conflicts    INTEGER NOT NULL DEFAULT 1,
    is_destination     INTEGER NOT NULL DEFAULT 0,
    sync_token         TEXT,
    channel_expires_at TEXT,
    created_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    expiry_at          TEXT,
    account_kind       TEXT NOT NULL DEFAULT '',
    account_email      TEXT NOT NULL DEFAULT '',
    caldav_home_url    TEXT
);
INSERT INTO calendar_connections_new (
    id, user_id, provider, access_token_enc, refresh_token_enc, calendar_id, check_conflicts,
    is_destination, sync_token, channel_expires_at, created_at, expiry_at, account_kind,
    account_email, caldav_home_url)
SELECT
    id, user_id, provider, access_token_enc, refresh_token_enc, calendar_id, check_conflicts,
    is_destination, sync_token, channel_expires_at, created_at, expiry_at, account_kind,
    account_email, caldav_home_url
FROM calendar_connections;
DROP TABLE calendar_connections;
ALTER TABLE calendar_connections_new RENAME TO calendar_connections;

-- +goose Down
-- The widened CHECK stays, as in 00073. An older binary has no Zoom Calendar provider, so
-- its rows go; the Zoom connection for meeting links is kept.
DELETE FROM connection_calendars WHERE provider = 'zoom';
DELETE FROM calendar_connections WHERE provider = 'zoom';
ALTER TABLE server_settings DROP COLUMN microsoft_tenant;
ALTER TABLE server_settings DROP COLUMN microsoft_client_secret_enc;
ALTER TABLE server_settings DROP COLUMN microsoft_client_id;
