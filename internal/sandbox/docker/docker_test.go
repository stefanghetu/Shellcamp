package docker

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

// start creates a sandbox for the test and removes it after. Skips without docker.
// The tests need the alpine image.
func start(t *testing.T, profile sandbox.Profile, memMB uint32, network string) (*Driver, context.Context, string) {
	d, err := New(network)
	if err != nil {
		t.Skip("docker client:", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	if _, err := d.c.Ping(ctx, client.PingOptions{}); err != nil {
		t.Skip("docker not running:", err)
	}
	id := "test-" + strings.ReplaceAll(strings.ToLower(t.Name()), "/", "-")
	d.Destroy(ctx, id)
	spec := sandbox.Spec{ID: id, Image: "alpine", Profile: profile, Limits: sandbox.Limits{MemoryMB: memMB, CPUMillis: 500, Pids: 64}}
	if err := d.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Destroy(context.Background(), id) })
	return d, ctx, id
}

// TestDriver walks every Driver method once.
func TestDriver(t *testing.T) {
	d, ctx, id := start(t, sandbox.ProfileDefault, 128, "none")

	if err := d.Create(ctx, sandbox.Spec{ID: id, Image: "alpine", Limits: sandbox.Limits{MemoryMB: 128, CPUMillis: 500, Pids: 64}}); err != nil {
		t.Fatal("repeated Create:", err)
	}
	if err := d.Create(ctx, sandbox.Spec{ID: id + "-nolimits", Image: "alpine"}); err == nil {
		d.Destroy(ctx, id+"-nolimits")
		t.Fatal("Create without limits succeeded")
	}
	if procs, err := d.Processes(ctx, id); err != nil || len(procs) != 0 {
		t.Fatalf("fresh sandbox Processes = %v, %v; want none", procs, err)
	}

	ids, err := d.List(ctx)
	if err != nil || !slices.Contains(ids, id) {
		t.Fatalf("List = %v, %v", ids, err)
	}

	if _, out, err := d.RunScript(ctx, id, "pwd"); err != nil || strings.TrimSpace(string(out)) != "/root" {
		t.Fatalf("starts in %q, %v, want /root", out, err)
	}
	code, _, err := d.RunScript(ctx, id, "echo hi > /tmp/x && ln -s /tmp/x /tmp/link && (setsid nc -lk -p 8080 -e true </dev/null >/dev/null 2>&1 &) && sleep 0.3")
	if err != nil || code != 0 {
		t.Fatalf("RunScript = %d, %v", code, err)
	}
	if data, err := d.ReadFile(ctx, id, "/tmp/link"); err != nil || string(data) != "hi\n" {
		t.Fatalf("ReadFile via symlink = %q, %v", data, err)
	}
	if _, err := d.ReadFile(ctx, id, "/nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadFile missing = %v", err)
	}
	if ports, err := d.ListeningPorts(ctx, id); err != nil || !slices.Contains(ports, 8080) {
		t.Fatalf("ListeningPorts = %v, %v", ports, err)
	}
	procs, err := d.Processes(ctx, id)
	if err != nil || !slices.ContainsFunc(procs, func(p sandbox.Process) bool { return strings.Contains(p.Cmdline, "nc -lk") }) {
		t.Fatalf("Processes = %v, %v", procs, err)
	}
	if _, err := d.Stats(ctx, id); err != nil {
		t.Fatal("Stats:", err)
	}

	term, err := d.Spawn(ctx, id, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	term.Write([]byte("echo out-$((6*7)); exit 3\n"))
	out, _ := io.ReadAll(term)
	if !strings.Contains(string(out), "out-42") {
		t.Fatalf("terminal output %q", out)
	}
	if code, oom, err := term.Wait(ctx); err != nil || code != 3 || oom {
		t.Fatalf("Wait = %d, %v, %v", code, oom, err)
	}

	if err := d.Destroy(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := d.Destroy(ctx, id); err != nil {
		t.Fatal("second Destroy:", err)
	}
	if _, err := d.ReadFile(ctx, id, "/etc/passwd"); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("ReadFile after Destroy = %v", err)
	}
	if _, err := d.Stats(ctx, id); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("Stats after Destroy = %v", err)
	}
}

