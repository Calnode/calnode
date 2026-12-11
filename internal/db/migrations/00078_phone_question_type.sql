-- +goose NO TRANSACTION
-- A 'phone' intake-question type (discussion #260): a tel input whose answer is stored
-- normalised to E.164 (+48600100200), so it is safe to hand to an SMS gateway, a CRM or
-- a dialler, with the attendee's own input kept alongside in booking_answers.raw_value.
--
-- event_type_questions.default_country_code (e.g. '+48') is applied only to a number
-- written without an international prefix; one typed as +44... or 0044... keeps its own
-- country. NULL means no default: such a number must then carry its prefix, and a
-- national-format one is refused rather than stored unnormalised.
--
-- Widening the type CHECK is the 00042/00073 table rebuild: NO TRANSACTION +
-- foreign_keys=OFF, because booking_answers.question_id references this table with
-- ON DELETE CASCADE (00014), so a DROP TABLE with foreign keys enabled would delete every
-- intake answer, and PRAGMA foreign_keys is a no-op inside a transaction. The table has
-- had the same columns since 00001 and no indexes.

-- +goose Up
PRAGMA foreign_keys=OFF;

CREATE TABLE event_type_questions_new (
    id                   TEXT PRIMARY KEY,
    event_type_id        TEXT NOT NULL REFERENCES event_types(id) ON DELETE CASCADE,
    label                TEXT NOT NULL,
    type                 TEXT NOT NULL CHECK (type IN ('text', 'select', 'checkbox', 'phone')),
    options              TEXT,           -- JSON array; used for type='select'
    required             INTEGER NOT NULL DEFAULT 0,
    position             INTEGER NOT NULL DEFAULT 0,
    default_country_code TEXT            -- '+48' etc.; type='phone' only
);
INSERT INTO event_type_questions_new (id, event_type_id, label, type, options, required, position)
    SELECT id, event_type_id, label, type, options, required, position FROM event_type_questions;
DROP TABLE event_type_questions;
ALTER TABLE event_type_questions_new RENAME TO event_type_questions;

PRAGMA foreign_keys=ON;

-- What the attendee typed, for a phone answer whose value was normalised. NULL otherwise.
ALTER TABLE booking_answers ADD COLUMN raw_value TEXT;

-- +goose Down
-- The widened CHECK stays (as in 00042, 00071 and 00073). An older binary does not know
-- 'phone', so those questions become free-text ones; their stored answers are already
-- plain E.164 strings and read fine as text.
UPDATE event_type_questions SET type = 'text', default_country_code = NULL WHERE type = 'phone';
ALTER TABLE booking_answers DROP COLUMN raw_value;
ALTER TABLE event_type_questions DROP COLUMN default_country_code;
