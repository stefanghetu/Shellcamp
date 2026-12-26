UPDATE labs SET status = 'draft' WHERE status = 'pending';
ALTER TABLE labs DROP CONSTRAINT labs_status_valid,
    ADD CONSTRAINT labs_status_valid CHECK (status IN ('draft', 'published', 'archived'));
