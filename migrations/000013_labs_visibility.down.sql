--without the column everything published is public, so what was hidden goes out of the catalog
UPDATE labs SET status = 'archived' WHERE status = 'published' AND visibility <> 'public';
ALTER TABLE labs DROP COLUMN visibility;
