# Images

An image is the filesystem a lab starts from. Each has a Dockerfile in `images/`, in a directory named as its slug:

| Image | On top of | For |
|---|---|---|
| `alpine:latest` | | tests and `sandboxctl bench` |
| `ubuntu-base:24.04` | | most labs: Ubuntu with less, nano, vim and file |
| `ubuntu-syslab:24.04` | `ubuntu-base:24.04` | system labs: also strace, and the syslab profile because of its name |

`sudo deploy/images.sh` builds those that are missing, with docker and the `uidmap` package. The docker image is all the docker driver needs. For the native one it is unpacked in `/var/lib/shellcamp/images/<slug>/<version>/rootfs`, owned by uid 100000, which is root inside. `sudo deploy/images.sh verify` fails if anything in a rootfs changed since the build.

## Change an image

A lab that worked could stop working, so give it a new version: change the name in `deploy/images.sh`, add its row in `seed/seed.sql`, build, move the labs to it in the editor, then deprecate the old one in Admin > images. Do that last: a lab on a deprecated image doesn't start new sessions.

To replace a version in place, while you work on it or on a server that still has the first, plain Ubuntu ones, remove it and build again. This ends the open sessions:

```
sudo systemctl stop shellcampd
sudo rm -r /var/lib/shellcamp/images/ubuntu-*
sudo deploy/images.sh
sudo systemctl start shellcampd
```

## A new image

1. Make `images/<slug>/Dockerfile`. End the slug in `-syslab` only if its labs need strace or namespaces.
2. Install only what the lab uses, with `--no-install-recommends`, and remove `/var/lib/apt/lists`.
3. Add it to `deploy/images.sh` and `seed/seed.sql`, then build and seed.
