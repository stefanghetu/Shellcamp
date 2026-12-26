--or what was hidden would become public
UPDATE labs SET status = 'archived' WHERE status = 'published' AND visibility <> 'public';
ALTER TABLE labs DROP COLUMN visibility;
