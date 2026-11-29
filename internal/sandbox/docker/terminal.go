package docker

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

func (d *Driver) Spawn(ctx context.Context, id string, cols, rows uint32) (sandbox.Terminal, error) {
	h, execID, err := d.exec(ctx, id, client.ConsoleSize{Height: uint(rows), Width: uint(cols)},
		"/bin/sh", "-c", "command -v bash >/dev/null && exec bash -l || exec sh -l")
	if err != nil {
		return nil, err
	}

	oom, _ := d.oomKills(ctx, id)
	return &terminal{Conn: h.Conn, r: h.Reader, d: d, id: id, execID: execID, oomBefore: oom}, nil
}

// exec starts cmd on a TTY, which also avoids stdout/stderr multiplexing.
func (d *Driver) exec(ctx context.Context, id string, size client.ConsoleSize, cmd ...string) (client.HijackedResponse, string, error) {
	ex, err := d.c.ExecCreate(ctx, name(id), client.ExecCreateOptions{
		TTY: true, AttachStdin: true, AttachStdout: true, AttachStderr: true,
		ConsoleSize: size,
		Env:         []string{"TERM=xterm-256color"},
		Cmd:         cmd,
	})
	if err != nil {
		return client.HijackedResponse{}, "", notFound(err)
	}
	at, err := d.c.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{TTY: true, ConsoleSize: size})
	if err != nil {
		return client.HijackedResponse{}, "", err
	}
	return at.HijackedResponse, ex.ID, nil
}

// exitCode polls briefly: the stream can close before docker records the exit.
func (d *Driver) exitCode(ctx context.Context, execID string) (int, error) {
	for range 20 {
		ex, err := d.c.ExecInspect(ctx, execID, client.ExecInspectOptions{})
		if err != nil || !ex.Running {
			return ex.ExitCode, err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return 0, errors.New("exec still running")
}

type terminal struct {
	net.Conn                 // write = keystrokes, close ends the exec stream
	r          *bufio.Reader // may already hold bytes past the HTTP headers
	d          *Driver
	id, execID string
	oomBefore  uint64 // oom_kill count at spawn, so older OOMs do not count
}

func (t *terminal) Read(p []byte) (int, error) { return t.r.Read(p) }

func (t *terminal) Resize(cols, rows uint32) error {
	_, err := t.d.c.ExecResize(context.Background(), t.execID, client.ExecResizeOptions{Width: uint(cols), Height: uint(rows)})
	return err
}

func (t *terminal) Wait(ctx context.Context) (int, bool, error) {
	code, err := t.d.exitCode(ctx, t.execID)
	if err != nil {
		return 0, false, err
	}
	if code != 137 { // 128 + SIGKILL, what the OOM killer sends
		return code, false, nil
	}
	// docker's OOMKilled flag is set late and never cleared, the cgroup counter is exact
	n, err := t.d.oomKills(ctx, t.id)
	return code, err != nil || n > t.oomBefore, nil
}

// oomKills reads oom_kill from the container's cgroup v2 memory.events.
func (d *Driver) oomKills(ctx context.Context, id string) (uint64, error) {
	_, out, err := d.RunScript(ctx, id, "cat /sys/fs/cgroup/memory.events")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "oom_kill" {
			return strconv.ParseUint(f[1], 10, 64)
		}
	}
	return 0, errors.New("no oom_kill in memory.events")
}
