ALTER TABLE classrooms DROP CONSTRAINT classrooms_owner_id_fkey,
    ADD CONSTRAINT classrooms_owner_id_fkey FOREIGN KEY (owner_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE labs DROP COLUMN locked;
