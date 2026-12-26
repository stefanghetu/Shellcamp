--without the column a pending request would turn into a member
DELETE FROM classroom_members WHERE status = 'pending';
ALTER TABLE classroom_members DROP COLUMN status;
ALTER TABLE classrooms DROP COLUMN description, DROP COLUMN join_mode;

DROP INDEX sessions_one_active_idx;
CREATE UNIQUE INDEX sessions_one_active_idx ON sessions (user_id, lab_id) WHERE state IN ('starting', 'running');

DROP INDEX labs_minutes_sort_idx, labs_title_sort_idx, labs_author_idx, labs_search_idx;
ALTER TABLE labs DROP COLUMN search_vec;
