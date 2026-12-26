--made-up data for development, everybody has the password shellcamp1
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

--the first version had 150 empty ones; out of the catalog, the progress on them stays
UPDATE labs SET status = 'archived' WHERE slug ~ '^practice-[0-9]+$' AND status = 'published';

--30 short labs, one idea in each: category, difficulty, minutes, title, task, hint, script that checks it
CREATE TEMP TABLE practice (n SERIAL, category TEXT, difficulty TEXT, minutes INT, title TEXT, task TEXT, hint TEXT, source TEXT) ON COMMIT DROP;
INSERT INTO practice (category, difficulty, minutes, title, task, hint, source) VALUES
    ('linux-basics', 'beginner', 5, 'Environment variables',
     'Save the value of the variable HOME to ~/home.txt.',
     'echo prints it, with a $ in front of the name.',
     'grep -qx /root /root/home.txt'),
    ('linux-basics', 'beginner', 5, 'Copying files',
     'Copy /etc/os-release to ~/backup.txt.',
     'cp <from> <to>',
     'cmp -s /etc/os-release /root/backup.txt'),
    ('linux-basics', 'beginner', 5, 'Renaming files',
     'Create ~/old.txt, then rename it to ~/new.txt.',
     'mv also renames.',
     '[ -e /root/new.txt ] && [ ! -e /root/old.txt ]'),
    ('linux-basics', 'beginner', 5, 'Hidden files',
     'Create a hidden file named .secret in your home.',
     'A name that starts with a dot is hidden. ls -a shows it.',
     '[ -f /root/.secret ]'),
    ('linux-basics', 'beginner', 10, 'Wildcards',
     'Make ~/logs with a.log, b.log and c.txt in it, then delete both .log files with one command.',
     '* stands for any name.',
     '[ -e /root/logs/c.txt ] && ! ls /root/logs/*.log'),
    ('linux-basics', 'intermediate', 10, 'Aliases',
     'Add the alias now, for the command date, to ~/.bashrc.',
     'The line is alias name=command. New shells read the file.',
     'grep -qE "^alias now=.?date" /root/.bashrc'),
    ('linux-basics', 'beginner', 5, 'Where programs live',
     'Save the full path of the program ls to ~/ls.txt.',
     'which',
     'grep -qE "^(/usr)?/bin/ls$" /root/ls.txt'),
    ('linux-basics', 'beginner', 5, 'Disk usage',
     'Save the size of /etc, as du -s prints it, to ~/size.txt.',
     'du -s /etc',
     'grep -qE "^[0-9]+[[:space:]]+/etc/?$" /root/size.txt'),
    ('linux-basics', 'intermediate', 5, 'Timestamps',
     'Create ~/past.txt, last changed on 1 January 2020.',
     'touch -d takes a date.',
     '[ "$(date -r /root/past.txt +%F)" = 2020-01-01 ]'),
    ('linux-basics', 'beginner', 5, 'The kernel',
     'Save the release of the running kernel to ~/kernel.txt.',
     'uname -r',
     '[ "$(cat /root/kernel.txt)" = "$(uname -r)" ]'),
    ('files', 'beginner', 10, 'Head and tail',
     'Save lines 3 to 5 of /etc/passwd to ~/lines.txt.',
     'head takes the first lines, tail the last ones of those.',
     'sed -n 3,5p /etc/passwd | cmp -s - /root/lines.txt'),
    ('files', 'beginner', 5, 'Sorting',
     'Save the lines of /etc/passwd, sorted, to ~/sorted.txt.',
     'sort',
     'sort /etc/passwd | cmp -s - /root/sorted.txt'),
    ('files', 'beginner', 10, 'Duplicates',
     'Write red, blue and red to ~/colors.txt, one on a line, then save each color once to ~/unique.txt.',
     'sort -u',
     'grep -c red /root/colors.txt | grep -qx 2 && [ "$(sort /root/unique.txt | xargs)" = "blue red" ]'),
    ('files', 'intermediate', 10, 'Columns',
     'Save the user names, the first column of /etc/passwd, to ~/names.txt.',
     'cut -d says what is between the columns, -f which one to keep.',
     'cut -d: -f1 /etc/passwd | cmp -s - /root/names.txt'),
    ('files', 'intermediate', 10, 'Replacing text',
     'Copy /etc/passwd to ~/passwd.txt, then replace every bash in the copy with zsh.',
     'sed -i changes the file itself: s/old/new/g.',
     'grep -q zsh /root/passwd.txt && ! grep -q bash /root/passwd.txt'),
    ('files', 'beginner', 5, 'Upper case',
     'Save /etc/os-release in capital letters to ~/upper.txt.',
     'tr reads only its standard input: tr a-z A-Z < file.',
     'tr a-z A-Z < /etc/os-release | cmp -s - /root/upper.txt'),
    ('files', 'beginner', 5, 'Comparing files',
     'Save the output of diff for /etc/passwd and /etc/group to ~/changes.txt.',
     'diff <first> <second>',
     'diff /etc/passwd /etc/group | cmp -s - /root/changes.txt'),
    ('files', 'beginner', 5, 'Compression',
     'Save /etc/passwd compressed as ~/passwd.gz.',
     'gzip -c writes to standard output and leaves the file alone.',
     'zcat /root/passwd.gz | cmp -s - /etc/passwd'),
    ('files', 'intermediate', 5, 'Checksums',
     'Save the SHA-256 checksum of /etc/passwd to ~/sum.txt, as sha256sum prints it.',
     'sha256sum -c ~/sum.txt tells later if the file changed.',
     'cd /etc && sha256sum -c --status /root/sum.txt'),
    ('files', 'beginner', 5, 'File types',
     'Save what file says about /usr/bin/bash to ~/type.txt.',
     'file looks at the contents, not at the name.',
     'grep -q ELF /root/type.txt'),
    ('files', 'advanced', 15, 'Sums with awk',
     'Save the sum of the third column of /etc/passwd, the user ids, to ~/total.txt.',
     'awk -F: adds in {s += $3} and prints in END.',
     '[ "$(cat /root/total.txt)" = "$(awk -F: ''{s += $3} END {print s}'' /etc/passwd)" ]'),
    ('permissions', 'intermediate', 10, 'Default permissions',
     'Set the umask so that new files are only for you, then create ~/private.txt.',
     'umask says which rights to leave out: 077.',
     '[ "$(stat -c %a /root/private.txt)" = 600 ]'),
    ('permissions', 'beginner', 5, 'Owners',
     'Create ~/web.txt and give it to the user www-data.',
     'chown <user> <file>',
     '[ "$(stat -c %U /root/web.txt)" = www-data ]'),
    ('permissions', 'advanced', 10, 'The sticky bit',
     'Make the directory ~/shared, where everyone can write but only delete their own files, like /tmp.',
     'ls -ld /tmp ends in t. In numbers it is a 1 in front.',
     '[ "$(stat -c %a /root/shared)" = 1777 ]'),
    ('permissions', 'intermediate', 10, 'Whole directories',
     'Create ~/app/bin/run, then take all rights of others away from ~/app and all that is in it.',
     'chmod -R goes through everything, o-rwx is for others.',
     '[ -e /root/app/bin/run ] && [ -z "$(find /root/app -perm /007)" ]'),
    ('scripting', 'beginner', 10, 'Arithmetic',
     'Write ~/double.sh, which prints twice its argument.',
     '$(( )) does the math.',
     '[ "$(bash /root/double.sh 21)" = 42 ]'),
    ('scripting', 'beginner', 10, 'Conditions',
     'Write ~/sign.sh, which prints negative if its argument is below 0 and positive if not.',
     'if [ "$1" -lt 0 ]; then',
     '[ "$(bash /root/sign.sh -3)" = negative ] && [ "$(bash /root/sign.sh 7)" = positive ]'),
    ('scripting', 'intermediate', 10, 'Reading input',
     'Write ~/hello.sh, which reads a name from its input and prints Hello and the name.',
     'read name puts a line in $name.',
     '[ "$(echo Ana | bash /root/hello.sh)" = "Hello Ana" ]'),
    ('scripting', 'intermediate', 15, 'While loops',
     'Write ~/countdown.sh, which counts down from its argument to 1, one number on a line.',
     'while [ $n -gt 0 ]; do ... done',
     '[ "$(bash /root/countdown.sh 4 | xargs)" = "4 3 2 1" ]'),
    ('scripting', 'advanced', 10, 'Here documents',
     'Write ~/motd.sh, which prints three lines with a single cat.',
     'cat << END takes the lines up to END.',
     '[ "$(bash /root/motd.sh | wc -l)" = 3 ] && grep -q "<<" /root/motd.sh');

