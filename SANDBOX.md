# Sandbox

How the native driver (`internal/sandbox/native`) confines a session, and what it does not. Every session is a stranger with root in a shell. It must not reach the host, the daemon, the network or another session, and must not use more than its limits. Images, the api and whoever is in the `shellcamp` group are trusted: the daemon's socket gives full control over the sandboxes.

`shellcampd` (root) starts `shellcamp-init` as PID 1 of each sandbox and talks to it over a socketpair. Init is part of the sandbox: the daemon caps its messages at 128 bytes, checks the type of every fd it sends, and kills it when it takes over 10 s to answer.

## Layers

| Layer | What is set | What it stops | Test |
|---|---|---|---|
| user namespace | uid 0-65535 inside = 100000-165535 on the host | root inside owns nothing on the host: no writes to `/proc/sys/kernel`, sysrq, cgroup limits, no device nodes | `TestNativeEscape` |
| pid, mount, ipc, uts, cgroup namespaces | own `/proc`, own hostname, root is an overlay entered with `pivot_root`, old root detached | seeing host processes, files, cgroup paths | `TestNativeEscape` |
| network namespace | loopback only | any network, the host and the LAN included | `TestNativeEscape` |
| cgroup v2 | `memory.max`, no swap, `memory.oom.group`, `pids.max`, `cpu.max`; init is born inside | fork bombs, memory and CPU hogs; an OOM ends that sandbox only | `TestNative` |
| filesystem | read-only image, writes go to a tmpfs of fixed size (256 MB by default), counted as the sandbox's memory; `nodev` | changing the image, filling the host's disk | `TestNativeEscape` (size) |
| capabilities | Docker's default set as the bounding set | what the user namespace still allows root, e.g. network setup | `TestNativeEscape` |
| `no_new_privs` | on every shell and script | setuid and file capabilities | `TestNativeEscape` |
| seccomp | see below; on every thread of init, inherited by all shells | kernel code with a record of escapes | `TestSeccompFilter`, `TestNative`, `TestNativeEscape` |
| masked `/proc` | `kcore`, `keys`, `timer_list` and others under `/dev/null` or an empty tmpfs | host details | `TestNativeEscape` (`kcore`) |

Init keeps the capabilities the shells lose, so it is not dumpable: default shells cannot read its memory (`TestNativeEscape`).

## Profiles

| | default | syslab |
|---|---|---|
| extra capabilities | none | `SYS_ADMIN`, `SYS_PTRACE`, `NET_ADMIN`, inside the user namespace |
| mount, `unshare`, `setns`, `clone` with new namespaces, ptrace | EPERM | allowed |
| bpf, perf, io_uring, userfaultfd, keyrings, kexec, modules, syslog | EPERM | EPERM |
| nftables, vsock (ignores network namespaces) and `AF_ALG` sockets | EPERM | EPERM |
| `clone3` | ENOSYS, libc falls back to `clone`, whose flags a filter can read | same |
| 32-bit and x32 syscalls | killed | killed |

syslab exposes much more of the kernel: mounts, nested user namespaces, network configuration. Its root can also unmount the `/proc` masks (`kcore` stays unreadable, it needs host root) and take over init with ptrace. Init is under the same seccomp filter, so that wins no syscalls. Use it only for the labs that need it.

## Lifecycle

1. **Create**: refused when the daemon is at `-max-sessions`, or the host would be left with under 512 MB available. Then cgroup with its limits, tmpfs, overlay, then clone into the new namespaces and that cgroup. Init builds `/proc` and `/dev`, pivots, drops capabilities, loads the filter and answers `ready`. A failure at any step undoes the previous ones.
2. **Run**: the daemon keeps the shell's PTY and 256 KB of scrollback, so a session survives a closed browser, not a stopped daemon.
3. **Destroy**, by request or at the deadline: `cgroup.kill`, wait until the cgroup is empty, unmount, remove the cgroup. It is idempotent, and a failed one can be retried.
4. **Daemon stop or crash**: a stop destroys every sandbox; after a crash the kernel kills each init with its parent, and the next start removes what is left.

`TestNativeLeaks` runs create, script, destroy and fails on any mount, cgroup, process, state directory or fd left. 20 cycles by default, `SHELLCAMP_CYCLES=1000 make test-native` for the full target.

## Checks

Files, users, groups, processes and ports are read by the daemon from outside, so nothing in the sandbox can lie about them by replacing a binary:

- files through the overlay with `openat2(RESOLVE_IN_ROOT)`, so symlinks and `..` stay in the sandbox, 1 MB at most (`TestReadIn`). Mounts made inside are not seen.
- processes from `cgroup.procs` and the host's `/proc`, 4 KB of command line each
- ports from `/proc/<init>/net/tcp`

They prove the state, not how the user got there: root can write any file or name a process anything.

Script checks run inside, confined like a shell, with a timeout of 30 s at most and 64 KB of output. **Root inside can fake them** by replacing `/bin/sh`, so their results come back marked `untrusted`. Do not grade anything important on them.

## Known limits

- **One kernel.** A kernel exploit is an escape. For a public demo use a disposable VPS with nothing else on it, keep its kernel updated, and leave syslab off.
- The kernel counts some objects per user, and charges a sandbox's to root, who made its user namespace. With the default `fs.inotify.max_user_instances` of 128 one sandbox uses them up for the host and every other sandbox. `deploy/install.sh` raises it, so the sandbox's own memory and pids limits come first.
- All sandboxes share one uid range: who escapes from one reaches the files of the others.
- A script that calls `setsid` in a child survives its timeout, until the sandbox is destroyed.
- On a host with swap but no swap accounting, a sandbox can swap past its memory limit.
- The daemon is root with `SYS_ADMIN`. `deploy/shellcampd.service` removes its network and makes the host's files read-only for it, which contains mistakes, not a taken over daemon.
- **The docker driver is weaker**, a fallback for development: no user namespace (root inside is host root unless dockerd remaps), no limit on disk, syslab without seccomp, ports read by a command inside the container. A path the user broke is an error there, not a failed check.

## Run the daemon by hand

With `make daemon` running, on docker:

```
alias sc="bin/sandboxctl -socket $XDG_RUNTIME_DIR/shellcamp/shellcampd.sock"
sc create s1 && sc attach s1   # Ctrl-] detaches, the session stays
sc check s1 '{"checks":[{"portListening":{"port":80}}]}'
sc rm s1
```

The native driver needs root, Linux 5.14 or later with cgroup v2, util-linux 2.39 or later, the images of `sudo deploy/images.sh`, and a private mount namespace:

```
make build
sudo unshare -m --propagation private bin/shellcampd -driver native
sudo bin/sandboxctl create s1 && sudo bin/sandboxctl attach s1
```

- Images are in `-images`, each in `<name>/<version>/rootfs`, owned by uid 100000. One can be on top of another (`base_image_id`), as a full rootfs or only the difference.
- Sandboxes are the cgroups `shellcamp-sandboxes/s-<id>` below `-cgroup`, a directory that must hold no processes.
- Under systemd (254 or later) the units of `deploy/` do all this, see `deploy/install.sh`.

`SHELLCAMP_LABS=docker go test -run TestLabs ./internal/session` solves every lab in a real sandbox, with `TEST_DB_URL` set as in `make test`.

## Sessions

A session lasts 1 h, can be extended by 15 min twice, and ends after 15 min without a keystroke. The `sessions` table is what should be running: a restart of the api keeps them, and every 30 s the api closes what is over or lost and destroys sandboxes without a live row.
