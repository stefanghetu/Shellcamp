package native

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

const controllers = "+cpu +memory +pids"

// cgroup is the sandbox's cgroup v2 directory.
func (d *Driver) cgroup(id string) string {
	return filepath.Join(d.parent, "s-"+id)
}

// setupCgroups enables the controllers down to the driver's cgroup. The
// daemon must not live in a cgroup it enables them on (no internal
// processes), see README.
func (d *Driver) setupCgroups() error {
	if err := os.MkdirAll(d.parent, 0o755); err != nil {
		return err
	}
	for _, p := range []string{filepath.Dir(d.parent), d.parent} {
		if err := write(p, "cgroup.subtree_control", controllers); err != nil {
			return err
		}
	}
	return nil
}

// newCgroup makes the sandbox's cgroup with its limits and returns it open,
// for CLONE_INTO_CGROUP.
func (d *Driver) newCgroup(id string, l sandbox.Limits) (*os.File, error) {
	cg := d.cgroup(id)
	if err := os.Mkdir(cg, 0o755); err != nil {
		return nil, err
	}
	for _, kv := range [][2]string{
		{"memory.max", strconv.FormatUint(uint64(l.MemoryMB)<<20, 10)},
		{"memory.swap.max", "0"},
		{"memory.oom.group", "1"}, // an OOM ends the whole sandbox, not a random process in it
		{"pids.max", strconv.FormatUint(uint64(l.Pids), 10)},
		{"cpu.max", fmt.Sprintf("%d 100000", max(uint64(l.CPUMillis)*100, 1000))}, // the kernel rejects a quota under 1 ms
	} {
		if kv[0] == "memory.swap.max" {
			// missing without swap accounting; stat because an O_CREAT write there fails with EACCES, not ENOENT.
			// shortcut: with swap but swapaccount=0 a sandbox can swap past memory.max, refuse to start then if it matters.
			if _, err := os.Stat(filepath.Join(cg, kv[0])); errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		if err := write(cg, kv[0], kv[1]); err != nil {
			return nil, err
		}
	}
	return os.Open(cg)
}

func write(dir, file, v string) error {
	if err := os.WriteFile(filepath.Join(dir, file), []byte(v), 0o644); err != nil {
		return fmt.Errorf("cgroup: %w", err)
	}
	return nil
}

// killCgroup kills every process in cg and waits until it is empty. A
// missing cgroup is fine.
func killCgroup(ctx context.Context, cg string) error {
	err := os.WriteFile(filepath.Join(cg, "cgroup.kill"), []byte("1"), 0o644)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for {
		n, err := cgValue(filepath.Join(cg, "cgroup.events"), "populated")
		if err != nil || n == 0 {
			return err
		}
		// shortcut: polls cgroup.events, switch to inotify on it if teardown latency matters.
		select {
		case <-ctx.Done():
			return fmt.Errorf("cgroup %s still populated: %w", cg, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func cgroupStats(cg string) (sandbox.Stats, error) {
	cpu, err := cgValue(filepath.Join(cg, "cpu.stat"), "usage_usec")
	if err != nil {
		return sandbox.Stats{}, err
	}
	mem, err := cgValue(filepath.Join(cg, "memory.current"), "")
	if err != nil {
		return sandbox.Stats{}, err
	}
	pids, err := cgValue(filepath.Join(cg, "pids.current"), "")
	return sandbox.Stats{CPUUsageUsec: cpu, MemoryBytes: mem, Pids: uint32(pids)}, err
}

func oomKills(cg string) (uint64, error) {
	return cgValue(filepath.Join(cg, "memory.events"), "oom_kill")
}

// cgValue reads key from a flat keyed cgroup file ("key value" lines), or
// the whole file as one number when key is "".
func cgValue(path, key string) (uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	if key == "" {
		return strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	}
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == key {
			return strconv.ParseUint(f[1], 10, 64)
		}
	}
	return 0, fmt.Errorf("no %s in %s", key, path)
}
