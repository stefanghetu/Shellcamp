CREATE TABLE categories (
    id         BIGSERIAL PRIMARY KEY,
    slug       TEXT NOT NULL,
    name       TEXT NOT NULL,
    sort_order INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT categories_slug_format CHECK (slug ~ '^[a-z0-9-]{2,40}$'),
    CONSTRAINT categories_slug_key    UNIQUE (slug)
);
