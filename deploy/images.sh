#!/bin/bash
# Builds the rootfs images of the native driver from images/, skipping those already there. Run as root, needs docker and uidmap.
# deploy/images.sh verify checks that nothing in them changed since.
set -euo pipefail
cd "$(dirname "$0")/.."
root=/var/lib/shellcamp/images
grep -q '^root:100000:65536$' /etc/subuid || echo root:100000:65536 | tee -a /etc/subuid /etc/subgid

# names, modes, owners and contents, but not times: they change on every build
digest() { tar -c --sort=name --mtime=@0 --numeric-owner -C "$1" . | sha256sum; }

for i in alpine:latest ubuntu-base:24.04 ubuntu-syslab:24.04; do # a base before what is on top of it
  dir=$root/${i/://}
  if [ "${1-}" = verify ]; then
    [ "$(digest "$dir/rootfs")" = "$(cat "$dir/digest")" ] || { echo "$i changed since the build"; exit 1; }
    echo "$i ok"
  elif [ ! -e "$dir/rootfs" ]; then
    docker build -q -t "$i" "images/${i%:*}"
    rm -rf "$dir/new" # of a run cut short
    install -d -o 100000 -g 100000 "$dir/new"
    c=$(docker create "$i")
    # root inside is uid 100000 on the host
    docker export "$c" | unshare --map-users=0:100000:65536 --map-groups=0:100000:65536 \
      --setuid 0 --setgid 0 tar -x --exclude='dev/*' -C "$dir/new"
    docker rm "$c"
    digest "$dir/new" >"$dir/digest"
    mv "$dir/new" "$dir/rootfs"
  fi
done
