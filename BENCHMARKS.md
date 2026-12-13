# Benchmarks

Measured with `sandboxctl bench` against a running shellcampd over its gRPC socket. "Prompt" is the time from the Create call until the Attach stream yields its first output byte.

```
make build
bin/shellcampd -driver docker -socket $XDG_RUNTIME_DIR/scb/d.sock &
bin/sandboxctl -socket $XDG_RUNTIME_DIR/scb/d.sock bench -n 30 -cycles 100 -checks 200
```

## 2026-12-12, docker driver

Machine: AMD Ryzen 9 7940HS, 16 threads (nproc), 30 GB RAM, Linux 7.0.0-48-generic, Docker 29.9.3, image alpine. Daemon at its defaults (max-sessions 50), bench sessions with 64 MB, 250 millis CPU, 64 pids.

30 concurrent starts finished in 8.55 s. With all 30 up, bench ran 200 file_exists checks one at a time, round-robin over the sessions, then destroyed them one by one.

| | n | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|
| create RPC, 30 concurrent | 30 | 4392 ms | 8202 ms | 8551 ms | 8551 ms | 0 |
| create-to-prompt, 30 concurrent | 30 | 4392 ms | 8203 ms | 8552 ms | 8552 ms | 0 |
| check file_exists | 200 | 1.8 ms | 2.3 ms | 2.4 ms | 2.6 ms | 0 |
| destroy | 30 | 36.5 ms | 41.1 ms | 41.4 ms | 41.4 ms | 0 |
| cycle create-to-prompt, sequential | 100 | 313 ms | 373 ms | 377 ms | 380 ms | 0 |
| cycle total (create, prompt, destroy) | 100 | 351 ms | 410 ms | 414 ms | 415 ms | 0 |

After the run List returned no bench sessions and `docker ps -aq --filter label=shellcamp.session` returned nothing.

Against the targets: the docker driver misses click-to-prompt by a wide margin. One start alone costs about 300 ms (p50 313 ms, over the 150 ms target, p99 377 ms, under 500 ms), and with 30 concurrent starts the daemon's createMu turns that into a queue: 8.55 s for 30 is 285 ms each, so p50 is 4.4 s and p99 8.6 s. The prompt arrives well under a millisecond after Create returns, because Create already spawns the shell, so all the time is in Create, and the serialization is the first thing to fix, before driver speed. Checks are far inside the 200 ms target at 2.4 ms p99, but they ran one at a time on an idle daemon. The cycle run shows no leftover sessions or containers after 100 cycles; the mounts, cgroups and processes part of that target only means something on the native driver. Idle sessions per 16 GB host was not measured. The docker driver is the fallback; the native driver numbers are still to be measured, as root.

## 2026-12-13, docker driver, parallel starts

Same machine and bench settings, `-cycles 20`. The daemon no longer has createMu: each id has its own lock, a slot is reserved against max-sessions before the driver call, and at most `-max-starting` (default 8) driver starts run at once.

30 concurrent starts finished in 1.13 s, against 8.55 s before. A second run gave 1.24 s.

| | n | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|
| create RPC, 30 concurrent, before (createMu) | 30 | 4392 ms | 8202 ms | 8551 ms | 8551 ms | 0 |
| create RPC, 30 concurrent, parallel starts | 30 | 654 ms | 1090 ms | 1125 ms | 1125 ms | 0 |
| create-to-prompt, 30 concurrent, parallel starts | 30 | 654 ms | 1090 ms | 1125 ms | 1125 ms | 0 |
| check file_exists | 200 | 1.7 ms | 2.2 ms | 2.5 ms | 2.8 ms | 0 |
| destroy | 30 | 38.0 ms | 40.9 ms | 41.6 ms | 41.6 ms | 0 |
| cycle create-to-prompt, sequential | 20 | 305 ms | 358 ms | 361 ms | 361 ms | 0 |
| cycle total (create, prompt, destroy) | 20 | 340 ms | 399 ms | 400 ms | 400 ms | 0 |

After the run List returned no bench sessions and `docker ps -aq --filter label=shellcamp.session` returned nothing. A single start is unchanged at about 300 ms, so 30 starts now take roughly four waves of 8, each slower than a lone start since 8 starts contend in dockerd. p99 at 1.1 s is still over the 500 ms target; the rest is driver speed.

## 2026-12-13, native driver

Same machine. shellcampd `-driver native` ran as root inside a privileged Docker container with its own cgroup namespace (the container's processes moved to a leaf cgroup first, as `scripts/test-native.sh` does), image alpine owned by uid 100000, bench at `-n 30 -cycles 100 -checks 200`. The driver no longer holds its lock across a start, so the daemon's parallel starts reach it.

30 concurrent starts finished in 63 ms.

| | n | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|
| create RPC, 30 concurrent | 30 | 39.5 ms | 62.2 ms | 62.2 ms | 62.2 ms | 0 |
| create-to-prompt, 30 concurrent | 30 | 42.2 ms | 62.4 ms | 62.5 ms | 62.5 ms | 0 |
| check file_exists | 200 | 0.1 ms | 0.2 ms | 0.5 ms | 0.8 ms | 0 |
| destroy | 30 | 11.4 ms | 13.4 ms | 14.5 ms | 14.5 ms | 0 |
| cycle create-to-prompt, sequential | 100 | 7.3 ms | 8.9 ms | 10.4 ms | 15.3 ms | 0 |
| cycle total (create, prompt, destroy) | 100 | 18.4 ms | 21.0 ms | 21.8 ms | 26.5 ms | 0 |

After the 100 cycles and after the daemon's SIGTERM: no shellcamp mounts in `/proc/self/mountinfo`, no `s-*` cgroups, an empty state dir.

200 idle sessions (`sandboxctl create` in a loop, default limits) used 396 MiB by the sum of their `memory.current`, and MemAvailable dropped by 595 MiB, about 3 MiB per session. Memory is not what limits sessions on a 16 GB host; the cap is the plan's worst-case formula (memory limit plus tmpfs per session).

Against the targets, all met on this machine: click-to-prompt p50 7 ms alone and 42 ms with 30 at once, p99 63 ms (target p50 < 150 ms, p99 < 500 ms); check p99 0.5 ms (< 200 ms); zero leftovers after 100 cycles; well over 200 idle sessions. Caveat: the daemon ran in a container, not under systemd on a host, and this is one machine.
