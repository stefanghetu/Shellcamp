//go:build amd64 || arm64

package native

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/bpf"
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

// fakeInit returns a box and init's side of its control socket: send a
// message with an fd (-1 for none), recv the next request and its fd.
func fakeInit(t *testing.T) (*box, func(msg string, fd int), func() (string, int)) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	peer := fds[1]
	t.Cleanup(func() { unix.Close(peer) })
	f := os.NewFile(uintptr(fds[0]), "ctl")
	c, err := net.FileConn(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	b := newBox(c.(*net.UnixConn))
	t.Cleanup(func() { b.ctl.Close() })
	go b.read()
	send := func(msg string, fd int) {
		var oob []byte
		if fd >= 0 {
			oob = unix.UnixRights(fd)
		}
		if err := unix.Sendmsg(peer, []byte(msg), oob, nil, 0); err != nil {
			t.Error(err)
		}
	}
	recv := func() (string, int) {
		buf, oob := make([]byte, maxMsg), make([]byte, unix.CmsgSpace(4))
		n, oobn, _, _, err := unix.Recvmsg(peer, buf, oob, unix.MSG_CMSG_CLOEXEC)
		if err != nil {
			t.Fatal(err)
		}
		return string(buf[:n]), takeFD(oob[:oobn])
	}
	return b, send, recv
}