// TestDriverEdges covers a script with large output and how OOM is reported.
func TestDriverEdges(t *testing.T) {
	d, ctx, id := start(t, sandbox.ProfileDefault, 64, "none")

	// output past maxOutput must not change the exit code
	if code, _, err := d.RunScript(ctx, id, "head -c 200000 /dev/zero | tr '\\0' a; exit 0"); err != nil || code != 0 {
		t.Errorf("big output: code=%d err=%v, want 0", code, err)
	}

	// a script past its timeout must not keep running
	tctx, tcancel := context.WithTimeout(ctx, 500*time.Millisecond)
	d.RunScript(tctx, id, "while :; do :; done")
	tcancel()
	for i := 0; ; i++ { // docker and the kernel act a moment late
		procs, err := d.Processes(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(procs, func(p sandbox.Process) bool { return strings.HasPrefix(p.Cmdline, "/bin/sh -c while") }) {
			break
		}
		if i == 30 {
			t.Error("script still running 3 s after its timeout")
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// the OOM killer takes the shell: reason must be OOM
	term, err := d.Spawn(ctx, id, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	term.Write([]byte("exec tail /dev/zero > /dev/null\n")) // the shell becomes the hog
	io.Copy(io.Discard, term)
	if code, oom, err := term.Wait(ctx); err != nil || code != 137 || !oom {
		t.Errorf("Wait after OOM = %d, oom=%v, %v; want 137, true", code, oom, err)
	}

	// an older OOM must not mark a later kill -9 as OOM
	term, err = d.Spawn(ctx, id, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	term.Write([]byte("kill -9 $$\n"))
	io.Copy(io.Discard, term)
	if code, oom, err := term.Wait(ctx); err != nil || code != 137 || oom {
		t.Errorf("Wait after kill -9 = %d, oom=%v, %v; want 137, false", code, oom, err)
	}
}

// TestSyslab checks the profile adds SYS_PTRACE, never SYS_ADMIN, and turns seccomp off.
func TestSyslab(t *testing.T) {
	d, ctx, id := start(t, sandbox.ProfileSyslab, 64, "none")

	_, out, err := d.RunScript(ctx, id, "grep -E 'CapEff|Seccomp:' /proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	var capEff uint64
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "CapEff:" {
			capEff, _ = strconv.ParseUint(f[1], 16, 64)
		}
	}
	const netAdmin, sysPtrace, sysAdmin = 1 << 12, 1 << 19, 1 << 21 // bits from linux/capability.h
	if capEff&netAdmin == 0 || capEff&sysPtrace == 0 || capEff&sysAdmin != 0 || !strings.Contains(string(out), "Seccomp:\t0") {
		t.Fatalf("syslab caps/seccomp wrong:\n%s", out)
	}
	// what a network lab does: its own links and routes
	if code, out, err := d.RunScript(ctx, id, "ip link add v0 type veth peer name v1 && ip addr add 10.9.0.1/24 dev v0 && ip link set v0 up"); err != nil || code != 0 {
		t.Fatalf("syslab network admin: %d %v %s", code, err, out)
	}
}

// TCP, not ping: hosted CI runners drop ICMP.
func TestNetwork(t *testing.T) {
	for network, want := range map[string]int{"none": 1, "bridge": 0} {
		t.Run(network, func(t *testing.T) {
			d, ctx, id := start(t, sandbox.ProfileDefault, 64, network)
			code, out, err := d.RunScript(ctx, id, "nc -z -w 5 1.1.1.1 80")
			if err != nil || (code == 0) != (want == 0) {
				t.Fatalf("%s: code %d, %v, %s", network, code, err, out)
			}
		})
	}
}
