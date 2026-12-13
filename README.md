# Shellcamp

Interactive Linux labs in the browser. Pick a lab, get a real shell in an isolated sandbox, follow the steps, and have each one verified automatically.

## Motivation

Learning Linux and operating systems needs a real terminal, not screenshots. Shellcamp gives every user a disposable Linux environment started in under a second, with guided labs (processes, signals, pipes, namespaces, cgroups, permissions, networking and whatever else we can think of in development). The platform checks the system state after each step, so the user knows whether the step was done correctly.

The sandbox is not Docker: it is a **custom container runtime written in Go** (Linux namespaces, overlayfs, cgroups v2, seccomp, PTY over WebSocket). A Docker driver exists as a fallback behind the same interface.

## Features

- [ ] Register, login and logout with JWT; roles: guest, member, admin
- [ ] Lab catalog with categories, search, filters, sorting and pagination
- [ ] Real Linux terminal in the browser, one isolated sandbox per user
- [ ] Guided lab steps with automatic verification
- [ ] Progress tracking per user
- [ ] Reviews and ratings for labs
- [ ] User profiles, public or private
- [ ] Follow and join requests (approve / reject)
- [ ] Classrooms and assignments (teacher and students)
- [ ] Admin panel: manage users and labs, audit log
- [ ] Landing page

## Architecture

```
Browser ──REST/WebSocket──> api (Gin, unprivileged) ──gRPC (unix socket)──> shellcampd (root, sandbox runtime)
                                   │
                              PostgreSQL
```

- **api**: REST, auth, RBAC, WebSocket proxy, session policy (idle timeout, deadlines, reconciliation)
- **shellcampd**: creates and destroys sandboxes, attaches terminals, runs step checks
- **shellcamp-init**: PID 1 inside each sandbox, opens the PTY and hands it to the daemon
- **PostgreSQL**: users, labs, sessions, progress; desired state and history

## Stack

Go, Gin, GORM, PostgreSQL, golang-migrate, golang-jwt, gRPC, creack/pty, xterm.js.

## Requirements

Linux kernel >= 5.14 with cgroup v2 for the native runtime. Other platforms can use the Docker driver.

## Development

```
make tools   # buf, protoc-gen-go, protoc-gen-go-grpc
make         # lint + generate Go code from proto/
make test    # vet + tests (Docker tests need a running Docker and the alpine image)
make test-native  # the native driver as root, in a privileged container (no sudo needed)
make daemon  # build and run shellcampd on $XDG_RUNTIME_DIR/shellcamp/shellcampd.sock
```

With the daemon running, drive it by hand:

```
alias sc="bin/sandboxctl -socket $XDG_RUNTIME_DIR/shellcamp/shellcampd.sock"
sc create s1 && sc attach s1   # Ctrl-] detaches, the session stays
sc check s1 '{"checks":[{"portListening":{"port":80}}]}'
sc rm s1
```

For the terminal in the browser, run `make api` next to the daemon and open http://localhost:8080, then press Start. No login yet: every request is the same dev user.

### Native driver

Needs root. Images are directories under `-images` (default `/var/lib/shellcamp/images`), one unpacked rootfs each, owned by the sandbox UID range: host 100000-165535 is 0-65535 inside, so 100000 is root. To make `alpine` from Docker (util-linux >= 2.39; tar reports the device nodes it cannot create, that is fine, but `bin/busybox` must be there afterwards). `unshare --map-users` runs `newuidmap`, so it needs the `uidmap` package and a range for root in `/etc/subuid` and `/etc/subgid`:

```
sudo apt-get install -y uidmap
grep -q '^root:100000:65536$' /etc/subuid || echo root:100000:65536 | sudo tee -a /etc/subuid /etc/subgid
sudo install -d -o 100000 -g 100000 /var/lib/shellcamp/images/alpine
c=$(docker create alpine)
docker export $c | sudo unshare --map-users=0:100000:65536 --map-groups=0:100000:65536 \
  --setuid 0 --setgid 0 tar -x -C /var/lib/shellcamp/images/alpine
docker rm $c
```

The daemon mounts an overlay per sandbox, so give it a private mount namespace: `PrivateMounts=yes` under systemd, `unshare -m` by hand. `shellcamp-init` must sit next to `shellcampd`.

Limits come from cgroup v2: each sandbox gets `/sys/fs/cgroup/shellcamp-sandboxes/s-<id>` (memory without swap, pids, cpu; an OOM ends the whole sandbox) and is born in it. The parent is named after the state dir (`/run/shellcamp-sandboxes`), so the root test or a second driver with its own state dir never touches the daemon's sandboxes. Checks read the sandbox from outside: files through its overlay, processes from its cgroup, ports from its network namespace; script checks are not there yet on native. A cgroup that enables controllers for children cannot hold processes itself, so the daemon must never sit in `shellcamp-sandboxes/` or above it in a cgroup it delegates. Under systemd that means `Delegate=yes` and the daemon in a leaf of its own subtree (`DelegateSubgroup=`). On start the daemon destroys leftover sandboxes of a crashed run.

Shells run as root inside, confined like Docker's defaults: its capability set, `no_new_privs`, and a seccomp filter that denies mount, namespaces, ptrace, bpf, io_uring, keyrings, kexec and modules. The syslab profile keeps `SYS_ADMIN` and `SYS_PTRACE` and allows mount, namespaces and ptrace.

```
make build
sudo unshare -m --propagation private bin/shellcampd -driver native
sudo bin/sandboxctl create s1 && sudo bin/sandboxctl attach s1
```

## Layout

- `proto/`: the api <-> shellcampd contract and its generated Go code
- `internal/sandbox/`: the `Driver` interface every runtime implements
- `internal/sandbox/native/`: the native driver and shellcamp-init's agent
- `internal/sandbox/docker/`: the Docker driver, the fallback runtime
- `internal/sandbox/checks/`: lab step checks, shared by every driver
- `internal/daemon/`: the gRPC server: sessions, scrollback, deadlines
- `internal/api/`: REST, the terminal WebSocket proxy, session policy
- `web/player/`: the browser terminal page, embedded into api
- `cmd/shellcampd/`, `cmd/sandboxctl/`, `cmd/shellcamp-init/`: the daemon, its dev CLI and the sandbox PID 1
- `cmd/api/`: the api server
