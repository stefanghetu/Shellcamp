--catalog pages use keyset pagination on (published_at, id), newest first
--the first page passes a cursor past every lab: ('infinity', max bigint)

-- name: ListCatalog :many
SELECT l.id, l.slug, l.title, l.summary, l.difficulty, l.estimated_minutes, l.published_at,
       c.slug AS category_slug, c.name AS category_name
FROM labs l
JOIN categories c ON c.id = l.category_id
WHERE l.status = 'published'
  AND (l.published_at, l.id) < (sqlc.arg(cursor_at)::timestamptz, sqlc.arg(cursor_id)::bigint)
ORDER BY l.published_at DESC, l.id DESC
LIMIT sqlc.arg(page_size);

-- name: ListCatalogByCategory :many
SELECT l.id, l.slug, l.title, l.summary, l.difficulty, l.estimated_minutes, l.published_at,
       c.slug AS category_slug, c.name AS category_name
FROM labs l
JOIN categories c ON c.id = l.category_id
WHERE l.status = 'published'
  AND l.category_id = (SELECT cc.id FROM categories cc WHERE cc.slug = sqlc.arg(category_slug))
  AND (l.published_at, l.id) < (sqlc.arg(cursor_at)::timestamptz, sqlc.arg(cursor_id)::bigint)
ORDER BY l.published_at DESC, l.id DESC
LIMIT sqlc.arg(page_size);

--search stays ordered by date so it reuses the same cursor, the trigram index helps on rare words
-- name: SearchCatalog :many
SELECT l.id, l.slug, l.title, l.summary, l.difficulty, l.estimated_minutes, l.published_at,
       c.slug AS category_slug, c.name AS category_name
FROM labs l
JOIN categories c ON c.id = l.category_id
WHERE l.status = 'published'
  AND l.title ILIKE '%' || sqlc.arg(search)::text || '%'
  AND (l.published_at, l.id) < (sqlc.arg(cursor_at)::timestamptz, sqlc.arg(cursor_id)::bigint)
ORDER BY l.published_at DESC, l.id DESC
LIMIT sqlc.arg(page_size);

-- name: SearchCatalogByCategory :many
SELECT l.id, l.slug, l.title, l.summary, l.difficulty, l.estimated_minutes, l.published_at,
       c.slug AS category_slug, c.name AS category_name
FROM labs l
JOIN categories c ON c.id = l.category_id
WHERE l.status = 'published'
  AND l.category_id = (SELECT cc.id FROM categories cc WHERE cc.slug = sqlc.arg(category_slug))
  AND l.title ILIKE '%' || sqlc.arg(search)::text || '%'
  AND (l.published_at, l.id) < (sqlc.arg(cursor_at)::timestamptz, sqlc.arg(cursor_id)::bigint)
ORDER BY l.published_at DESC, l.id DESC
LIMIT sqlc.arg(page_size);
