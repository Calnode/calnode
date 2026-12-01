-- +goose Up
-- Event-type visibility (#272): replace the is_public boolean with a four-state column.
--
-- is_public=1 -> public, is_public=0 -> private. Existing drafts must stay unbookable:
-- nothing is reinterpreted as unlisted or internal.
--
-- 'internal' is allowed by the CHECK now even though nothing may set it yet (the API
-- rejects it until optional authentication lands, step 2 / #269). Including it here
-- avoids a table rebuild later, which in SQLite means recreating the table and every
-- index on it.
ALTER TABLE event_types ADD COLUMN visibility TEXT NOT NULL DEFAULT 'public'
    CHECK (visibility IN ('public', 'unlisted', 'internal', 'private'));

UPDATE event_types SET visibility = CASE WHEN is_public = 1 THEN 'public' ELSE 'private' END;

ALTER TABLE event_types DROP COLUMN is_public;

-- +goose Down
-- Lossy by nature: unlisted and internal have no is_public equivalent, so both collapse
-- to not-public (=0). Documented rather than pretended away.
ALTER TABLE event_types ADD COLUMN is_public INTEGER NOT NULL DEFAULT 0;
UPDATE event_types SET is_public = CASE WHEN visibility = 'public' THEN 1 ELSE 0 END;
ALTER TABLE event_types DROP COLUMN visibility;
