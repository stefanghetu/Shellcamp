# Images

An image is the filesystem a lab starts from. Each has a directory in `images/`, named as its slug:

```
images/ubuntu-syslab/
  Dockerfile    what is in it
  image.json    {"version": "24.04", "base": "ubuntu-base:24.04", "description": "..."}
```

| Image | On top of | For |
|---|---|---|
| `alpine:latest` | | tests and `sandboxctl bench` |
| `ubuntu-base:24.04` | | most labs: Ubuntu with less, nano, vim and file |
| `ubuntu-syslab:24.04` | `ubuntu-base:24.04` | system labs: also strace, and the syslab profile because of its name |

## Build

```
make build
sudo bin/sandboxctl image build images/ubuntu-base images/ubuntu-syslab
sudo bin/sandboxctl image verify
```

`build` needs docker and the `uidmap` package. It makes the docker image `slug:version`, which is all the docker driver needs, and unpacks it for the native one:

```
/var/lib/shellcamp/images/ubuntu-base/24.04/
  image.json    the one above, plus digest and size
  rootfs/       owned by uid 100000, which is root inside
```

With `-db <url>` it also adds the image to the `images` table, so labs can use it. Without it only the files are made. `sudo deploy/images.sh` builds all of the above that are missing.

`verify` computes the digest again, for the image and the ones below it. It covers names, modes, owners and contents, not times. It fails if anything in the rootfs changed since the build.

## A server with the old stand-ins

Servers installed before these images have plain Ubuntu ones under the same names. `deploy/images.sh` skips what is there, so replace both by hand, once. This ends the open sessions:

```
sudo systemctl stop shellcampd
sudo bin/sandboxctl image build -force images/ubuntu-base images/ubuntu-syslab
sudo systemctl start shellcampd
```

## Layers

`base` in `image.json` and `FROM` in the Dockerfile must name the same image, and the base is built first. The rootfs of a layer is complete, not only the difference, so it takes its full size on disk. The native driver can also stack differences, see the README, but `build` doesn't make them.

## Versions

A built version is not changed: sandboxes may be running on it, and a lab that worked could stop working. For any change, raise `version`, build, move the labs to the new one in the editor, then deprecate the old one in Admin > images. Do it last: a lab on a deprecated image doesn't start new sessions.

While you work on an image, `build -force` replaces the version. Stop `shellcampd` first.

## A new image

1. Make `images/<slug>/` with the two files. End the slug in `-syslab` only if its labs need strace or namespaces.
2. Install only what the lab uses, with `--no-install-recommends`, and remove `/var/lib/apt/lists`.
3. Build it with `-db`, then try it: `sudo bin/sandboxctl create t1 -image <slug>:<version>`, `sudo bin/sandboxctl attach t1`.
