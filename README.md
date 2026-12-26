# Shellcamp

Interactive Linux labs in the browser. Pick a lab, get a real shell in an isolated sandbox, follow the steps, and have each one verified automatically.

## Motivation

Learning Linux and operating systems needs a real terminal, not screenshots. Shellcamp gives every user a disposable Linux environment started in under a second, with guided labs (processes, signals, pipes, namespaces, cgroups, permissions, networking and whatever else we can think of in development). The platform checks the system state after each step, so the user knows whether the step was done correctly.

The sandbox is not Docker: it is a **custom container runtime written in Go** (Linux namespaces, overlayfs, cgroups v2, seccomp, PTY over WebSocket). A Docker driver exists as a fallback behind the same interface.

## Features

- [x] Register, login and logout with JWT; roles: guest, member, admin
- [x] Lab catalog with categories, search, filters, sorting and pagination
- [x] Real Linux terminal in the browser, one isolated sandbox per user
- [x] Guided lab steps with automatic verification
- [x] Progress tracking per user
- [ ] Reviews and ratings for labs
- [x] User profiles, public or private
- [x] Join requests for classes (approve / reject)
- [ ] Follow other users
- [x] Classrooms and assignments (teacher and students)
- [x] Admin panel: manage users and labs, audit log
- [x] Landing page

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

The web side of the api goes handler -> service -> repository: `internal/{auth,user,lab,classroom,landing,admin}`, with `policy` for who may do what, `query` for sorted and paged lists and `apperr` for errors. `web/site` has the pages, `web/player` the terminal.

Read more: [SANDBOX.md](SANDBOX.md) about isolation, [IMAGES.md](IMAGES.md) about the rootfs images, [LABS.md](LABS.md) about writing labs, and `/docs` on a running api for the REST API, made from its routes.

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

Sandboxes have no network by default. `bin/shellcampd -docker-network bridge` gives docker sandboxes internet through NAT (ping, apt, git); they can then also reach the host and the LAN, so keep it to dev machines.

For a network lab: `docker build -t shellcamp-net images/net`, then `bin/api -dev-user admin -image shellcamp-net -syslab`. syslab adds NET_ADMIN, so sessions can make links, addresses and routes in their own network namespace. The native driver blocks nftables for every profile: no firewall labs needed, and its kernel code has a record of escapes. `ip netns` also needs SYS_ADMIN, which only the native driver gives (docker has no user namespace to contain it).

With the daemon running, drive it by hand:

```
alias sc="bin/sandboxctl -socket $XDG_RUNTIME_DIR/shellcamp/shellcampd.sock"
sc create s1 && sc attach s1   # Ctrl-] detaches, the session stays
sc check s1 '{"checks":[{"portListening":{"port":80}}]}'
sc rm s1
```

The site: `make api` next to the daemon and a seeded database, open http://localhost:8080. `make demo` adds made-up users, labs and classes, everybody's password is `shellcamp1`. `-dev-user` makes every request without a token that user, only on a loopback `-addr`; without it you have to log in. `-image` replaces the image of every lab. Behind a real name, list it in `-host`: other Host headers are refused.

On a server nobody can log in as `admin` until it gets a password:

```
sudo -u shellcamp psql -d shellcamp -c "CREATE EXTENSION IF NOT EXISTS pgcrypto" \
  -c "UPDATE users SET password_hash = crypt('the password', gen_salt('bf', 12)) WHERE username = 'admin'"
```

`/live` lists the sessions running now, to watch read-only: all of them for an admin, who can also stop them, those of their classes for a teacher.

`make labs` loads the runtime labs of `labs/runtime.sql` after `make seed`. They need the images `ubuntu-base:24.04` and, for the last two, `ubuntu-syslab:24.04` with strace. `SHELLCAMP_LABS=docker go test -run TestLabs ./internal/session` solves each of them in a real sandbox, with `TEST_DB_URL` set as in `make test`.

Sessions last 1 h, extended by 15 min twice at most, and end after 15 min without a keystroke. The `sessions` table is the desired state: an api restart keeps them, and every 30 s api closes what is over or lost and destroys sandboxes without a live row.

### Native driver

Needs root. Images live under `-images` (default `/var/lib/shellcamp/images`), each unpacked in `<name>/<version>/rootfs`, owned by uid 100000 (root inside; host 100000-165535 maps to 0-65535). A lab gets the image `slug:version` of its `images` row, stacked on the chain of `base_image_id`; a layer can be a full rootfs or only the difference, as an overlayfs upper directory leaves it. A slug ending in `-syslab` runs with the syslab profile. The docker driver takes the same names as tags, with the base inside. Build them from `images/` with `deploy/images.sh` (util-linux >= 2.39 and the `uidmap` package), see [IMAGES.md](IMAGES.md):

```
sudo deploy/images.sh
```

Run it in a private mount namespace (`PrivateMounts=yes` under systemd) with `shellcamp-init` next to `shellcampd`:

```
make build
sudo unshare -m --propagation private bin/shellcampd -driver native
sudo bin/sandboxctl create s1 && sudo bin/sandboxctl attach s1
```

Each sandbox is born in cgroup v2 `/sys/fs/cgroup/shellcamp-sandboxes/s-<id>` (memory without swap, pids, cpu). `-cgroup` moves that below another directory, which must hold no processes. On start it destroys leftovers of a crashed run. How sandboxes are confined, and the known limits: [SANDBOX.md](SANDBOX.md).

Under systemd (>= 254), with the binaries in `/opt/shellcamp/bin`, the image above and a database owned by `shellcamp`:

```
sudo useradd --system shellcamp
sudo install -d /etc/shellcamp
printf 'PGHOST=/run/postgresql\nPGDATABASE=shellcamp\n' | sudo tee /etc/shellcamp/api.env
echo fs.inotify.max_user_instances=1048576 | sudo tee /etc/sysctl.d/60-shellcamp.conf && sudo sysctl --system  # see SANDBOX.md
sudo cp deploy/*.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now shellcampd shellcamp-api
```

## Layout

- `proto/`: the api <-> shellcampd contract and its generated Go code
- `internal/sandbox/`: the `Driver` interface every runtime implements
- `internal/sandbox/native/`: the native driver and shellcamp-init's agent
- `internal/sandbox/docker/`: the Docker driver, the fallback runtime
- `internal/sandbox/checks/`: lab step checks, shared by every driver
- `deploy/`: systemd units for the daemon and the api
- `internal/daemon/`: the gRPC server: sessions, scrollback, deadlines
- `internal/session/`: sessions: handlers, session policy, repository, the terminal WebSocket proxy, reconciliation
- `internal/api/`: assembles the HTTP server
- `web/player/`: the browser terminal and the live sessions page, embedded into api
- `labs/`: the labs about processes, signals, pipes, descriptors, memory, strace and namespaces
- `cmd/shellcampd/`, `cmd/sandboxctl/`, `cmd/shellcamp-init/`: the daemon, its dev CLI and the sandbox PID 1
- `cmd/api/`: the api server
