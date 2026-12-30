# Shellcamp

Interactive Linux labs in the browser. Pick a lab, get a real shell in an isolated sandbox, follow the steps, and have each one checked automatically.

## Features

- Labs with categories, search, filters and sorting; members write their own in an editor, an admin approves them
- A real Linux terminal per lab, ready in under a second, with steps verified on the state of the system
- Progress per user, and profiles that are public or private
- Classes: join requests, labs with a due date, the progress of each student, and their terminals live for the teacher
- Admin panel for users, labs, classes, categories and images, with an audit log
- Register and login with JWT; roles: guest, member, admin

A private profile is open only to its owner, to admins and to the teachers of a class that accepted the user.

## Architecture

```
Browser ──REST/WebSocket──> api (Gin, unprivileged) ──gRPC (unix socket)──> shellcampd (root, sandbox runtime)
                                   │
                              PostgreSQL
```

- **api**: the site, REST, login, who may do what, sessions and the terminal proxy. Each part goes handler -> service -> repository.
- **shellcampd**: creates and destroys sandboxes, attaches terminals, runs the checks of a step.
- **the sandbox** is our own container runtime in Go: namespaces, overlayfs, cgroups v2 and seccomp. Docker is the fallback, for development.

Stack: Go, Gin, GORM, PostgreSQL, gRPC, xterm.js.

## Run it

Needs Linux, Docker, Go and make. Without sudo:

```
scripts/dev.sh
```

It opens on http://localhost:8080, where everyone is `admin`; Ctrl-C stops it. `scripts/dev.sh demo` adds made-up users, labs and classes and asks for a login: `admin` or `ana_popa`, password `shellcamp1`.

On a server with Ubuntu 24.04 or later and nothing else on it:

```
make build && sudo deploy/install.sh
```

The same command updates it. Users, labs and progress stay, and the database is saved in `/var/backups/shellcamp` before it changes. Open terminals stay too, unless the sandbox daemon itself changed. Migrations only add, they never drop what a user did.

Nobody can log in as `admin` there until it gets a password:

```
sudo -u shellcamp psql -d shellcamp -c "CREATE EXTENSION IF NOT EXISTS pgcrypto" \
  -c "UPDATE users SET password_hash = crypt('the password', gen_salt('bf', 12)) WHERE username = 'admin'"
```

It listens on 127.0.0.1 only: put a proxy with https in front, and its name in `-host`.

## Test it

`make test` after `make db-up`, and `make test-native` for the runtime, as root in a container.

## Who did what

| Ștefan Ghețu | Yolanda-Gabriela Ștefănescu |
|---|---|
| The sandbox runtime and `shellcampd`, the Docker driver | The database: schema, migrations, demo data |
| Sessions, the checks of a step | Register, login and roles |
| The terminal in the browser and the live page | The catalog: search, filters, sorting |
| 7 labs about processes, signals, pipes, memory, namespaces | 7 labs about files, permissions, scripts, users |
| Approval of labs, and changes to the admin panel | Lab editor, profiles, classes, admin panel |
| The installer, CI and `scripts/dev.sh` | The site and the landing page, the Ubuntu images |

## Read more

- [SANDBOX.md](SANDBOX.md): isolation, its limits, and running the daemon by hand
- [IMAGES.md](IMAGES.md): the filesystems labs start from
- [LABS.md](LABS.md): writing a lab
- [BENCHMARKS.md](BENCHMARKS.md): start times and memory
- `/docs` on a running api: the REST API
