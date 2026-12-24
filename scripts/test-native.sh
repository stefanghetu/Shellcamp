#!/bin/sh
# Runs the native driver's tests as root without sudo on the host: inside a
# throwaway privileged container with its own cgroup and mount namespaces.
# The container is root on the host, so only run code you trust.
set -e
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
CGO_ENABLED=0 go test -c -o "$out/native.test" ./internal/sandbox/native
docker run --rm --privileged --cgroupns=private -e SHELLCAMP_CYCLES -v "$out/native.test:/t/native.test:ro" alpine:latest sh -c '
  # cgroup v2: no processes in a cgroup that hands controllers to children
  mkdir -p /sys/fs/cgroup/init
  for p in $(cat /sys/fs/cgroup/cgroup.procs); do echo $p >/sys/fs/cgroup/init/cgroup.procs 2>/dev/null || true; done
  mkdir -p /images/alpine/latest/rootfs
  tar -C / --exclude=./proc --exclude=./sys --exclude=./dev --exclude=./images --exclude=./t -cf - . | tar -C /images/alpine/latest/rootfs -xf -
  chown -R 100000:100000 /images/alpine/latest/rootfs
  SHELLCAMP_IMAGES=/images /t/native.test -test.v "$@"' sh "$@"
