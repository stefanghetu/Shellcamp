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

Sandboxes have no network by default. `bin/shellcampd -docker-network bridge` gives docker sandboxes internet through NAT (ping, apt, git); they can then also reach the host and the LAN, so keep it to dev machines.

For a network lab: `docker build -t shellcamp-net images/net`, then `bin/api -image shellcamp-net -syslab`. syslab adds NET_ADMIN, so sessions can make links, addresses and routes in their own network namespace. The native driver blocks nftables for every profile: no firewall labs needed, and its kernel code has a record of escapes. `ip netns` also needs SYS_ADMIN, which only the native driver gives (docker has no user namespace to contain it).

With the daemon running, drive it by hand:

```
alias sc="bin/sandboxctl -socket $XDG_RUNTIME_DIR/shellcamp/shellcampd.sock"
sc create s1 && sc attach s1   # Ctrl-] detaches, the session stays
sc check s1 '{"checks":[{"portListening":{"port":80}}]}'
sc rm s1
```

Browser terminal: `make api` next to the daemon, open http://localhost:8080, press Start. No login yet, every request is the same dev user.

### Native driver

Needs root. Images live under `-images` (default `/var/lib/shellcamp/images`), each unpacked in `<name>/<version>/rootfs`, owned by uid 100000 (root inside; host 100000-165535 maps to 0-65535). `create` takes `name:version`, `latest` without a version, and the images below it, stacked with overlayfs; a layer can be a full rootfs or only the difference, as an overlayfs upper directory leaves it. The docker driver takes the same names as tags, with the base inside. Make `alpine` from Docker (util-linux >= 2.39 and the `uidmap` package):

```
sudo apt-get install -y uidmap
grep -q '^root:100000:65536$' /etc/subuid || echo root:100000:65536 | sudo tee -a /etc/subuid /etc/subgid
sudo install -d -o 100000 -g 100000 /var/lib/shellcamp/images/alpine/latest/rootfs
c=$(docker create alpine)
docker export $c | sudo unshare --map-users=0:100000:65536 --map-groups=0:100000:65536 \
  --setuid 0 --setgid 0 tar -x --exclude='dev/*' -C /var/lib/shellcamp/images/alpine/latest/rootfs
docker rm $c
```

Run it in a private mount namespace (`PrivateMounts=yes` under systemd) with `shellcamp-init` next to `shellcampd`:

```
make build
sudo unshare -m --propagation private bin/shellcampd -driver native
sudo bin/sandboxctl create s1 && sudo bin/sandboxctl attach s1
```

Each sandbox is born in cgroup v2 `/sys/fs/cgroup/shellcamp-sandboxes/s-<id>` (memory without swap, pids, cpu). `-cgroup` moves that below another directory, which must hold no processes. On start it destroys leftovers of a crashed run. How sandboxes are confined, and the known limits: [SANDBOX.md](SANDBOX.md).

Under systemd (>= 254), with the binaries in `/opt/shellcamp/bin` and the image above:

```
sudo useradd --system shellcamp
echo fs.inotify.max_user_instances=1048576 | sudo tee /etc/sysctl.d/60-shellcamp.conf && sudo sysctl --system  # see SANDBOX.md
sudo cp deploy/shellcampd.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now shellcampd
```

## Layout

- `proto/`: the api <-> shellcampd contract and its generated Go code
- `internal/sandbox/`: the `Driver` interface every runtime implements
- `internal/sandbox/native/`: the native driver and shellcamp-init's agent
- `internal/sandbox/docker/`: the Docker driver, the fallback runtime
- `internal/sandbox/checks/`: lab step checks, shared by every driver
- `deploy/`: the systemd unit of the daemon
- `internal/daemon/`: the gRPC server: sessions, scrollback, deadlines
- `internal/api/`: REST, the terminal WebSocket proxy, session policy
- `web/player/`: the browser terminal page, embedded into api
- `cmd/shellcampd/`, `cmd/sandboxctl/`, `cmd/shellcamp-init/`: the daemon, its dev CLI and the sandbox PID 1
- `cmd/api/`: the api server
