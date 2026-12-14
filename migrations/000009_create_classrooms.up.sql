CREATE TABLE classrooms (
    id         BIGSERIAL PRIMARY KEY,
    owner_id   BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    join_code  TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT classrooms_join_code_key UNIQUE (join_code)
);

CREATE INDEX classrooms_owner_idx ON classrooms (owner_id);

CREATE TABLE classroom_members (
    classroom_id BIGINT NOT NULL REFERENCES classrooms(id) ON DELETE CASCADE,
    user_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role         TEXT NOT NULL DEFAULT 'student',
    joined_at    TIMESTAMPTZ NOT NULL DEFAULT now(),

    PRIMARY KEY (classroom_id, user_id),
    CONSTRAINT classroom_members_role_valid CHECK (role IN ('student', 'teacher'))
);

CREATE INDEX classroom_members_user_idx ON classroom_members (user_id);

CREATE TABLE classroom_labs (
    classroom_id BIGINT NOT NULL REFERENCES classrooms(id) ON DELETE CASCADE,
    lab_id       BIGINT NOT NULL REFERENCES labs(id) ON DELETE CASCADE,
    assigned_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    due_at       TIMESTAMPTZ,

    PRIMARY KEY (classroom_id, lab_id)
);

CREATE INDEX classroom_labs_lab_idx ON classroom_labs (lab_id);
