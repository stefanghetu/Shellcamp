package native

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

// TestMain doubles as shellcamp-init, so the root test needs no separate build.
func TestMain(m *testing.M) {
	if os.Getenv("SHELLCAMP_TEST_INIT") == "1" {
		if err := Init(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestFields(t *testing.T) {
	for _, c := range []struct {
		msg  string
		verb string
		n    int
		want []uint32
	}{
		{"spawn 80 24", "spawn", 2, []uint32{80, 24}},
		{"exit 12 137", "exit", 2, []uint32{12, 137}},
		{"pty 7", "pty", 1, []uint32{7}},
		{"spawn 80", "spawn", 2, nil},
		{"spawn 80 24 1", "spawn", 2, nil},
		{"spawn  80 24", "spawn", 2, nil},
		{"spawn -1 24", "spawn", 2, nil},
		{"spawn 99999999999 24", "spawn", 2, nil},
		{"pty 7", "exit", 1, nil},
		{"", "pty", 0, nil},
	} {
		got, ok := fields([]byte(c.msg), c.verb, c.n)
		if ok != (c.want != nil) || !slices.Equal(got, c.want) {
			t.Errorf("fields(%q, %q, %d) = %v, %v", c.msg, c.verb, c.n, got, ok)
		}
	}
}

func TestMasked(t *testing.T) {
	for _, p := range masked {
		if filepath.Clean(p) != p || !strings.HasPrefix(p, "/proc/") {
			t.Errorf("masked path %q must be clean and under /proc", p)
		}
	}
	if !slices.Contains(masked, "/proc/kcore") || !slices.Contains(masked, "/proc/keys") {
		t.Error("kcore and keys must be masked")
	}
}

// TestProtocol plays init against the daemon side of the control socket.
func TestProtocol(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	peer := fds[1]
	defer unix.Close(peer)
	f := os.NewFile(uintptr(fds[0]), "ctl")
	c, err := net.FileConn(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	b := &box{ctl: c.(*net.UnixConn), replies: make(chan reply, 1), dead: make(chan struct{}), shells: map[uint32]*terminal{}}
	defer b.ctl.Close()
	go b.read()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	send := func(msg string, fd int) {
		var oob []byte
		if fd >= 0 {
			oob = unix.UnixRights(fd)
		}
		if err := unix.Sendmsg(peer, []byte(msg), oob, nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	pty := func(msg string) *terminal {
		r, w, _ := os.Pipe() // stands in for a PTY master
		defer r.Close()
		defer w.Close()
		send(msg, int(r.Fd()))
		term, err := b.await(ctx)
		if err != nil || term == nil {
			t.Fatalf("%s: %v, %v", msg, term, err)
		}
		return term
	}

	send("ready", -1)
	if term, err := b.await(ctx); term != nil || err != nil {
		t.Fatalf("ready: %v, %v", term, err)
	}
	send("err no shell", -1)
	if _, err := b.await(ctx); err == nil || !strings.Contains(err.Error(), "no shell") {
		t.Fatalf("err reply: %v", err)
	}

	t1 := pty("pty 7")
	send("exit 7 3", -1)
	if code, oom, err := t1.Wait(ctx); code != 3 || oom || err != nil {
		t.Fatalf("Wait = %d, %v, %v", code, oom, err)
	}
	t1.Close()

	t2 := pty("pty 8")
	defer t2.Close()
	send(strings.Repeat("x", maxMsg+1), -1) // too long: the daemon stops trusting init
	if _, _, err := t2.Wait(ctx); !errors.Is(err, errInitGone) {
		t.Fatalf("Wait after junk = %v", err)
	}
	select {
	case <-b.dead:
	case <-ctx.Done():
		t.Fatal("reader still running after junk")
	}
}

// TestNative creates a real sandbox. Needs root and an image owned by uid
// 100000 at $SHELLCAMP_IMAGES/alpine (default /var/lib/shellcamp/images), see README.
func TestNative(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	images := os.Getenv("SHELLCAMP_IMAGES")
	if images == "" {
		images = "/var/lib/shellcamp/images"
	}
	if _, err := os.Stat(filepath.Join(images, "alpine")); err != nil {
		t.Skip("no alpine image:", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELLCAMP_TEST_INIT", "1") // inherited by init, see TestMain
	state, err := os.MkdirTemp("", "shellcamp-native")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(state); err != nil { // not RemoveAll: leftovers must fail the test
			t.Error(err)
		}
	})
	d, err := New(images, state, exe)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	id := "test-native"
	spec := sandbox.Spec{ID: id, Image: "alpine", Limits: sandbox.Limits{TmpfsMB: 16}}
	if err := d.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	defer d.Destroy(context.Background(), id)
	if err := d.Create(ctx, spec); err != nil {
		t.Fatal("repeated Create:", err)
	}
	if ids, err := d.List(ctx); err != nil || !slices.Contains(ids, id) {
		t.Fatalf("List = %v, %v", ids, err)
	}

	term, err := d.Spawn(ctx, id, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if err := term.Resize(100, 30); err != nil {
		t.Fatal("Resize:", err)
	}
	term.Write([]byte("echo ok-$((6*7)) $(id -u) $(hostname) $(stty size); exit 3\n"))
	out, _ := io.ReadAll(term) // ends with EIO once the shell is gone
	if !strings.Contains(string(out), "ok-42 0 shellcamp 30 100") {
		t.Fatalf("terminal output %q", out)
	}
	if code, _, err := term.Wait(ctx); err != nil || code != 3 {
		t.Fatalf("Wait = %d, %v", code, err)
	}
	term.Close()

	if err := d.Destroy(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := d.Destroy(ctx, id); err != nil {
		t.Fatal("second Destroy:", err)
	}
	if _, err := d.Spawn(ctx, id, 80, 24); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("Spawn after Destroy = %v", err)
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mounts), state) {
		t.Fatalf("mounts left under %s", state)
	}
}