// TestProtocol plays init against the daemon side of the control socket.
func TestProtocol(t *testing.T) {
	b, send, _ := fakeInit(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pty := func(msg string) *terminal {
		f, err := os.Open("/dev/null") // a char device, stands in for a PTY master
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		send(msg, int(f.Fd()))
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

	// a pty must be a char device and out a pipe, or init is lying
	r, w, _ := os.Pipe()
	null, _ := os.Open("/dev/null")
	for _, c := range []struct {
		msg string
		f   *os.File
	}{{"pty 5", r}, {"out 5", null}} {
		send(c.msg, int(c.f.Fd()))
		if term, err := b.await(ctx); term != nil || err == nil {
			t.Fatalf("%s with the wrong fd type: %v, %v", c.msg, term, err)
		}
	}
	r.Close()
	w.Close()
	null.Close()

	t1 := pty("pty 7")
	send("exit 7 3", -1)
	if code, oom, err := t1.Wait(ctx); code != 3 || oom || err != nil {
		t.Fatalf("Wait = %d, %v, %v", code, oom, err)
	}
	t1.Close()

	t2 := pty("pty 8")
	defer t2.Close()
	null, _ = os.Open("/dev/null")
	defer null.Close()
	for i := range 9 { // nobody asked: at most the one buffered reply is kept
		send(fmt.Sprintf("pty %d", 100+i), int(null.Fd()))
	}
	send(strings.Repeat("x", maxMsg+1), -1) // too long: the daemon stops trusting init
	if _, _, err := t2.Wait(ctx); !errors.Is(err, errInitGone) {
		t.Fatalf("Wait after junk = %v", err)
	}
	select {
	case <-b.dead:
	case <-ctx.Done():
		t.Fatal("reader still running after junk")
	}
	if len(b.shells) > 2 {
		t.Errorf("%d terminals kept, want t2 and one reply", len(b.shells))
	}
}

// TestRunScriptProtocol plays init for RunScript: source by fd, output by
// pipe, exit code by "exit", and "kill" after a timeout.
func TestRunScriptProtocol(t *testing.T) {
	b, send, recv := fakeInit(t)
	d := &Driver{boxes: map[string]*box{"s": b}}
	type result struct {
		code int
		out  []byte
		err  error
	}
	start := func(ctx context.Context, source string) chan result {
		c := make(chan result, 1)
		go func() {
			code, out, err := d.RunScript(ctx, "s", source)
			c <- result{code, out, err}
		}()
		return c
	}
	// serve answers a run request with pid, writes out and then reports code
	serve := func(want string, pid int, out []byte, code int) {
		msg, fd := recv()
		f := os.NewFile(uintptr(fd), "script")
		src, _ := io.ReadAll(f)
		f.Close()
		if msg != "run" || string(src) != want {
			t.Fatalf("request %q with source %q", msg, src)
		}
		r, w, _ := os.Pipe()
		send(fmt.Sprintf("out %d", pid), int(r.Fd()))
		r.Close()
		w.Write(out) // blocks past the pipe buffer until the daemon reads
		w.Close()
		send(fmt.Sprintf("exit %d %d", pid, code), -1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	long := "echo hi; exit 4 #" + strings.Repeat("x", 4*maxMsg) // past maxMsg: must go by fd
	c := start(ctx, long)
	serve(long, 9, []byte("hi\n"), 4)
	if r := <-c; r.code != 4 || string(r.out) != "hi\n" || r.err != nil {
		t.Fatalf("RunScript = %d, %q, %v", r.code, r.out, r.err)
	}

	tctx, tcancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer tcancel()
	c = start(tctx, "sleep 9")
	if msg, fd := recv(); msg != "run" || fd < 0 {
		t.Fatalf("request %q, fd %d", msg, fd)
	} else {
		unix.Close(fd)
	}
	r, w, _ := os.Pipe() // w stays open: the script never ends
	defer w.Close()
	send("out 11", int(r.Fd()))
	r.Close()
	if res := <-c; !errors.Is(res.err, context.DeadlineExceeded) {
		t.Fatalf("RunScript past its ctx = %d, %v", res.code, res.err)
	}
	if msg, _ := recv(); msg != "kill 11" {
		t.Fatalf("after timeout init got %q, want kill 11", msg)
	}
}

// TestRunScriptCallerGone checks that a caller ctx ending before init
// replies kills only the script, never init, and that a script which has
// already exited gets no kill.
func TestRunScriptCallerGone(t *testing.T) {
	b, send, recvFD := fakeInit(t)
	d := &Driver{boxes: map[string]*box{"s": b}}
	recv := func() string {
		msg, fd := recvFD()
		closeFD(fd)
		return msg
	}
	out := func(pid int) *os.File { // sends "out pid" and returns the script's end
		r, w, _ := os.Pipe()
		send(fmt.Sprintf("out %d", pid), int(r.Fd()))
		r.Close()
		return w
	}
	run := func(ctx context.Context) chan error {
		c := make(chan error, 1)
		go func() { _, _, err := d.RunScript(ctx, "s", "true"); c <- err }()
		return c
	}

	// the reply comes after the caller left: the script is killed, init lives
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	c := run(ctx)
	if msg := recv(); msg != "run" {
		t.Fatalf("request %q", msg)
	}
	<-ctx.Done()
	w := out(12)
	defer w.Close()
	if err := <-c; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunScript = %v", err)
	}
	if msg := recv(); msg != "kill 12" {
		t.Fatalf("init got %q, want kill 12", msg)
	}

	// exited, but its output stays open past the ctx: no kill for a gone pgid
	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	c = run(ctx)
	recv()
	w2 := out(13)
	defer w2.Close()
	send("exit 13 5", -1)
	if err := <-c; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunScript = %v", err)
	}

	// init still serves, and the late reply above did not leak into this one
	c = run(context.Background())
	if msg := recv(); msg != "run" { // not "kill 13"
		t.Fatalf("init got %q, want run", msg)
	}
	out(14).Close()
	send("exit 14 0", -1)
	if err := <-c; err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.dead:
		t.Fatal("init connection ended")
	default:
	}
}

// TestCreatePlaceholder checks the bookkeeping for a Create in flight:
// listed, not usable, and waited out by Create and Destroy.
func TestCreatePlaceholder(t *testing.T) {
	p := &box{starting: make(chan struct{})}
	d := &Driver{boxes: map[string]*box{"s": p}}
	ctx := context.Background()
	if ids, _ := d.List(ctx); !slices.Equal(ids, []string{"s"}) {
		t.Fatalf("List = %v", ids)
	}
	if _, err := d.box("s"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("box of a starting id = %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := d.Destroy(short, "s"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Destroy while starting = %v", err)
	}
	if ids, _ := d.List(ctx); len(ids) != 1 {
		t.Fatalf("List after a cut Destroy = %v", ids)
	}

	created := make(chan error, 1)
	spec := sandbox.Spec{ID: "s", Image: "alpine", Limits: sandbox.Limits{MemoryMB: 1, CPUMillis: 1, Pids: 1}}
	go func() { created <- d.Create(ctx, spec) }()
	time.Sleep(20 * time.Millisecond)
	select {
	case err := <-created:
		t.Fatalf("Create returned during the start: %v", err)
	default:
	}
	b := &box{}
	d.mu.Lock()
	d.boxes["s"] = b // what Create does when its start succeeds
	d.mu.Unlock()
	close(p.starting)
	if err := <-created; err != nil {
		t.Fatal(err)
	}
	if got, err := d.box("s"); got != b || err != nil {
		t.Fatalf("box = %v, %v", got, err)
	}
}

var testLimits = sandbox.Limits{MemoryMB: 64, CPUMillis: 500, Pids: 64, TmpfsMB: 16}

// newNative returns a driver of the test's own and fails the test if it leaves
// a mount, a cgroup (so a process) or a state dir entry. Needs root and an
// image owned by uid 100000 at $SHELLCAMP_IMAGES/alpine/latest/rootfs
// (default /var/lib/shellcamp/images), see README.
func newNative(t *testing.T) (d *Driver, images, state, exe string) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	images = os.Getenv("SHELLCAMP_IMAGES")
	if images == "" {
		images = "/var/lib/shellcamp/images"
	}
	alpine := filepath.Join(images, "alpine")
	if _, err := os.Stat(alpine); err != nil {
		t.Skip("no alpine image:", err)
	}
	// next to alpine, layer:1 to go on top of it
	images = t.TempDir()
	layer := filepath.Join(images, "layer/1/rootfs")
	if err := errors.Join(os.Symlink(alpine, filepath.Join(images, "alpine")), os.MkdirAll(filepath.Join(layer, "etc"), 0o755),
		os.WriteFile(filepath.Join(layer, "etc/motd"), []byte("from the layer\n"), 0o644),
		os.Chown(layer, hostID, hostID), os.Chown(filepath.Join(layer, "etc"), hostID, hostID)); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELLCAMP_TEST_INIT", "1") // inherited by init, see TestMain
	state, err = os.MkdirTemp("", "shellcamp-native")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if mounts, err := os.ReadFile("/proc/self/mountinfo"); err != nil || strings.Contains(string(mounts), state) {
			t.Errorf("mounts left under %s, %v", state, err)
		}
		if err := os.Remove(state); err != nil { // not RemoveAll: leftovers must fail the test
			t.Error(err)
		}
	})
	d, err = New(images, state, exe, "/sys/fs/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.parent, "/sys/fs/cgroup/shellcamp-native") {
		t.Fatalf("cgroup %s, want one of this state dir's own", d.parent) // never a daemon's live sandboxes
	}
	t.Cleanup(func() {
		if err := os.Remove(d.parent); err != nil {
			t.Error(err)
		}
	})
	return d, images, state, exe
}

