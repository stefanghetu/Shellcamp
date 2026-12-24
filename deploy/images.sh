#!/bin/bash
# Puts the rootfs images of the native driver in place, skipping those already there. Run as root, needs docker.
set -euo pipefail
grep -q '^root:100000:65536$' /etc/subuid || echo root:100000:65536 | tee -a /etc/subuid /etc/subgid

image() { # <name:version> <dockerfile>
  dir=/var/lib/shellcamp/images/${1/://}
  [ ! -e "$dir/rootfs" ] || return 0
  docker build -q -t "$1" - <<<"$2"
  rm -rf "$dir/new" # of a run cut short
  install -d -o 100000 -g 100000 "$dir/new"
  c=$(docker create "$1")
  # root inside is uid 100000 on the host
  docker export "$c" | unshare --map-users=0:100000:65536 --map-groups=0:100000:65536 \
    --setuid 0 --setgid 0 tar -x --exclude='dev/*' -C "$dir/new"
  docker rm "$c"
  mv "$dir/new" "$dir/rootfs"
}
# shortcut: these ubuntu images stand in for the real ones, use those once they are built.
image alpine:latest 'FROM alpine'
image ubuntu-base:24.04 'FROM ubuntu:24.04'
image ubuntu-syslab:24.04 $'FROM ubuntu:24.04\nRUN apt-get update -q && apt-get install -yq strace'
