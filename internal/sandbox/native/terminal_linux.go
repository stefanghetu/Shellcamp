package native

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

var errInitGone = errors.New("native: sandbox init exited")

// box is one running sandbox, seen through its init.
type box struct {
	cmd     *exec.Cmd
	cg      string        // cgroup dir
	ctl     *net.UnixConn // SOCK_SEQPACKET, one message per read
	spawnMu sync.Mutex    // one request in flight, so replies match
	replies chan reply
	dead    chan struct{}        // closed when the agent connection ends
	shells  map[uint32]*terminal // by pid inside, only read touches it
}

type reply struct {
	t   *terminal
	err error
}

// read dispatches agent messages: "ready", "pty <pid>" with the PTY master
// fd, "exit <pid> <code>", "err <text>".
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
		if v, ok := fields(msg, "pty", 1); ok && fd >= 0 {
			unix.SetNonblock(fd, true) // so Close unblocks a pending Read
			r.t = &terminal{File: os.NewFile(uintptr(fd), "pty"), done: make(chan struct{})}
			b.shells[v[0]] = r.t
			fd = -1
		} else if string(msg) != "ready" {
			r.err = fmt.Errorf("native: init: %q", msg)
		}
		closeFD(fd)
		select {
		case b.replies <- r:
		default: // nobody asked
			if r.t != nil {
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

func (d *Driver) Spawn(ctx context.Context, id string, cols, rows uint32) (sandbox.Terminal, error) {
	b, err := d.box(id)
	if err != nil {
		return nil, err
	}
	b.spawnMu.Lock()
	defer b.spawnMu.Unlock()
	ooms, err := oomKills(b.cg)
	if err != nil {
		return nil, err
	}
	if _, err := b.ctl.Write(fmt.Appendf(nil, "spawn %d %d", cols, rows)); err != nil {
		return nil, err
	}
	t, err := b.await(ctx)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errors.New("native: init sent no terminal")
	}
	t.cg, t.oomBefore = b.cg, ooms
	return t, nil
}

// terminal is the PTY master; the shell's exit comes from init.
type terminal struct {
	*os.File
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