// TestNative drives a real sandbox through its whole life.
func TestNative(t *testing.T) {
	d, images, state, exe := newNative(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	id := "test-native"
	spec := sandbox.Spec{ID: id, Image: "layer:1", Base: []string{"alpine"}, Limits: testLimits}
	if err := d.Create(ctx, sandbox.Spec{ID: id, Image: "alpine"}); err == nil {
		t.Fatal("Create without limits succeeded")
	}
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
	cg := d.cgroup(id)
	for file, want := range map[string]string{"memory.max": "67108864", "memory.swap.max": "0", "pids.max": "64", "cpu.max": "50000 100000"} {
		if b, err := os.ReadFile(filepath.Join(cg, file)); err != nil || strings.TrimSpace(string(b)) != want {
			t.Errorf("%s = %q, %v; want %s", file, b, err, want)
		}
	}

	term, err := d.Spawn(ctx, id, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if err := term.Resize(100, 30); err != nil {
		t.Fatal("Resize:", err)
	}
	// nc off the PTY, or it would keep the terminal open after the shell exits
	term.Write([]byte("hostname > /etc/hostname; nc -l -p 8080 </dev/null >/dev/null 2>&1 & echo ready-$((6*7))\n"))
	readUntil(t, term, "ready-42")
	if b, err := d.ReadFile(ctx, id, "/etc/hostname"); err != nil || string(b) != "shellcamp\n" {
		t.Errorf("ReadFile /etc/hostname = %q, %v", b, err)
	}
	if _, err := d.ReadFile(ctx, id, "/nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadFile of a missing file = %v", err)
	}
	if !eventually(func() bool { p, _ := d.ListeningPorts(ctx, id); return slices.Contains(p, 8080) }) {
		t.Error("port 8080 not listening")
	}
	b, _ := d.box(id)
	procs, err := d.Processes(ctx, id)
	if err != nil || !slices.ContainsFunc(procs, func(p sandbox.Process) bool { return strings.Contains(p.Cmdline, "nc -l -p 8080") }) ||
		slices.ContainsFunc(procs, func(p sandbox.Process) bool { return p.PID == b.cmd.Process.Pid }) {
		t.Errorf("Processes = %+v, %v; want nc and no init", procs, err)
	}
	if s, err := d.Stats(ctx, id); err != nil || s.Pids < 3 || s.MemoryBytes == 0 || s.CPUUsageUsec == 0 {
		t.Errorf("Stats = %+v, %v", s, err)
	}
	// confinement, see harden; markers are computed so the echoed input never matches
	term.Write([]byte(`grep CapBnd /proc/self/status; grep -E 'NoNewPrivs|Seccomp:' /proc/self/status
unshare -U true 2>&1 | grep -q 'not permitted' && echo deny-$((40+1))
mount -t tmpfs x /mnt 2>&1 | grep -qiE 'not permitted|permission denied' && echo deny-$((40+2))
umount /proc/kcore 2>&1 | grep -q 'not permitted' && echo deny-$((40+3))
kill -ALRM 1; sleep 1; echo alive-$((3*3))
`))
	out := readUntil(t, term, "alive-9") // init survived the signal, or its exit would have taken the shell
	for _, want := range []string{"CapBnd:\t00000000a80425fb", "NoNewPrivs:\t1", "Seccomp:\t2", "deny-41", "deny-42", "deny-43"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
	term.Write([]byte("echo ok-$((6*7)) $(id -u) $(hostname) $(stty size) $(pwd); exit 3\n"))
	all, _ := io.ReadAll(term) // ends with EIO once the shell is gone
	if !strings.Contains(string(all), "ok-42 0 shellcamp 30 100 /root") {
		t.Fatalf("terminal output %q", all)
	}
	if code, oom, err := term.Wait(ctx); err != nil || code != 3 || oom {
		t.Fatalf("Wait = %d, %v, %v", code, oom, err)
	}
	term.Close()

	if code, out, err := d.RunScript(ctx, id, "pwd; cat /etc/motd; exit 4"); err != nil || code != 4 || string(out) != "/root\nfrom the layer\n" {
		t.Errorf("RunScript = %d, %q, %v; want 4, /root and the layer's motd", code, out, err)
	}
	// confined like a shell, stdin empty, stderr in the output
	_, status, err := d.RunScript(ctx, id, "grep -E 'CapBnd|NoNewPrivs|Seccomp:' /proc/self/status; cat; echo err >&2")
	for _, want := range []string{"CapBnd:\t00000000a80425fb", "NoNewPrivs:\t1", "Seccomp:\t2", "err"} {
		if err != nil || !strings.Contains(string(status), want) {
			t.Errorf("no %q in script output %q, %v", want, status, err)
		}
	}
	// a process cannot make the daemon hold megabytes of its argv
	if _, _, err := d.RunScript(ctx, id, `sh -c 'sleep 9 #' $(head -c 100000 /dev/zero | tr '\0' b) >/dev/null 2>&1 &`); err != nil {
		t.Error(err)
	}
	if !eventually(func() bool {
		p, _ := d.Processes(ctx, id)
		return slices.ContainsFunc(p, func(p sandbox.Process) bool {
			return strings.Contains(p.Cmdline, " bbb") && len(p.Cmdline) <= maxCmdline
		})
	}) {
		t.Error("no process with a cut command line")
	}
	if code, out, err := d.RunScript(ctx, id, "head -c 200000 /dev/zero | tr '\\0' a"); err != nil || code != 0 || len(out) != maxOutput {
		t.Errorf("big output: %d, %d bytes, %v; want 0, %d bytes", code, len(out), err, maxOutput)
	}
	tctx, tcancel := context.WithTimeout(ctx, 500*time.Millisecond)
	_, _, err = d.RunScript(tctx, id, "sleep 30; echo late") // the echo keeps sh from exec'ing sleep
	tcancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("RunScript past its ctx = %v", err)
	}
	if !eventually(func() bool {
		p, err := d.Processes(ctx, id)
		return err == nil && !slices.ContainsFunc(p, func(p sandbox.Process) bool { return strings.Contains(p.Cmdline, "sleep 30") })
	}) {
		t.Error("script still running after its timeout")
	}

	// memory.oom.group ends the whole sandbox, so this goes last for it
	term, err = d.Spawn(ctx, id, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	term.Write([]byte("tail /dev/zero\n"))
	io.ReadAll(term)
	if code, oom, err := term.Wait(ctx); err != nil || code != 137 || !oom {
		t.Errorf("Wait after OOM = %d, %v, %v; want 137, true", code, oom, err)
	}
	term.Close()

	if err := d.Destroy(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := d.Create(ctx, spec); err != nil {
		t.Fatal("Create after Destroy:", err)
	}
	term, err = d.Spawn(ctx, id, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	term.Write([]byte("f(){ f|f& }; f; echo bomb-$((2*3))\n")) // ash picks the : builtin over a function, so the bomb is f
	readUntil(t, term, "bomb-6")
	if !eventually(func() bool { n, _ := cgValue(filepath.Join(cg, "pids.events"), "max"); return n > 0 }) {
		t.Error("fork bomb never hit pids.max")
	}
	if s, err := d.Stats(ctx, id); err != nil || s.Pids > 64 {
		t.Errorf("Stats under fork bomb = %+v, %v", s, err)
	}
	// a restarted daemon tears down what the last one left
	if d2, err := New(images, state, exe, "/sys/fs/cgroup"); err != nil || len(d2.boxes) != 0 {
		t.Fatalf("New over a live sandbox = %v", err)
	}
	if _, err := os.Stat(cg); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cgroup left after New: %v", err)
	}

	if err := d.Destroy(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cg); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cgroup left after Destroy: %v", err)
	}
	if err := d.Destroy(ctx, id); err != nil {
		t.Fatal("second Destroy:", err)
	}
	if _, err := d.Spawn(ctx, id, 80, 24); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("Spawn after Destroy = %v", err)
	}
}

// TestNativeEscape looks, as root inside, for what each layer must hide or refuse.
func TestNativeEscape(t *testing.T) {
	d, _, state, _ := newNative(t)
	for name, profile := range map[string]sandbox.Profile{"default": sandbox.ProfileDefault, "syslab": sandbox.ProfileSyslab} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := d.Create(ctx, sandbox.Spec{ID: name, Image: "alpine", Limits: testLimits, Profile: profile}); err != nil {
				t.Fatal(err)
			}
			defer d.Destroy(context.Background(), name)
			// a line of output is a hole
			_, out, err := d.RunScript(ctx, name, `
[ "$(tr -s ' ' </proc/self/uid_map)" = " 0 100000 65536" ] || echo "uid map: $(cat /proc/self/uid_map)"
[ "$(cat /proc/self/cgroup)" = 0::/ ] || echo "cgroup path: $(cat /proc/self/cgroup)"
[ "$(tail -n +3 /proc/net/dev | cut -d: -f1 | tr -d ' ')" = lo ] || echo "network: $(cat /proc/net/dev)"
[ $(ls -d /proc/[0-9]* | wc -l) -lt 9 ] || echo host processes
[ -e `+state+` ] && echo host files
for f in /proc/sysrq-trigger /proc/sys/kernel/core_pattern /proc/sys/vm/drop_caches; do (: >>$f) 2>/dev/null && echo opens $f for writing; done
[ -s /proc/kcore ] && echo reads kcore
mknod /root/disk b 8 0 2>/dev/null && echo device node
dd if=/dev/zero of=/root/big bs=1M count=20 2>/dev/null && echo 20 MB on a 16 MB disk
rm /root/big
if mount -t cgroup2 c /mnt 2>/dev/null; then echo max 2>/dev/null >/mnt/memory.max && echo raised its limit; mkdir /mnt/x 2>/dev/null && echo made a cgroup
elif [ `+name+` = syslab ]; then echo cannot mount; fi
[ `+name+` = default ] && dd if=/proc/1/mem bs=1 count=1 2>&1 | grep -qv denied && echo init memory
true`)
			if len(out) != 0 || err != nil {
				t.Errorf("%v\n%s", err, out)
			}
			// a shell that takes over init (syslab has ptrace) must stay under the filter
			b, _ := d.box(name)
			threads, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/status", b.cmd.Process.Pid))
			for _, f := range threads {
				if s, err := os.ReadFile(f); err != nil || !strings.Contains(string(s), "Seccomp:\t2") {
					t.Errorf("%s has no seccomp filter, %v", f, err)
				}
			}
			if len(threads) == 0 {
				t.Error("init has no threads")
			}
		})
	}
}

