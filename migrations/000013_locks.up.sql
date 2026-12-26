--archived by an admin, the author can't publish it again
ALTER TABLE labs ADD COLUMN locked BOOLEAN NOT NULL DEFAULT false;
--an account with classes can't be deleted, their students would lose them
ALTER TABLE classrooms DROP CONSTRAINT classrooms_owner_id_fkey,
    ADD CONSTRAINT classrooms_owner_id_fkey FOREIGN KEY (owner_id) REFERENCES users(id);
