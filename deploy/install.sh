#!/bin/bash
# Installs Shellcamp on Ubuntu 24.04 or later, or updates it: make build && sudo deploy/install.sh
# An update keeps users, labs and progress, and the open terminals if the sandbox daemon is the same.
# It listens on 127.0.0.1:8080. Use a machine or VM with nothing else on it, see SANDBOX.md.
set -euo pipefail
cd "$(dirname "$0")/.."

docker=$(command -v docker >/dev/null || echo docker.io)
apt-get update -q
apt-get install -yq curl postgresql uidmap $docker
deploy/images.sh

id shellcamp || useradd --system shellcamp
systemctl enable --now postgresql
cd / # postgres and shellcamp may not enter the checkout
if ! runuser -u postgres -- psql -Atc '\du shellcamp' | grep -q .; then
  runuser -u postgres -- createuser shellcamp
  runuser -u postgres -- createdb -O shellcamp shellcamp
fi
cd - >/dev/null
db() { runuser -u shellcamp -- env -C / psql -qAt -v ON_ERROR_STOP=1 "$@"; }
# the table migrate keeps, so it can take over
db -c 'CREATE TABLE IF NOT EXISTS schema_migrations (version bigint PRIMARY KEY, dirty boolean NOT NULL)' 2>/dev/null
at=$(db -c 'SELECT coalesce(max(version), 0) FROM schema_migrations')
last=$(ls migrations/*.up.sql | tail -1) last=${last#migrations/}
if [ "$at" -gt 0 ] && [ $((10#${last%%_*})) -gt "$at" ]; then # to go back to, if a migration goes wrong
  install -d -m 700 /var/backups/shellcamp
  runuser -u shellcamp -- env -C / pg_dump -Fc shellcamp >/var/backups/shellcamp/before-${last%%_*}.dump
fi
for f in migrations/*.up.sql; do
  n=${f#migrations/} n=$((10#${n%%_*}))
  [ $n -le "$at" ] || { cat "$f"; echo "; DELETE FROM schema_migrations; INSERT INTO schema_migrations VALUES ($n, false);"; } | db -1
done
cat seed/seed.sql labs/runtime.sql | db

same=1
for f in bin/shellcampd bin/shellcamp-init; do cmp -s $f /opt/shellcamp/$f || same=; done
cmp -s deploy/shellcampd.service /etc/systemd/system/shellcampd.service || same=
install -Dt /opt/shellcamp/bin bin/*
install -d -m 750 -g shellcamp /etc/shellcamp
[ -e /etc/shellcamp/api.env ] || printf 'PGHOST=/run/postgresql\nPGDATABASE=shellcamp\n' >/etc/shellcamp/api.env
echo fs.inotify.max_user_instances=1048576 >/etc/sysctl.d/60-shellcamp.conf # see SANDBOX.md
sysctl -q --system
cp deploy/*.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable shellcampd shellcamp-api
[ $same ] && systemctl start shellcampd || systemctl restart shellcampd # a restart ends the open terminals
systemctl restart shellcamp-api
curl -fsS --retry 20 --retry-connrefused --retry-delay 1 -o /dev/null localhost:8080/play
echo 'Shellcamp is on http://127.0.0.1:8080/play'