// TestNativeLeaks creates and destroys $SHELLCAMP_CYCLES sandboxes (20 if
// unset); newNative checks what is left at the end. The sandboxes go in a
// cgroup below the root, like a unit's delegated one.
func TestNativeLeaks(t *testing.T) {
	outer, images, state, exe := newNative(t)
	d, err := New(images, state, exe, outer.parent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(d.parent); err != nil {
			t.Error(err)
		}
	}()
	cycles := 20
	if v := os.Getenv("SHELLCAMP_CYCLES"); v != "" {
		if cycles, err = strconv.Atoi(v); err != nil {
			t.Fatal(err)
		}
	}
	fds := func() int { e, _ := os.ReadDir("/proc/self/fd"); return len(e) }
	ctx := context.Background()
	before := 0
	for i := range cycles {
		if err := d.Create(ctx, sandbox.Spec{ID: "leak", Image: "alpine", Limits: testLimits}); err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		// a daemon in the background must die with its sandbox
		if _, _, err := d.RunScript(ctx, "leak", "sleep 9999 >/dev/null 2>&1 & echo x >/root/x"); err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if err := d.Destroy(ctx, "leak"); err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if i == 0 {
			before = fds() // after the runtime opened its own
		}
	}
	if n := fds(); n > before {
		t.Errorf("%d fds after %d cycles, %d after the first", n, cycles, before)
	}
}

