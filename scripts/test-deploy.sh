#!/bin/bash
# Installs the systemd units as README says, then benchmarks, crashes and stops the
# daemon, and fails on anything left behind. For a throwaway machine with the alpine
# image in place and a migrated database; PG* says where. Run as root after make build.
set -euo pipefail
cd "$(dirname "$0")/.."
sc=/opt/shellcamp/bin/sandboxctl
cg=/sys/fs/cgroup/system.slice/shellcampd.service

id shellcamp || useradd --system shellcamp
install -Dt /opt/shellcamp/bin bin/*
install -d -m 750 -g shellcamp /etc/shellcamp
env | grep ^PG >/etc/shellcamp/api.env
echo fs.inotify.max_user_instances=1048576 >/etc/sysctl.d/60-shellcamp.conf
sysctl -q --system
cp deploy/*.service /etc/systemd/system/
# the default is 50 sessions, the target 200
install -d /run/systemd/system/shellcampd.service.d
sed -n 's/^ExecStart=.*/[Service]\nExecStart=\n& -max-sessions 250/p' deploy/shellcampd.service >/run/systemd/system/shellcampd.service.d/test.conf
systemctl daemon-reload
systemctl restart shellcampd shellcamp-api

none() { if "$@"; then return 1; fi; } # set -e ignores a failing ! command
up() { timeout 20 sh -c "until $sc ls >/dev/null 2>&1; do sleep .2; done"; }
boxes() { find $cg -type d -name 's-*' | wc -l; }
status() { curl -s -o /dev/null -w '%{http_code}' --retry 20 --retry-connrefused --retry-delay 1 "localhost:8080$1"; }
trap 'journalctl -u shellcampd -u shellcamp-api --no-pager | tail -50' ERR

up
[ "$(status /play)" = 200 ]
[ "$(status /api/v1/me/sessions)" = 401 ]
sleep 1 # the api, unprivileged, has listed the sandboxes by now
none grep reconcile: <(journalctl -u shellcamp-api --since -20s)

$sc bench -n 30 -cycles "${SHELLCAMP_CYCLES:-1000}" | tee bench.txt
awk '/ms/ && $NF != 0 && !/concurrent/ { exit 1 }' bench.txt
grep 'left by this run: 0 ' bench.txt
[ "$(boxes)" = 0 ]

free() { awk '/MemAvailable/ { print int($2 / 1024) }' /proc/meminfo; }
systemctl stop shellcamp-api # it would destroy sandboxes it has no session for
before=$(free)
for i in $(seq 200); do $sc create idle-$i >/dev/null; done
sleep 2
[ "$(boxes)" = 200 ]
echo "200 idle sessions take $((before - $(free))) MiB of $(awk '/MemTotal/ { print int($2 / 1024) }' /proc/meminfo)" | tee -a bench.txt

systemctl kill -s KILL shellcampd # a crash: systemd restarts it, and it cleans up
sleep 3
up
[ "$(boxes)" = 0 ]
none pgrep shellcamp-init

$sc create last
systemctl stop shellcampd
[ ! -e $cg ]
[ ! -e /run/shellcamp-sandboxes ]
none pgrep shellcamp-init
none grep shellcamp /proc/self/mountinfo
