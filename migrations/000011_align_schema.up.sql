-- images: how the runtime starts them. runtime_ref is the name shellcampd knows
-- (a directory under -images on native, an image tag on docker), not a path.
ALTER TABLE images RENAME COLUMN rootfs_path TO runtime_ref;
ALTER TABLE images
    ADD COLUMN profile    TEXT NOT NULL DEFAULT 'default',
    ADD COLUMN memory_mb  INT  NOT NULL DEFAULT 256,
    ADD COLUMN cpu_millis INT  NOT NULL DEFAULT 1000,
    ADD COLUMN pids       INT  NOT NULL DEFAULT 256,
    ADD CONSTRAINT images_profile_valid CHECK (profile IN ('default', 'syslab')),
    ADD CONSTRAINT images_limits_valid  CHECK (memory_mb BETWEEN 32 AND 4096 AND cpu_millis BETWEEN 100 AND 8000 AND pids BETWEEN 16 AND 4096);

-- labs: visibility, popularity, full-text search
ALTER TABLE labs
    ADD COLUMN visibility        TEXT   NOT NULL DEFAULT 'public',
    ADD COLUMN starts_count      BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN completions_count BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN search_vec tsvector GENERATED ALWAYS AS (
        setweight(to_tsvector('simple', title), 'A') || setweight(to_tsvector('simple', summary), 'B')
    ) STORED,
    ADD CONSTRAINT labs_visibility_valid CHECK (visibility IN ('public', 'unlisted', 'private'));

CREATE INDEX labs_search_idx  ON labs USING GIN (search_vec);
CREATE INDEX labs_author_idx  ON labs (author_id);
-- one index per catalog sort, the id breaks ties
CREATE INDEX labs_popular_idx ON labs (starts_count, id)       WHERE status = 'published' AND visibility = 'public';
CREATE INDEX labs_updated_idx ON labs (updated_at, id)         WHERE status = 'published' AND visibility = 'public';
CREATE INDEX labs_title_idx   ON labs (lower(title), id)       WHERE status = 'published' AND visibility = 'public';
CREATE INDEX labs_minutes_idx ON labs (estimated_minutes, id)  WHERE status = 'published' AND visibility = 'public';

-- sessions: one live session per user, whatever the lab
DROP INDEX sessions_one_active_idx;
CREATE UNIQUE INDEX sessions_one_active_idx ON sessions (user_id) WHERE state IN ('starting', 'running');
ALTER TABLE sessions
    ADD COLUMN end_reason TEXT NOT NULL DEFAULT '',
    ADD COLUMN extensions INT  NOT NULL DEFAULT 0,
    ADD CONSTRAINT sessions_expiry_valid     CHECK (expires_at > created_at),
    ADD CONSTRAINT sessions_extensions_valid CHECK (extensions BETWEEN 0 AND 2);

-- untrusted: the step was verified by a script inside the sandbox, root there can fake it
ALTER TABLE step_completions ADD COLUMN untrusted BOOLEAN NOT NULL DEFAULT false;

-- classrooms: open (the code is enough) or request (a teacher accepts)
ALTER TABLE classrooms
    ADD COLUMN description TEXT NOT NULL DEFAULT '',
    ADD COLUMN join_mode   TEXT NOT NULL DEFAULT 'request',
    ADD CONSTRAINT classrooms_join_mode_valid CHECK (join_mode IN ('open', 'request'));
ALTER TABLE classroom_members
    ADD COLUMN status TEXT NOT NULL DEFAULT 'accepted',
    ADD CONSTRAINT classroom_members_status_valid CHECK (status IN ('pending', 'accepted', 'rejected'));
ALTER TABLE classroom_labs
    ADD COLUMN position INT NOT NULL DEFAULT 0,
    ADD CONSTRAINT classroom_labs_due_valid CHECK (due_at IS NULL OR due_at > assigned_at);