INSERT INTO labs (slug, title, summary, category_id, image_id, author_id, difficulty, estimated_minutes, status, published_at, updated_at)
SELECT 'practice-' || replace(lower(p.title), ' ', '-'), p.title, p.task, c.id, i.id, u.id, p.difficulty, p.minutes, CASE WHEN p.n > 28 THEN 'pending' ELSE 'published' END, --two for the admin to approve
       CASE WHEN p.n > 28 THEN NULL ELSE now() - p.n * interval '37 hours' END, now() - p.n * interval '37 hours'
FROM practice p
JOIN categories c ON c.slug = p.category
JOIN images i ON i.slug = 'ubuntu-base' AND i.version = '24.04'
JOIN LATERAL (SELECT id FROM users WHERE email LIKE '%@example.com' ORDER BY id OFFSET p.n % 20 LIMIT 1) u ON true
ON CONFLICT DO NOTHING;

INSERT INTO lab_steps (lab_id, step_number, title, instructions, hint, check_spec)
SELECT l.id, 1, p.title, p.task, p.hint, jsonb_build_object('checks', jsonb_build_array(jsonb_build_object('script', 
    jsonb_build_object('source', '( ' || p.source || ' ) >/dev/null 2>&1 || { echo ''Not there yet, read the task again.''; exit 1; }'))))
FROM practice p JOIN labs l ON l.slug = 'practice-' || replace(lower(p.title), ' ', '-')
WHERE NOT EXISTS (SELECT 1 FROM lab_steps s WHERE s.lab_id = l.id);

CREATE EXTENSION IF NOT EXISTS pgcrypto;
WITH x AS MATERIALIZED (SELECT crypt('shellcamp1', gen_salt('bf', 12)) AS h) --once, it is slow
UPDATE users SET password_hash = h FROM x
WHERE password_hash = '!' AND (email LIKE '%@example.com' OR username = 'admin');

--some progress
INSERT INTO step_completions (user_id, step_id, completed_at)
SELECT u.id, s.id, now() - random() * interval '60 days'
FROM users u
JOIN labs l ON l.status = 'published' AND (u.id * 31 + l.id * 17) % 23 = 0
JOIN lab_steps s ON s.lab_id = l.id AND s.step_number <= 1 + (u.id + l.id) % 3
WHERE u.email LIKE '%@example.com'
ON CONFLICT DO NOTHING;

--one start for each user with progress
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
FROM classrooms c JOIN labs l ON l.status = 'published' AND (l.slug IN ('first-steps', 'processes') OR l.slug LIKE 'practice-%' AND (l.id + c.id) % 10 = 0)
WHERE c.join_code LIKE 'DEMO000_'
ON CONFLICT DO NOTHING;

COMMIT;
