--public = in the catalog, unlisted = only with the link, private = the author and the classes that have it
ALTER TABLE labs
    ADD COLUMN visibility TEXT NOT NULL DEFAULT 'public',
    ADD CONSTRAINT labs_visibility_valid CHECK (visibility IN ('public', 'unlisted', 'private'));
