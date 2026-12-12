package native

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

const maxFileSize = 1 << 20 // ReadFile cap

// Every check reads the sandbox from outside: nothing here runs inside it.

func (d *Driver) box(id string) (*box, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if b := d.boxes[id]; b != nil {
		return b, nil
	}
	return nil, sandbox.ErrNotFound
}

func (d *Driver) Stats(ctx context.Context, id string) (sandbox.Stats, error) {
	if _, err := d.box(id); err != nil {
		return sandbox.Stats{}, err
	}
	return cgroupStats(d.cgroup(id))
}

func (d *Driver) ReadFile(ctx context.Context, id, path string) ([]byte, error) {
	if _, err := d.box(id); err != nil {
		return nil, err
	}
	return readIn(filepath.Join(d.state, id, "root"), path)
}

// readIn reads path as if root were /: symlinks and .. cannot leave root.
// Mounts made inside the sandbox (proc, dev) are not seen, only its overlay.
func readIn(root, path string) ([]byte, error) {
	dir, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dir)
	fd, err := unix.Openat2(dir, path, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK, // a fifo must not block the daemon
		Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err} // ENOENT matches fs.ErrNotExist
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	return io.ReadAll(io.LimitReader(f, maxFileSize))
}

func (d *Driver) Processes(ctx context.Context, id string) ([]sandbox.Process, error) {
	b, err := d.box(id)
	if err != nil {
		return nil, err
	}
	return processes(d.cgroup(id), "/proc", b.cmd.Process.Pid)
}

// processes lists cg's processes with host pids, without init: checks must
// not see the agent, like the docker driver hides its keep-alive.
func processes(cg, proc string, init int) ([]sandbox.Process, error) {
	data, err := os.ReadFile(filepath.Join(cg, "cgroup.procs"))
	if err != nil {
		return nil, err
	}
	var out []sandbox.Process
	for _, s := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(s)
		if err != nil || pid == init {
			continue
		}
		cmd, err := os.ReadFile(filepath.Join(proc, s, "cmdline"))
		if err != nil || len(cmd) == 0 {
			continue // exited meanwhile, or a zombie
		}
		out = append(out, sandbox.Process{PID: pid, Cmdline: strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))})
	}
	return out, nil
}

func (d *Driver) ListeningPorts(ctx context.Context, id string) ([]uint16, error) {
	b, err := d.box(id)
	if err != nil {
		return nil, err
	}
	return listening("/proc", b.cmd.Process.Pid)
}

// listening reads the sockets of pid's network namespace.
func listening(proc string, pid int) ([]uint16, error) {
	var data []byte
	for _, f := range []string{"tcp", "tcp6"} {
		b, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "net", f))
		if err != nil && !(f == "tcp6" && errors.Is(err, fs.ErrNotExist)) { // no tcp6 without ipv6
			return nil, err
		}
		data = append(data, b...)
	}
	return sandbox.ParseListeningPorts(data), nil
}

// shortcut: no RunScript, it needs a run command in the init agent; script checks fail on native until then.
func (d *Driver) RunScript(ctx context.Context, id, source string) (int, []byte, error) {
	return 0, nil, errNotImplemented
}
