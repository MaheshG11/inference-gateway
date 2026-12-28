CREATE TABLE IF NOT EXISTS users (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text        NOT NULL,
    password_hash text        NOT NULL,
    active        boolean     NOT NULL DEFAULT true,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

-- One account per email, whatever its upper and lower case.
CREATE UNIQUE INDEX IF NOT EXISTS users_email_key ON users (lower(email));

-- One row per device that is logged in.
CREATE TABLE IF NOT EXISTS login_sessions (
    token_hash   bytea       PRIMARY KEY, -- never the token itself
    user_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    logged_in_at timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS login_sessions_user ON login_sessions (user_id, logged_in_at);
