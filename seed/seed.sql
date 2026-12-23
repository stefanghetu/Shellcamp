--dev data so the app has something to show, running it twice changes nothing
BEGIN;

--'!' is not a real hash so nobody can log in as admin until auth is done
INSERT INTO users (username, email, password_hash, display_name, role)
VALUES ('admin', 'admin@shellcamp.local', '!', 'Admin', 'admin')
ON CONFLICT DO NOTHING;

--runtime_ref is the name shellcampd knows: a docker tag or a directory under -images
INSERT INTO images (slug, version, description, runtime_ref, status)
VALUES ('alpine', '3', 'Alpine Linux, busybox tools', 'alpine', 'ready')
ON CONFLICT DO NOTHING;

INSERT INTO categories (slug, name, sort_order) VALUES
    ('linux-basics', 'Linux Basics', 1),
    ('permissions',  'Permissions',  2)
ON CONFLICT DO NOTHING;

--look ids up by slug, hardcoded ids would break after a db reset
INSERT INTO labs (slug, title, summary, category_id, image_id, author_id,
                  difficulty, estimated_minutes, status, published_at)
SELECT v.slug, v.title, v.summary, c.id, i.id, u.id,
       'beginner', v.minutes, 'published', now()
FROM (VALUES
    ('first-steps',      'First steps in the shell', 'Move around the filesystem and create directories.', 'linux-basics', 10),
    ('file-permissions', 'File permissions',         'Read and change permissions with ls -l and chmod.',   'permissions',  15)
) AS v(slug, title, summary, category_slug, minutes)
JOIN categories c ON c.slug = v.category_slug
JOIN images i     ON i.slug = 'alpine' AND i.version = '3'
JOIN users u      ON u.username = 'admin'
ON CONFLICT DO NOTHING;

--on conflict doesnt work with the deferrable (lab_id, step_number) key so i skip existing steps myself
--check_spec is the format of checks.ParseSpec, the shell runs as root so home is /root
INSERT INTO lab_steps (lab_id, step_number, title, instructions, hint, check_spec)
SELECT l.id, v.n, v.title, v.instructions, v.hint, v.spec::jsonb
FROM (VALUES
    ('first-steps', 1, 'Where am I?', 'Print the current directory with pwd.', 'Type pwd and press Enter.',
     '{"checks": [{"script": {"source": "true"}}]}'),
    ('first-steps', 2, 'Make a directory', 'Create a directory named projects in your home.', 'Use mkdir.',
     '{"checks": [{"script": {"source": "test -d /root/projects"}}]}'),
    ('first-steps', 3, 'Go inside', 'Create notes.txt inside ~/projects.', 'cd projects, then touch notes.txt.',
     '{"checks": [{"fileExists": {"path": "/root/projects/notes.txt"}}]}'),
    ('file-permissions', 1, 'Create a script', 'Create ~/hello.sh containing: echo hello', 'Use echo with >.',
     '{"checks": [{"fileContains": {"path": "/root/hello.sh", "substring": "echo hello"}}]}'),
    ('file-permissions', 2, 'Make it executable', 'Give the owner execute permission on ~/hello.sh.', 'chmod u+x',
     '{"checks": [{"script": {"source": "test -x /root/hello.sh"}}]}')
) AS v(lab_slug, n, title, instructions, hint, spec)
JOIN labs l ON l.slug = v.lab_slug
WHERE NOT EXISTS (
    SELECT 1 FROM lab_steps s WHERE s.lab_id = l.id AND s.step_number = v.n
);

COMMIT;
