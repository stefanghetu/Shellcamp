CREATE TABLE step_completions (
    id           BIGSERIAL PRIMARY KEY,
    user_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    step_id      BIGINT NOT NULL REFERENCES lab_steps(id) ON DELETE CASCADE,
    session_id   UUID REFERENCES sessions(id) ON DELETE SET NULL,  -- progress survives session cleanup
    completed_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT step_completions_user_step_key UNIQUE (user_id, step_id)
);

CREATE INDEX step_completions_step_idx ON step_completions (step_id);
