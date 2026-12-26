#!/bin/bash
# Runs Shellcamp on this machine, for development: scripts/dev.sh, then Ctrl-C to stop it.
# Everyone is admin; scripts/dev.sh demo adds made-up data and asks for a login.
# Needs docker, go and make. The first run also makes the database and the images.
set -euo pipefail
cd "$(dirname "$0")/.."
export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/tmp}

for i in ubuntu-base ubuntu-syslab; do # in this order, the second is on top of the first
  docker image inspect $i:24.04 >/dev/null 2>&1 || docker build -t $i:24.04 images/$i
done

make build db-up
until docker exec shellcamp-db pg_isready -qh localhost; do sleep 1; done
docker run --rm --network host -v "$PWD/migrations:/m:ro" migrate/migrate:v4.18.1 -path /m \
  -database 'postgres://shellcamp:shellcamp@localhost:5432/shellcamp?sslmode=disable' up
if [ "${1-}" = demo ]; then
  make demo >/dev/null
  set --
else
  make seed labs >/dev/null
  set -- -dev-user admin
fi

bin/shellcampd -socket "$XDG_RUNTIME_DIR/shellcamp/shellcampd.sock" &
trap 'kill %1; wait' EXIT # it takes the sandboxes along
docker exec shellcamp-db psql -U shellcamp -Atc \
  "SELECT 'http://localhost:8080/play?lab=' || id || '  ' || title FROM labs WHERE status = 'published' ORDER BY id"
bin/api "$@"
