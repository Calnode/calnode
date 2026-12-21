-- +goose Up
-- Optional TOTP two-factor authentication for the admin sign-in.

-- One enrolment per user. secret_enc is encrypted with the vault key like the
-- other *_enc columns. confirmed_at is NULL until the user has proved their app
-- produces codes; only a confirmed row is asked for at sign-in.
CREATE TABLE user_totp (
    user_id        TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    secret_enc     TEXT NOT NULL,
    confirmed_at   TEXT,
    last_step      INTEGER NOT NULL DEFAULT 0, -- newest time step accepted; blocks replay
    attempts       INTEGER NOT NULL DEFAULT 0, -- code guesses in the current window
    attempts_since TEXT
);

-- Single-use codes for a lost authenticator, stored hashed.
CREATE TABLE totp_recovery_codes (
    user_id   TEXT NOT NULL REFERENCES user_totp(user_id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    used_at   TEXT,
    PRIMARY KEY (user_id, code_hash)
);

-- A first factor that passed and is waiting for its code. It is not a session
-- and authenticates nothing but the code check.
CREATE TABLE login_challenges (
    token_hash TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TEXT NOT NULL
);
CREATE INDEX idx_login_challenges_user_id ON login_challenges(user_id);

-- +goose Down
DROP TABLE login_challenges;
DROP TABLE totp_recovery_codes;
DROP TABLE user_totp;
