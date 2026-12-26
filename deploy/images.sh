#!/bin/bash
# Builds the rootfs images of the native driver, skipping those already there. Run as root after make build, needs docker and uidmap.
set -euo pipefail
cd "$(dirname "$0")/.."
grep -q '^root:100000:65536$' /etc/subuid || echo root:100000:65536 | tee -a /etc/subuid /etc/subgid
for i in alpine ubuntu-base ubuntu-syslab; do # a base before what is on top of it
  version=$(sed 's/.*"version": "\([^"]*\)".*/\1/' images/$i/image.json)
  [ -e "/var/lib/shellcamp/images/$i/$version/rootfs" ] || bin/sandboxctl image build images/$i
done
