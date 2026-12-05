CREATE TABLE users (
    id            BIGSERIAL PRIMARY KEY,
    username      TEXT NOT NULL,
    email         TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    display_name  TEXT NOT NULL DEFAULT '',
    bio           TEXT NOT NULL DEFAULT '',
    avatar_url    TEXT,
    role          TEXT NOT NULL DEFAULT 'member',
    visibility    TEXT NOT NULL DEFAULT 'public',
    banned_at     TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT users_username_format  CHECK (username ~ '^[a-z0-9_]{3,20}$'),
    --emails are stored lowercase, the app normalizes them before insert and lookup
    CONSTRAINT users_email_lowercase  CHECK (email = lower(email)),
    --no guest role guest = unauthenticated
    CONSTRAINT users_role_valid       CHECK (role IN ('member', 'admin')),
    CONSTRAINT users_visibility_valid CHECK (visibility IN ('public', 'private')),

    --username is already lowercase-only (see CHECK) so a plain UNIQUE is enough
    CONSTRAINT users_username_key     UNIQUE (username),
    CONSTRAINT users_email_key        UNIQUE (email)
);
