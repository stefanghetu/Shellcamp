#!/bin/bash
# Runs Shellcamp on this machine, for development: scripts/dev.sh, then Ctrl-C to stop it.
# Needs docker, go and make. The first run also makes the database and the images.
set -euo pipefail
cd "$(dirname "$0")/.."
export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/tmp}

image() { docker image inspect "$1" >/dev/null 2>&1 || docker build -t "$1" - <<<"$2"; } # <name:version> <dockerfile>
image ubuntu-base:24.04 'FROM ubuntu:24.04'
image ubuntu-syslab:24.04 $'FROM ubuntu-base:24.04\nRUN apt-get update -q && apt-get install -yq strace'

make build db-up
until docker exec shellcamp-db pg_isready -qh localhost; do sleep 1; done
docker run --rm --network host -v "$PWD/migrations:/m:ro" migrate/migrate:v4.18.1 -path /m \
  -database 'postgres://shellcamp:shellcamp@localhost:5432/shellcamp?sslmode=disable' up
make seed labs >/dev/null

bin/shellcampd -socket "$XDG_RUNTIME_DIR/shellcamp/shellcampd.sock" &
trap 'kill %1; wait' EXIT # it takes the sandboxes along
docker exec shellcamp-db psql -U shellcamp -Atc \
  "SELECT 'http://localhost:8080/play?lab=' || id || '  ' || title FROM labs WHERE status = 'published' ORDER BY id"
bin/api -dev-user admin
