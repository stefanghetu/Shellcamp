CREATE TABLE lab_steps (
    id           BIGSERIAL PRIMARY KEY,
    lab_id       BIGINT NOT NULL REFERENCES labs(id) ON DELETE CASCADE,
    step_number  INT NOT NULL,
    title        TEXT NOT NULL,
    instructions TEXT NOT NULL DEFAULT '',
    hint         TEXT NOT NULL DEFAULT '',
    check_spec   JSONB NOT NULL DEFAULT '{}'::jsonb,  -- what the runtime verifies for this step
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT lab_steps_number_positive CHECK (step_number >= 1),
    -- deferrable so steps can be reordered inside one transaction
    CONSTRAINT lab_steps_lab_number_key UNIQUE (lab_id, step_number) DEFERRABLE INITIALLY DEFERRED
);
