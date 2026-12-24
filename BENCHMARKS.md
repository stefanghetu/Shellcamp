# Benchmarks

`sandboxctl bench` against a running shellcampd. Prompt = Create call until the first Attach output byte. Bench sessions: 64 MB, 250 millis CPU, 64 pids, image alpine; 200 file_exists checks round-robin over the live sessions.

```
make build
bin/shellcampd -driver docker -socket $XDG_RUNTIME_DIR/scb/d.sock &
bin/sandboxctl -socket $XDG_RUNTIME_DIR/scb/d.sock bench -n 30 -cycles 100
```

Machine: AMD Ryzen 9 7940HS, 16 threads, 30 GB RAM, Linux 7.0.0-48-generic, Docker 29.9.3. Targets: prompt p50 < 150 ms, p99 < 500 ms; check p99 < 200 ms; no leftovers.

## 2026-12-12, docker, creates serialized (createMu)

30 concurrent starts in 8.55 s: one start costs ~300 ms and createMu queues them.

| | n | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|
| create RPC, 30 concurrent | 30 | 4392 ms | 8202 ms | 8551 ms | 8551 ms | 0 |
| create-to-prompt, 30 concurrent | 30 | 4392 ms | 8203 ms | 8552 ms | 8552 ms | 0 |
| check file_exists | 200 | 1.8 ms | 2.3 ms | 2.4 ms | 2.6 ms | 0 |
| destroy | 30 | 36.5 ms | 41.1 ms | 41.4 ms | 41.4 ms | 0 |
| cycle create-to-prompt, sequential | 100 | 313 ms | 373 ms | 377 ms | 380 ms | 0 |
| cycle total (create, prompt, destroy) | 100 | 351 ms | 410 ms | 414 ms | 415 ms | 0 |

## 2026-12-13, docker, parallel starts (-max-starting 8), -cycles 20

30 concurrent starts in 1.13 s; p99 still over target, the rest is dockerd.

| | n | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|
| create RPC, 30 concurrent | 30 | 654 ms | 1090 ms | 1125 ms | 1125 ms | 0 |
| create-to-prompt, 30 concurrent | 30 | 654 ms | 1090 ms | 1125 ms | 1125 ms | 0 |
| check file_exists | 200 | 1.7 ms | 2.2 ms | 2.5 ms | 2.8 ms | 0 |
| destroy | 30 | 38.0 ms | 40.9 ms | 41.6 ms | 41.6 ms | 0 |
| cycle create-to-prompt, sequential | 20 | 305 ms | 358 ms | 361 ms | 361 ms | 0 |
| cycle total (create, prompt, destroy) | 20 | 340 ms | 399 ms | 400 ms | 400 ms | 0 |

## 2026-12-13, native

shellcampd ran as root in a privileged container with its own cgroup namespace (as `scripts/test-native.sh`), not on a host under systemd. 30 concurrent starts in 63 ms; all targets met.

| | n | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|
| create RPC, 30 concurrent | 30 | 39.5 ms | 62.2 ms | 62.2 ms | 62.2 ms | 0 |
| create-to-prompt, 30 concurrent | 30 | 42.2 ms | 62.4 ms | 62.5 ms | 62.5 ms | 0 |
| check file_exists | 200 | 0.1 ms | 0.2 ms | 0.5 ms | 0.8 ms | 0 |
| destroy | 30 | 11.4 ms | 13.4 ms | 14.5 ms | 14.5 ms | 0 |
| cycle create-to-prompt, sequential | 100 | 7.3 ms | 8.9 ms | 10.4 ms | 15.3 ms | 0 |
| cycle total (create, prompt, destroy) | 100 | 18.4 ms | 21.0 ms | 21.8 ms | 26.5 ms | 0 |

200 idle sessions (default limits): 396 MiB summed `memory.current`, MemAvailable down 595 MiB, ~3 MiB each.

No run left sessions or containers. The native run also left no mounts, cgroups or state dir entries, after 100 cycles and after SIGTERM.

## 2026-12-24, native, under systemd

`scripts/test-deploy.sh` on a GitHub runner (4 vCPU, 16 GB RAM, Ubuntu 26.04), with the units of `deploy/`. It runs in CI on every push. All targets met.

| | n | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|
| create RPC, 30 concurrent | 30 | 74.0 ms | 106.0 ms | 106.7 ms | 106.7 ms | 0 |
| create-to-prompt, 30 concurrent | 30 | 77.8 ms | 106.8 ms | 106.9 ms | 106.9 ms | 0 |
| check file_exists | 200 | 0.2 ms | 0.2 ms | 0.3 ms | 0.8 ms | 0 |
| destroy | 30 | 11.3 ms | 11.7 ms | 11.8 ms | 11.8 ms | 0 |
| cycle create-to-prompt, sequential | 1000 | 7.7 ms | 8.4 ms | 9.0 ms | 9.8 ms | 0 |
| cycle total (create, prompt, destroy) | 1000 | 18.9 ms | 19.8 ms | 20.5 ms | 21.8 ms | 0 |

200 idle sessions take 461 MiB of the host's 16 GB, ~2.3 MiB each.

Nothing was left after the 1000 cycles, after `kill -9` of the daemon with 200 sandboxes running, nor after `systemctl stop`: no cgroups, processes, mounts or state dir.
