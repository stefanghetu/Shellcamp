CREATE TABLE refresh_tokens (
    id          BIGSERIAL PRIMARY KEY,

    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash  TEXT NOT NULL,     --store only the hash not the real token
    expires_at  TIMESTAMPTZ NOT NULL,
    revoked_at  TIMESTAMPTZ,       --null = still valid otherwise logged out
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),


    CONSTRAINT refresh_tokens_hash_key UNIQUE (token_hash)
);

--tokens are often looked up by user
CREATE INDEX refresh_tokens_user_id_idx ON refresh_tokens (user_id);
