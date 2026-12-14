CREATE TABLE sessions (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id          BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    lab_id           BIGINT NOT NULL REFERENCES labs(id),
    image_id         BIGINT NOT NULL REFERENCES images(id),  -- exact image used when the session started
    state            TEXT NOT NULL DEFAULT 'starting',
    sandbox_id       TEXT,                                   -- runtime handle, set once the sandbox exists
    started_at       TIMESTAMPTZ,
    last_activity_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at       TIMESTAMPTZ NOT NULL,
    ended_at         TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT sessions_state_valid CHECK (state IN ('starting', 'running', 'stopping', 'stopped', 'expired', 'failed'))
);

--at most one live session per user and lab (double click = INSERT ... ON CONFLICT)
CREATE UNIQUE INDEX sessions_one_active_idx ON sessions (user_id, lab_id) WHERE state IN ('starting', 'running');
--the reconcile loop looks for live sessions that expired
CREATE INDEX sessions_expiry_idx ON sessions (expires_at) WHERE state IN ('starting', 'running');
CREATE INDEX sessions_user_idx ON sessions (user_id);
CREATE INDEX sessions_lab_idx  ON sessions (lab_id);
