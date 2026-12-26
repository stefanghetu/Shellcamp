--for the popular sort
ALTER TABLE labs ADD COLUMN starts_count INT NOT NULL DEFAULT 0;
UPDATE labs l SET starts_count = (SELECT count(*) FROM sessions s WHERE s.lab_id = l.id);
CREATE INDEX labs_popular_sort_idx ON labs (starts_count, id) WHERE status = 'published';
