CREATE EXTENSION IF NOT EXISTS pg_trgm;  -- for fuzzy title search

CREATE TABLE labs (
    id                BIGSERIAL PRIMARY KEY,
    slug              TEXT NOT NULL,
    title             TEXT NOT NULL,
    summary           TEXT NOT NULL DEFAULT '',
    description       TEXT NOT NULL DEFAULT '',
    category_id       BIGINT NOT NULL REFERENCES categories(id),
    image_id          BIGINT NOT NULL REFERENCES images(id),
    author_id         BIGINT REFERENCES users(id) ON DELETE SET NULL,
    difficulty        TEXT NOT NULL DEFAULT 'beginner',
    estimated_minutes INT NOT NULL DEFAULT 15,
    status            TEXT NOT NULL DEFAULT 'draft',
    published_at      TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT labs_slug_format      CHECK (slug ~ '^[a-z0-9-]{3,60}$'),
    CONSTRAINT labs_difficulty_valid CHECK (difficulty IN ('beginner', 'intermediate', 'advanced')),
    CONSTRAINT labs_status_valid     CHECK (status IN ('draft', 'published', 'archived')),
    CONSTRAINT labs_minutes_positive CHECK (estimated_minutes > 0),
    -- a published lab must have a publish date (the catalog sorts on it)
    CONSTRAINT labs_published_has_date CHECK (status <> 'published' OR published_at IS NOT NULL),
    CONSTRAINT labs_slug_key UNIQUE (slug)
);

-- catalog with keyset pagination: only published labs, newest first
CREATE INDEX labs_catalog_idx  ON labs (published_at DESC, id DESC) WHERE status = 'published';
CREATE INDEX labs_category_idx ON labs (category_id, published_at DESC, id DESC) WHERE status = 'published';
CREATE INDEX labs_title_trgm_idx ON labs USING GIN (title gin_trgm_ops);
CREATE INDEX labs_image_idx ON labs (image_id);
