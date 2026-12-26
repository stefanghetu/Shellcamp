--the admin, images, categories and the 7 basic labs, running it twice changes nothing
--TestLabs solves every step in a real sandbox, add the solution there when you add a step
BEGIN;

--'!' is not a real hash so nobody can log in as admin until it gets a password: bin/seed -admin-password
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
    ('permissions',  'Permissions',  2),
    ('files',        'Files and text', 3),
    ('scripting',    'Shell scripting', 4)
ON CONFLICT DO NOTHING;

--look ids up by slug, hardcoded ids would break after a db reset
INSERT INTO labs (slug, title, summary, category_id, image_id, author_id,
                  difficulty, estimated_minutes, status, published_at)
SELECT v.slug, v.title, v.summary, c.id, i.id, u.id,
       'beginner', v.minutes, 'published', now()
FROM (VALUES
    ('first-steps',      'First steps in the shell', 'Move around the filesystem and create directories.', 'linux-basics', 10),
    ('file-permissions', 'File permissions',         'Read and change permissions with ls -l and chmod.',   'permissions',  15),
    ('links',            'Hard and symbolic links',  'Two ways to give a file another name, and what happens when the file is gone.', 'files', 15),
    ('find-and-grep',    'Find and grep',            'Look for files by name and size, and for text inside them.', 'files', 20),
    ('archives',         'Archives with tar',        'Pack a directory, look inside the archive and unpack it somewhere else.', 'files', 15),
    ('shell-scripts',    'Your first shell scripts', 'Arguments, loops and exit codes.', 'scripting', 25),
    ('users-and-groups', 'Users and groups',         'Create a user, put it in a group and share a directory with that group.', 'permissions', 20)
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
     '{"checks": [{"script": {"source": "test -x /root/hello.sh || { echo ''~/hello.sh is not executable''; exit 1; }"}}]}'),
    ('links', 1, 'Another name', 'Write hello in ~/a.txt, then make ~/hard.txt a hard link to it.', 'ln a.txt hard.txt. ls -li shows the same inode number for both.',
     '{"checks": [{"script": {"source": "( test /root/a.txt -ef /root/hard.txt && ! test -L /root/hard.txt && grep -q hello /root/a.txt ) >/dev/null 2>&1 || { echo ''~/hard.txt is not a hard link to ~/a.txt''; exit 1; }"}}]}'),
    ('links', 2, 'A signpost', 'Make ~/soft.txt a symbolic link to ~/a.txt.', 'ln -s. In ls -l it has an arrow.',
     '{"checks": [{"script": {"source": "( test -L /root/soft.txt && test /root/soft.txt -ef /root/a.txt ) >/dev/null 2>&1 || { echo ''~/soft.txt is not a symbolic link to ~/a.txt''; exit 1; }"}}]}'),
    ('links', 3, 'Which one still works?', 'Delete ~/a.txt, then try to read both links. Leave them there.', 'rm a.txt. The data stays until its last hard link is gone.',
     '{"checks": [{"script": {"source": "( ! test -e /root/a.txt && test -L /root/soft.txt && ! test -e /root/soft.txt && grep -q hello /root/hard.txt ) >/dev/null 2>&1 || { echo ''~/a.txt should be gone, with both links still there''; exit 1; }"}}]}'),
    ('find-and-grep', 1, 'By name', 'Save the paths of all the files in /etc that end in .conf to ~/conf.txt.', 'find /etc -name with the pattern in quotes, or the shell expands it first.',
     '{"checks": [{"script": {"source": "( test -s /root/conf.txt && test \"$(find /etc -name \"*.conf\" | sort)\" = \"$(sort /root/conf.txt)\" ) >/dev/null 2>&1 || { echo ''~/conf.txt does not have exactly the .conf files of /etc''; exit 1; }"}}]}'),
    ('find-and-grep', 2, 'By size', 'Save the paths of the regular files in /usr/bin larger than 1 MiB to ~/big.txt.', 'find has -type f and -size. Plus means larger than: -size +1M.',
     '{"checks": [{"script": {"source": "( test -s /root/big.txt && test \"$(find /usr/bin -type f -size +1M | sort)\" = \"$(sort /root/big.txt)\" ) >/dev/null 2>&1 || { echo ''~/big.txt does not have exactly the files larger than 1 MiB''; exit 1; }"}}]}'),
    ('find-and-grep', 3, 'By content', 'Save the lines of /etc/passwd that do not contain nologin to ~/shells.txt.', 'grep -v turns the match around.',
     '{"checks": [{"script": {"source": "( test -s /root/shells.txt && grep -v nologin /etc/passwd | cmp - /root/shells.txt ) >/dev/null 2>&1 || { echo ''~/shells.txt does not have exactly the lines without nologin''; exit 1; }"}}]}'),
    ('archives', 1, 'Pack', 'Make a directory ~/site with a file index.html in it, then pack it as ~/site.tar.gz.', 'tar -czf <archive> <directory>. Run it from your home, so the paths inside start with site.',
     '{"checks": [{"script": {"source": "( tar -tzf /root/site.tar.gz | grep -qx site/index.html ) >/dev/null 2>&1 || { echo ''~/site.tar.gz has no site/index.html''; exit 1; }"}}]}'),
    ('archives', 2, 'Look inside', 'Save the list of files in the archive to ~/list.txt, without unpacking it.', 'The same command with -t instead of -c.',
     '{"checks": [{"script": {"source": "( test -s /root/list.txt && tar -tzf /root/site.tar.gz | cmp - /root/list.txt ) >/dev/null 2>&1 || { echo ''~/list.txt is not the list of the archive''; exit 1; }"}}]}'),
    ('archives', 3, 'Unpack', 'Unpack the archive in ~/backup.', 'tar -C says where, the directory has to be there already.',
     '{"checks": [{"script": {"source": "( test -f /root/backup/site/index.html ) >/dev/null 2>&1 || { echo ''there is no ~/backup/site/index.html''; exit 1; }"}}]}'),
    ('shell-scripts', 1, 'Arguments', 'Write ~/greet.sh, which prints Hello and its first argument: bash ~/greet.sh Ana prints Hello Ana.', 'The first argument is $1.',
     '{"checks": [{"script": {"source": "( test \"$(bash /root/greet.sh Ana)\" = \"Hello Ana\" && test \"$(bash /root/greet.sh Bob)\" = \"Hello Bob\" ) >/dev/null 2>&1 || { echo ''~/greet.sh Ana does not print Hello Ana''; exit 1; }"}}]}'),
    ('shell-scripts', 2, 'Loops', 'Write ~/sum.sh, which prints the sum of all its arguments.', 'for n in "$@" goes through them, $((a + b)) adds.',
     '{"checks": [{"script": {"source": "( test \"$(bash /root/sum.sh 1 2 3)\" = 6 && test \"$(bash /root/sum.sh 40 2)\" = 42 ) >/dev/null 2>&1 || { echo ''~/sum.sh 1 2 3 does not print 6''; exit 1; }"}}]}'),
    ('shell-scripts', 3, 'Exit codes', 'Write ~/exists.sh, which exits with 0 if the file in its first argument exists and with 3 if not.', 'test -e, or [ -e ... ], and exit with a number.',
     '{"checks": [{"script": {"source": "( bash /root/exists.sh /etc/passwd; test $? = 0 || exit 1; bash /root/exists.sh /missing; test $? = 3 ) >/dev/null 2>&1 || { echo ''~/exists.sh does not exit with 0 and 3''; exit 1; }"}}]}'),
    ('users-and-groups', 1, 'A new user', 'Create a user named maria, with a home directory.', 'useradd -m.',
     '{"checks": [{"userExists": {"name": "maria"}}, {"fileExists": {"path": "/home/maria"}}]}'),
    ('users-and-groups', 2, 'Into a group', 'Create the group devs and add maria to it.', 'groupadd, then usermod -aG. Without -a she loses her other groups.',
     '{"checks": [{"groupMember": {"user": "maria", "group": "devs"}}]}'),
    ('users-and-groups', 3, 'A shared directory', 'Create /srv/devs. It belongs to the group devs, who can read, write and enter it, and others can do nothing.', 'chgrp and chmod 770.',
     '{"checks": [{"script": {"source": "( test \"$(stat -c \"%G %a\" /srv/devs)\" = \"devs 770\" ) >/dev/null 2>&1 || { echo ''/srv/devs is not a directory of devs with mode 770''; exit 1; }"}}]}')
) AS v(lab_slug, n, title, instructions, hint, spec)
JOIN labs l ON l.slug = v.lab_slug
WHERE NOT EXISTS (
    SELECT 1 FROM lab_steps s WHERE s.lab_id = l.id AND s.step_number = v.n
);

COMMIT;
