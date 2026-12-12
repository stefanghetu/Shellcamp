package native

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadIn(t *testing.T) {
	root := filepath.Join(t.TempDir(), "a", "b", "root") // deep enough for ../../etc to exist on the host side
	writeFiles(t, root, map[string]string{"etc/passwd": "inside\n", "big": strings.Repeat("x", maxFileSize+10)})
	for link, target := range map[string]string{
		"rel":         "../../etc/passwd",
		"abs":         "/etc/passwd",
		"etc/up":      "../../../../../../etc/passwd",
		"etc/hop":     "/abs",
		"etc/selfdir": "/proc/self/root/etc/passwd", // a magic link on the host, nothing here
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"/etc/passwd", "etc/passwd", "/rel", "/abs", "/etc/up", "/etc/hop", "/../../etc/passwd", "../etc/passwd"} {
		if got, err := readIn(root, p); err != nil || string(got) != "inside\n" {
			t.Errorf("readIn(%q) = %q, %v; want the sandbox's file", p, got, err)
		}
	}
	for _, p := range []string{"/missing", "/etc/selfdir", "/rel/x"} {
		if _, err := readIn(root, p); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ENOTDIR) {
			t.Errorf("readIn(%q) = %v, want not exist", p, err)
		}
	}
	if _, err := readIn(root, "/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v must wrap fs.ErrNotExist", err)
	}
	if got, err := readIn(root, "/big"); err != nil || len(got) != maxFileSize {
		t.Errorf("big file: %d bytes, %v; want the cap", len(got), err)
	}
	if err := unix.Mkfifo(filepath.Join(root, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/fifo", "/etc"} { // a fifo would block forever
		if _, err := readIn(root, p); err == nil {
			t.Errorf("readIn(%q) succeeded", p)
		}
	}
}

func TestCgroupFiles(t *testing.T) {
	root := t.TempDir()
	d := &Driver{parent: filepath.Join(root, "shellcamp-x"), state: t.TempDir()}
	if err := d.setupCgroups(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"cgroup.subtree_control", "shellcamp-x/cgroup.subtree_control"} {
		if b, _ := os.ReadFile(filepath.Join(root, p)); string(b) != controllers {
			t.Errorf("%s = %q", p, b)
		}
	}
	f, err := d.newCgroup("s1", sandbox.Limits{MemoryMB: 64, CPUMillis: 500, Pids: 32})
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	cg := d.cgroup("s1")
	if cg != filepath.Join(root, "shellcamp-x", "s-s1") {
		t.Fatalf("cgroup path %s", cg)
	}
	// memory.swap.max is skipped when missing, as here
	for file, want := range map[string]string{
		"memory.max": "67108864", "memory.oom.group": "1", "pids.max": "32", "cpu.max": "50000 100000",
	} {
		if b, _ := os.ReadFile(filepath.Join(cg, file)); string(b) != want {
			t.Errorf("%s = %q, want %q", file, b, want)
		}
	}
	if _, err := os.Stat(filepath.Join(cg, "memory.swap.max")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("memory.swap.max created: %v", err)
	}
	if _, err := d.newCgroup("s1", sandbox.Limits{MemoryMB: 1, CPUMillis: 1, Pids: 1}); err == nil {
		t.Error("newCgroup over an existing one succeeded")
	}
	f, err = d.newCgroup("tiny", sandbox.Limits{MemoryMB: 1, CPUMillis: 5, Pids: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if b, _ := os.ReadFile(filepath.Join(d.cgroup("tiny"), "cpu.max")); string(b) != "1000 100000" {
		t.Errorf("cpu.max for 5 millis = %q", b)
	}
	os.RemoveAll(d.cgroup("tiny"))

	os.Mkdir(filepath.Join(d.state, "s1"), 0o755)
	os.Mkdir(filepath.Join(d.state, "s2"), 0o755)
	os.Mkdir(filepath.Join(d.parent, "s-s3"), 0o755)
	os.Mkdir(filepath.Join(d.parent, "other"), 0o755)
	os.Mkdir(filepath.Join(d.parent, "s-BAD"), 0o755)
	ids, err := d.leftovers()
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []string{"s1", "s2", "s3"}) {
		t.Errorf("leftovers = %v, %v", ids, err)
	}
}

func TestKillCgroup(t *testing.T) {
	cg := t.TempDir()
	if err := killCgroup(context.Background(), filepath.Join(cg, "gone")); err != nil {
		t.Fatal("missing cgroup:", err)
	}
	writeFiles(t, cg, map[string]string{"cgroup.events": "populated 1\nfrozen 0\n"})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := killCgroup(ctx, cg); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("still populated: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(cg, "cgroup.kill")); string(b) != "1" {
		t.Fatalf("cgroup.kill = %q", b)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		// rename: a plain write truncates first and the poll could read it empty; cgroupfs is atomic
		os.WriteFile(filepath.Join(cg, "events.new"), []byte("populated 0\nfrozen 0\n"), 0o644)
		os.Rename(filepath.Join(cg, "events.new"), filepath.Join(cg, "cgroup.events"))
	}()
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := killCgroup(ctx, cg); err != nil {
		t.Fatal(err)
	}
}

func TestCgroupStats(t *testing.T) {
	cg := t.TempDir()
	writeFiles(t, cg, map[string]string{
		"cpu.stat":       "usage_usec 1234\nuser_usec 1000\nsystem_usec 234\n",
		"memory.current": "4096\n",
		"pids.current":   "3\n",
		"memory.events":  "low 0\nhigh 0\nmax 5\noom 1\noom_kill 2\noom_group_kill 1\n",
	})
	if s, err := cgroupStats(cg); err != nil || s != (sandbox.Stats{CPUUsageUsec: 1234, MemoryBytes: 4096, Pids: 3}) {
		t.Errorf("cgroupStats = %+v, %v", s, err)
	}
	if n, err := oomKills(cg); err != nil || n != 2 {
		t.Errorf("oomKills = %d, %v", n, err) // not oom_group_kill
	}
	writeFiles(t, cg, map[string]string{"cpu.stat": "user_usec 1\n"})
	if _, err := cgroupStats(cg); err == nil {
		t.Error("cpu.stat without usage_usec parsed")
	}
}

func TestProcessesAndPorts(t *testing.T) {
	cg, proc := t.TempDir(), t.TempDir()
	writeFiles(t, cg, map[string]string{"cgroup.procs": "10\n42\n43\n44\n"})
	writeFiles(t, proc, map[string]string{
		"10/cmdline": "/proc/self/fd/4\x00",
		"42/cmdline": "nc\x00-l\x00-p\x008080\x00",
		"43/cmdline": "", // zombie; 44 exited between the two reads
		"10/net/tcp": "  sl  local_address rem_address   st\n   0: 00000000:1F90 00000000:0000 0A\n",
	})
	got, err := processes(cg, proc, 10)
	if err != nil || !slices.Equal(got, []sandbox.Process{{PID: 42, Cmdline: "nc -l -p 8080"}}) {
		t.Errorf("processes = %+v, %v", got, err)
	}
	if ports, err := listening(proc, 10); err != nil || !slices.Equal(ports, []uint16{8080}) {
		t.Errorf("listening = %v, %v", ports, err) // no tcp6 is fine
	}
	if _, err := listening(proc, 11); err == nil {
		t.Error("listening without tcp succeeded")
	}
}
