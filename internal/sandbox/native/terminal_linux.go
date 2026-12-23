//go:build amd64 || arm64

package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

var errInitGone = errors.New("native: sandbox init exited")

const (
	// replyTimeout bounds how long init may take to answer a request; past it
	// the agent is stuck and the sandbox is killed.
	replyTimeout = 10 * time.Second
	maxOutput    = 64 << 10 // RunScript output cap, same as docker
)

// box is one running sandbox, seen through its init.
type box struct {
	cmd     *exec.Cmd
	cg      string        // cgroup dir
	ctl     *net.UnixConn // SOCK_SEQPACKET, one message per read
	spawnMu sync.Mutex    // one request in flight, so replies match
	replies chan reply
	dead    chan struct{}        // closed when the agent connection ends
	shells  map[uint32]*terminal // by pid inside, only read touches it

	starting chan struct{} // set only on Create's placeholder, closed once it is replaced or gone
}

type reply struct {
	t   *terminal
	err error
}

func newBox(ctl *net.UnixConn) *box {
	return &box{ctl: ctl, replies: make(chan reply, 1), dead: make(chan struct{}), shells: map[uint32]*terminal{}}
}

func oomKills(cg string) (uint64, error) {
	return cgValue(filepath.Join(cg, "memory.events"), "oom_kill")
}

// read dispatches agent messages: "ready", "pty <pid>" with the PTY master
// fd, "out <pid>" with a script's output pipe, "exit <pid> <code>", "err <text>".
func (b *box) read() {
	defer func() {
		for _, t := range b.shells {
			t.err = errInitGone
			close(t.done)
		}
		close(b.dead)
	}()
	buf := make([]byte, maxMsg)
	oob := make([]byte, unix.CmsgSpace(4))
	for {
		n, oobn, flags, _, err := b.ctl.ReadMsgUnix(buf, oob)
		fd := takeFD(oob[:oobn])
		if err != nil || n == 0 || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 {
			closeFD(fd)
			return // init died, or sent junk: stop listening to it
		}
		msg := buf[:n]
		if v, ok := fields(msg, "exit", 2); ok {
			if t := b.shells[v[0]]; t != nil {
				delete(b.shells, v[0])
				t.code = int(v[1])
				close(t.done)
			}
			closeFD(fd)
			continue
		}
		var r reply
		v, ok := fields(msg, "pty", 1)
		kind := uint32(unix.S_IFCHR)
		if !ok {
			v, ok = fields(msg, "out", 1)
			kind = unix.S_IFIFO
		}
		var st unix.Stat_t // init is untrusted: only a PTY or a pipe may become a terminal
		if ok && fd >= 0 && unix.Fstat(fd, &st) == nil && st.Mode&unix.S_IFMT == kind {
			unix.SetNonblock(fd, true) // so Close unblocks a pending Read
			r.t = &terminal{File: os.NewFile(uintptr(fd), "pty"), pid: v[0], done: make(chan struct{})}
			b.shells[v[0]] = r.t
			fd = -1
		} else if string(msg) != "ready" {
			r.err = fmt.Errorf("native: init: %q", msg)
		}
		closeFD(fd)
		select {
		case b.replies <- r:
		default: // nobody asked
			if r.t != nil { // forgotten too, or a rogue init fills the daemon's memory
				delete(b.shells, r.t.pid)
				r.t.Close()
			}
		}
	}
}

// takeFD returns the first fd passed with a message and closes any others.
func takeFD(oob []byte) int {
	fd := -1
	msgs, _ := unix.ParseSocketControlMessage(oob)
	for _, m := range msgs {
		fds, _ := unix.ParseUnixRights(&m)
		for _, f := range fds {
			if fd < 0 {
				fd = f
			} else {
				unix.Close(f)
			}
		}
	}
	return fd
}

func closeFD(fd int) {
	if fd >= 0 {
		unix.Close(fd)
	}
}

func (b *box) await(ctx context.Context) (*terminal, error) {
	select {
	case r := <-b.replies:
		return r.t, r.err
	case <-b.dead:
		return nil, errInitGone
	case <-ctx.Done():
		b.cmd.Process.Kill() // a stuck agent is a broken sandbox, and a late reply must not reach the next caller
		return nil, ctx.Err()
	}
}

// kill ends the sandbox: PID 1 gone takes every process in the pid namespace.
func (b *box) kill() {
	b.cmd.Process.Kill()
	b.cmd.Wait()
	b.ctl.Close()
}

