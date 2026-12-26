--full-text search over title and summary, 'simple' keeps command names like ls and ps as they are
ALTER TABLE labs ADD COLUMN search_vec tsvector GENERATED ALWAYS AS (
    setweight(to_tsvector('simple', title), 'A') || setweight(to_tsvector('simple', summary), 'B')
) STORED;

CREATE INDEX labs_search_idx ON labs USING GIN (search_vec);
CREATE INDEX labs_author_idx ON labs (author_id);
--the other catalog sorts, published_at already has labs_catalog_idx
CREATE INDEX labs_title_sort_idx   ON labs (lower(title), id)      WHERE status = 'published';
CREATE INDEX labs_minutes_sort_idx ON labs (estimated_minutes, id) WHERE status = 'published';

--one live session per user, whatever the lab
--databases from before the api enforced it may have more, keep only the newest
UPDATE sessions s SET state = 'stopped', ended_at = now()
WHERE s.state IN ('starting', 'running') AND EXISTS (
    SELECT 1 FROM sessions n
    WHERE n.user_id = s.user_id AND n.state IN ('starting', 'running') AND (n.created_at, n.id) > (s.created_at, s.id)
);
DROP INDEX sessions_one_active_idx;
CREATE UNIQUE INDEX sessions_one_active_idx ON sessions (user_id) WHERE state IN ('starting', 'running');

--open = the code is enough, request = a teacher has to accept
ALTER TABLE classrooms
    ADD COLUMN description TEXT NOT NULL DEFAULT '',
    ADD COLUMN join_mode   TEXT NOT NULL DEFAULT 'open',
    ADD CONSTRAINT classrooms_join_mode_valid CHECK (join_mode IN ('open', 'request'));
--a rejected request is just deleted
ALTER TABLE classroom_members
    ADD COLUMN status TEXT NOT NULL DEFAULT 'accepted',
    ADD CONSTRAINT classroom_members_status_valid CHECK (status IN ('pending', 'accepted'));