// readUntil reads the terminal until want shows up, or fails after 20s, and
// returns what it read.
func readUntil(t *testing.T, term sandbox.Terminal, want string) string {
	t.Helper()
	f := term.(*terminal)
	f.SetReadDeadline(time.Now().Add(20 * time.Second))
	defer f.SetReadDeadline(time.Time{})
	var out []byte
	buf := make([]byte, 4096)
	for !strings.Contains(string(out), want) {
		n, err := f.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			t.Fatalf("waiting for %q: %v, got %q", want, err, out)
		}
	}
	return string(out)
}

func eventually(f func() bool) bool {
	for range 100 {
		if f() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func TestReadIn(t *testing.T) {
	root := filepath.Join(t.TempDir(), "a", "b", "root") // deep enough for ../../etc to exist on the host side
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "etc/passwd"), []byte("inside\n"), 0o644)
	os.WriteFile(filepath.Join(root, "big"), bytes.Repeat([]byte("x"), maxFileSize+10), 0o644)
	unix.Mkfifo(filepath.Join(root, "fifo"), 0o644)
	unix.Mknod(filepath.Join(root, "sock"), unix.S_IFSOCK|0o644, 0)
	for link, target := range map[string]string{
		"rel":         "../../etc/passwd",
		"abs":         "/etc/passwd",
		"etc/up":      "../../../../../../etc/passwd",
		"etc/hop":     "/abs",
		"loop":        "loop",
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
	for _, p := range []string{"/missing", "/etc/selfdir", "/rel/x", "/loop"} {
		if _, err := readIn(root, p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("readIn(%q) = %v, want not exist", p, err)
		}
	}
	if got, err := readIn(root, "/big"); err != nil || len(got) != maxFileSize {
		t.Errorf("big file: %d bytes, %v; want the cap", len(got), err)
	}
	for _, p := range []string{"/fifo", "/etc", "/sock"} { // exist without text; a fifo must not block
		if got, err := readIn(root, p); err != nil || len(got) != 0 {
			t.Errorf("readIn(%q) = %q, %v; want empty", p, got, err)
		}
	}
}

func TestSeccompFilter(t *testing.T) {
	const (
		allow  = unix.SECCOMP_RET_ALLOW
		kill   = unix.SECCOMP_RET_KILL_PROCESS
		eperm  = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
		enosys = unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
	)
	calls := []struct{ nr, flags, want, lab uint32 }{ // flags is clone's args[0]; want for default, lab for syslab
		{unix.SYS_MOUNT, 0, eperm, allow},
		{unix.SYS_UMOUNT2, 0, eperm, allow},
		{unix.SYS_FSOPEN, 0, eperm, allow},
		{unix.SYS_MOVE_MOUNT, 0, eperm, allow},
		{unix.SYS_MOUNT_SETATTR, 0, eperm, allow},
		{unix.SYS_UNSHARE, 0, eperm, allow},
		{unix.SYS_SETNS, 0, eperm, allow},
		{unix.SYS_PTRACE, 0, eperm, allow},
		{unix.SYS_CLONE, unix.CLONE_NEWUSER, eperm, allow},
		{unix.SYS_CLONE, unix.CLONE_NEWNS | unix.CLONE_VM, eperm, allow},
		{unix.SYS_CLONE, unix.CLONE_VM | unix.CLONE_VFORK | uint32(unix.SIGCHLD), allow, allow},
		{unix.SYS_CLONE, unix.CLONE_THREAD | unix.CLONE_VM | unix.CLONE_SIGHAND, allow, allow},
		{unix.SYS_CLONE3, 0, enosys, enosys},
		{unix.SYS_BPF, 0, eperm, eperm},
		{unix.SYS_PERF_EVENT_OPEN, 0, eperm, eperm},
		{unix.SYS_IO_URING_SETUP, 0, eperm, eperm},
		{unix.SYS_USERFAULTFD, 0, eperm, eperm},
		{unix.SYS_KEYCTL, 0, eperm, eperm},
		{unix.SYS_KEXEC_LOAD, 0, eperm, eperm},
		{unix.SYS_FINIT_MODULE, 0, eperm, eperm},
		{unix.SYS_READ, 0, allow, allow},
		{0xffffffff, 0, allow, allow}, // nr -1, a tracer skipping the syscall
	}
	for _, syslab := range []bool{false, true} {
		raw, err := seccompFilter(syslab)
		if err != nil {
			t.Fatal(err)
		}
		prog, ok := bpf.Disassemble(raw)
		if !ok {
			t.Fatal("filter does not disassemble")
		}
		vm, err := bpf.NewVM(prog)
		if err != nil {
			t.Fatal(err)
		}
		run := func(audit, nr uint32, args ...uint32) uint32 {
			// seccomp_data; the VM loads big-endian where the kernel loads
			// native order, so each word goes big-endian where a
			// little-endian kernel keeps it
			data := make([]byte, 64)
			binary.BigEndian.PutUint32(data[0:], nr)
			binary.BigEndian.PutUint32(data[4:], audit)
			for i, a := range args {
				binary.BigEndian.PutUint32(data[16+8*i:], a)
			}
			ret, err := vm.Run(data)
			if err != nil {
				t.Fatal(err)
			}
			return uint32(ret)
		}
		for _, c := range calls {
			want := c.want
			if syslab {
				want = c.lab
			}
			if got := run(auditArch, c.nr, c.flags); got != want {
				t.Errorf("syslab=%v nr %d(%#x) = %#x, want %#x", syslab, c.nr, c.flags, got, want)
			}
		}
		for _, c := range []struct{ nr, a0, a1, a2, want uint32 }{
			{unix.SYS_SOCKET, unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_NETFILTER, eperm},
			{unix.SYS_SOCKET, unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_ROUTE, allow},  // ip link, ip route
			{unix.SYS_SOCKET, unix.AF_INET, unix.SOCK_RAW, unix.NETLINK_NETFILTER, allow}, // ping's raw socket, protocol 12 is PUP
			{unix.SYS_SOCKET, unix.AF_VSOCK, unix.SOCK_STREAM, 0, eperm},
			{unix.SYS_SOCKET, unix.AF_ALG, unix.SOCK_SEQPACKET, 0, eperm},
		} {
			if got := run(auditArch, c.nr, c.a0, c.a1, c.a2); got != c.want {
				t.Errorf("syslab=%v nr %d(%d, %d, %d) = %#x, want %#x", syslab, c.nr, c.a0, c.a1, c.a2, got, c.want)
			}
		}
		if got := run(unix.AUDIT_ARCH_I386, unix.SYS_READ, 0); got != kill {
			t.Errorf("i386 read = %#x, want kill", got)
		}
		if got := run(auditArch, unix.SYS_READ|0x40000000, 0); runtime.GOARCH == "amd64" && got != kill {
			t.Errorf("x32 read = %#x, want kill", got)
		}
	}
}
