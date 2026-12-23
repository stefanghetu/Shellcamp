--dev data so the app has something to show, running it twice changes nothing
BEGIN;

--'!' is not a real hash so nobody can log in as admin until auth is done
INSERT INTO users (username, email, password_hash, display_name, role)
VALUES ('admin', 'admin@shellcamp.local', '!', 'Admin', 'admin')
ON CONFLICT DO NOTHING;

--images live in /var/lib/shellcamp/images/<slug>/<version>/rootfs, the layout the runtime reads
INSERT INTO images (slug, version, description, rootfs_path, status)
VALUES ('ubuntu-base', '24.04', 'Ubuntu 24.04 base rootfs',
        '/var/lib/shellcamp/images/ubuntu-base/24.04/rootfs', 'ready')
ON CONFLICT DO NOTHING;

--syslab is a layer on top of ubuntu-base (strace and friends), a slug ending in -syslab gets the syslab profile
INSERT INTO images (slug, version, description, base_image_id, rootfs_path, status)
SELECT 'ubuntu-syslab', '24.04', 'ubuntu-base plus strace, for the system labs',
       b.id, '/var/lib/shellcamp/images/ubuntu-syslab/24.04/rootfs', 'ready'
FROM images b WHERE b.slug = 'ubuntu-base' AND b.version = '24.04'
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
JOIN images i     ON i.slug = 'ubuntu-base' AND i.version = '24.04'
JOIN users u      ON u.username = 'admin'
ON CONFLICT DO NOTHING;

--on conflict doesnt work with the deferrable (lab_id, step_number) key so i skip existing steps myself
--check_spec is the json of CheckRequest without the session, see checks.ParseSpec
INSERT INTO lab_steps (lab_id, step_number, title, instructions, hint, check_spec)
SELECT l.id, v.n, v.title, v.instructions, v.hint, v.spec::jsonb
FROM (VALUES
    ('first-steps', 1, 'Where am I?', 'Save the output of pwd to ~/where.txt.', 'pwd > ~/where.txt',
     '{"checks": [{"fileContains": {"path": "/root/where.txt", "substring": "/root"}}]}'),
    ('first-steps', 2, 'Make a directory', 'Create a directory named projects in your home.', 'Use mkdir.',
     '{"checks": [{"fileExists": {"path": "/root/projects"}}]}'),
    ('first-steps', 3, 'Go inside', 'Create notes.txt inside ~/projects.', 'cd projects, then touch notes.txt.',
     '{"checks": [{"fileExists": {"path": "/root/projects/notes.txt"}}]}'),
    ('file-permissions', 1, 'Create a script', 'Create ~/hello.sh containing: echo hello', 'Use echo with >.',
     '{"checks": [{"fileContains": {"path": "/root/hello.sh", "substring": "echo hello"}}]}'),
    ('file-permissions', 2, 'Make it executable', 'Give the owner execute permission on ~/hello.sh.', 'chmod u+x',
     '{"checks": [{"script": {"source": "test -x /root/hello.sh || { echo ''~/hello.sh is not executable''; exit 1; }"}}]}')
) AS v(lab_slug, n, title, instructions, hint, spec)
JOIN labs l ON l.slug = v.lab_slug
WHERE NOT EXISTS (
    SELECT 1 FROM lab_steps s WHERE s.lab_id = l.id AND s.step_number = v.n
);

COMMIT;