// request sends msg, with oob fds, to init and waits for the process it starts.
func (b *box) request(ctx context.Context, msg, oob []byte) (*terminal, error) {
	b.spawnMu.Lock()
	defer b.spawnMu.Unlock()
	if _, _, err := b.ctl.WriteMsgUnix(msg, oob, nil); err != nil {
		return nil, err
	}
	// The caller's ctx must not kill init, only a stuck agent does: wait for
	// the reply even past it, or it would reach the next request.
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replyTimeout)
	defer cancel()
	t, err := b.await(actx)
	if err == nil && t == nil {
		err = errors.New("native: init sent no process")
	}
	if err == nil && ctx.Err() != nil {
		b.stop(t)
		t.Close()
		return nil, ctx.Err()
	}
	return t, err
}

// stop kills t's process group, unless t has exited: its pgid may be reused by then.
func (b *box) stop(t *terminal) bool {
	select {
	case <-t.done:
		return false
	default:
		// shortcut: kills the process group, a child that calls setsid escapes; give scripts their own cgroup if that matters.
		b.ctl.Write(fmt.Appendf(nil, "kill %d", t.pid)) // init never replies to kill, so no request lock
		return true
	}
}

func (d *Driver) Spawn(ctx context.Context, id string, cols, rows uint32) (sandbox.Terminal, error) {
	b, err := d.box(id)
	if err != nil {
		return nil, err
	}
	ooms, err := oomKills(b.cg)
	if err != nil {
		return nil, err
	}
	t, err := b.request(ctx, fmt.Appendf(nil, "spawn %d %d", cols, rows), nil)
	if err != nil {
		return nil, err
	}
	t.cg, t.oomBefore = b.cg, ooms
	return t, nil
}

// RunScript has init run /bin/sh -c source, confined like a shell. The
// source goes by memfd: it does not fit an agent message.
func (d *Driver) RunScript(ctx context.Context, id, source string) (int, []byte, error) {
	b, err := d.box(id)
	if err != nil {
		return 0, nil, err
	}
	fd, err := unix.MemfdCreate("script", unix.MFD_CLOEXEC)
	if err != nil {
		return 0, nil, err
	}
	src := os.NewFile(uintptr(fd), "script")
	defer src.Close()
	if _, err := src.WriteString(source); err != nil {
		return 0, nil, err
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil { // init reads through the same offset
		return 0, nil, err
	}
	t, err := b.request(ctx, []byte("run"), unix.UnixRights(fd))
	if err != nil {
		return 0, nil, err
	}
	defer t.Close()
	if err := t.SetReadDeadline(time.Time{}); err != nil { // no deadline support means a read the ctx cannot end
		b.stop(t)
		return 0, nil, err
	}
	stopRead := context.AfterFunc(ctx, func() { t.SetReadDeadline(time.Now()) })
	defer stopRead()
	// shortcut: reads until every writer is gone, so a background job holding stdout runs the script into its timeout, as on docker.
	var buf bytes.Buffer
	_, err = io.Copy(&buf, io.LimitReader(t, maxOutput))
	if err == nil {
		_, err = io.Copy(io.Discard, t) // drain past the cap, or the script blocks on a full pipe
	}
	read := err == nil
	code := 0
	if read {
		code, _, err = t.Wait(ctx)
	}
	if ctx.Err() != nil {
		if !b.stop(t) && read {
			return t.code, buf.Bytes(), t.err // it ended in time, only Wait lost the race
		}
		return 0, buf.Bytes(), ctx.Err()
	}
	return code, buf.Bytes(), err
}

// terminal is the PTY master; the shell's exit comes from init.
type terminal struct {
	*os.File
	pid       uint32 // inside the sandbox
	done      chan struct{}
	code      int
	err       error
	cg        string
	oomBefore uint64 // oom_kill count at spawn, so older OOMs do not count
}

func (t *terminal) Resize(cols, rows uint32) error {
	rc, err := t.SyscallConn() // not Fd(): it would make the file blocking
	if err != nil {
		return err
	}
	cerr := rc.Control(func(fd uintptr) {
		err = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)})
	})
	return errors.Join(cerr, err)
}

func (t *terminal) Wait(ctx context.Context) (int, bool, error) {
	select {
	case <-t.done:
		if t.cg != "" {
			// memory.oom.group takes init too, so its exit report for the shell may never come
			if n, err := oomKills(t.cg); err == nil && n > t.oomBefore {
				return 137, true, nil
			}
		}
		return t.code, false, t.err
	case <-ctx.Done():
		return 0, false, ctx.Err()
	}
}
