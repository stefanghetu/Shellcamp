--pending: its author asked to publish it, an admin has to approve
ALTER TABLE labs DROP CONSTRAINT labs_status_valid,
    ADD CONSTRAINT labs_status_valid CHECK (status IN ('draft', 'pending', 'published', 'archived'));
