--made-up data to try the app with: 200 users, 150 labs, 8 classrooms and some progress
--only for development, everybody has the same password, shellcamp1
BEGIN;
SELECT setseed(0.42); --same data every time

INSERT INTO users (username, email, password_hash, display_name, bio, visibility, created_at)
SELECT lower(f) || '_' || lower(l), lower(f) || '.' || lower(l) || '@example.com', '!', f || ' ' || l,
       CASE WHEN n % 3 = 0 THEN 'Learning Linux one lab at a time.' ELSE '' END,
       CASE WHEN n % 7 = 0 THEN 'private' ELSE 'public' END, now() - n * interval '1 day'
FROM (
    SELECT f, l, row_number() OVER (ORDER BY md5(f || l)) AS n
    FROM unnest(ARRAY['Ana','Andrei','Bianca','Bogdan','Carmen','Cristi','Dana','Elena','George','Ioana','Irina','Luca','Maria','Matei','Mihai','Oana','Paul','Radu','Sorin','Tudor']) f,
         unnest(ARRAY['Avram','Barbu','Dinu','Enache','Florea','Ionescu','Marin','Popa','Rusu','Stan']) l
) x
ON CONFLICT DO NOTHING;

INSERT INTO labs (slug, title, summary, category_id, image_id, author_id, difficulty, estimated_minutes, status, published_at, updated_at)
SELECT 'practice-' || n, topic || ' practice ' || n, 'Short exercises about ' || lower(topic) || '.',
       c.id, i.id, u.id, (ARRAY['beginner','intermediate','advanced'])[1 + n % 3], 5 + (n * 7) % 50,
       CASE WHEN n % 15 = 0 THEN 'draft' ELSE 'published' END,
       CASE WHEN n % 15 = 0 THEN NULL ELSE at END, at
FROM (
    SELECT n, now() - n * interval '37 hours' AS at,
           (ARRAY['Files','Pipes','Permissions','Processes','Scripting','Text','Signals','Archives'])[1 + n % 8] AS topic,
           (ARRAY['files','linux-basics','permissions','linux-basics','scripting','files','linux-basics','files'])[1 + n % 8] AS category
    FROM generate_series(1, 150) n
) x
JOIN categories c ON c.slug = x.category
JOIN images i ON i.slug = 'ubuntu-base' AND i.version = '24.04'
JOIN LATERAL (SELECT id FROM users WHERE email LIKE '%@example.com' ORDER BY id OFFSET x.n % 20 LIMIT 1) u ON true
ON CONFLICT DO NOTHING;

INSERT INTO lab_steps (lab_id, step_number, title, instructions, hint, check_spec)
SELECT l.id, n, 'Exercise ' || n, 'Create the file ~/exercise-' || n || '.txt.', 'touch',
       jsonb_build_object('checks', jsonb_build_array(jsonb_build_object('fileExists', jsonb_build_object('path', '/root/exercise-' || n || '.txt'))))
FROM labs l CROSS JOIN generate_series(1, 3) n
WHERE l.slug LIKE 'practice-%' AND NOT EXISTS (SELECT 1 FROM lab_steps s WHERE s.lab_id = l.id AND s.step_number = n);

CREATE EXTENSION IF NOT EXISTS pgcrypto;
UPDATE users SET password_hash = h FROM (SELECT crypt('shellcamp1', gen_salt('bf', 12)) AS h) x
WHERE password_hash = '!' AND (email LIKE '%@example.com' OR username = 'admin');

--students do the first steps of a few labs, like in real life
INSERT INTO step_completions (user_id, step_id, completed_at)
SELECT u.id, s.id, now() - random() * interval '60 days'
FROM users u
JOIN labs l ON l.status = 'published' AND (u.id * 31 + l.id * 17) % 23 = 0
JOIN lab_steps s ON s.lab_id = l.id AND s.step_number <= 1 + (u.id + l.id) % 3
WHERE u.email LIKE '%@example.com'
ON CONFLICT DO NOTHING;

--as if everybody who did a step started the lab once
UPDATE labs l SET starts_count = greatest(starts_count,
    (SELECT count(DISTINCT d.user_id) FROM step_completions d JOIN lab_steps s ON s.id = d.step_id WHERE s.lab_id = l.id));

INSERT INTO classrooms (owner_id, name, description, join_code, join_mode)
SELECT u.id, 'Operating Systems ' || (130 + n), 'Lab classes, group ' || (130 + n) || '.', 'DEMO000' || n,
       CASE WHEN n % 2 = 0 THEN 'request' ELSE 'open' END
FROM generate_series(1, 8) n
JOIN LATERAL (SELECT id FROM users WHERE email LIKE '%@example.com' ORDER BY id OFFSET n - 1 LIMIT 1) u ON true
ON CONFLICT DO NOTHING;

INSERT INTO classroom_members (classroom_id, user_id, status)
SELECT c.id, u.id, CASE WHEN c.join_mode = 'request' AND u.id % 9 = 0 THEN 'pending' ELSE 'accepted' END
FROM classrooms c JOIN users u ON u.email LIKE '%@example.com' AND u.id <> c.owner_id AND (u.id + c.id) % 8 = 0
WHERE c.join_code LIKE 'DEMO000_'
ON CONFLICT DO NOTHING;

INSERT INTO classroom_labs (classroom_id, lab_id, due_at)
SELECT c.id, l.id, now() + (l.id % 20 + 1) * interval '1 day'
FROM classrooms c JOIN labs l ON l.status = 'published' AND (l.slug IN ('first-steps', 'processes') OR l.slug LIKE 'practice-%' AND (l.id + c.id) % 40 = 0)
WHERE c.join_code LIKE 'DEMO000_'
ON CONFLICT DO NOTHING;

COMMIT;
