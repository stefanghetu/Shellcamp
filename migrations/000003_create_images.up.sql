CREATE TABLE images (
    id            BIGSERIAL PRIMARY KEY,
    slug          TEXT NOT NULL,
    version       TEXT NOT NULL,
    description   TEXT NOT NULL DEFAULT '',
    base_image_id BIGINT REFERENCES images(id) ON DELETE RESTRICT,  -- lower layer, NULL = base image
    rootfs_path   TEXT NOT NULL,
    digest        TEXT,
    size_bytes    BIGINT,
    status        TEXT NOT NULL DEFAULT 'building',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT images_slug_format  CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,48}$'),
    CONSTRAINT images_status_valid CHECK (status IN ('building', 'ready', 'failed', 'deprecated')),
    CONSTRAINT images_slug_version_key UNIQUE (slug, version)
);

CREATE INDEX images_base_image_idx ON images (base_image_id);
