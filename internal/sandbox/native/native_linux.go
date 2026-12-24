//go:build amd64 || arm64

// package native is the custom runtime: namespaces and an overlay root,
// with shellcamp-init as PID 1 and agent inside each sandbox.
package native

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

const (
	hostID         = 100000 // root inside every sandbox, like docker userns-remap
	idCount        = 65536
	defaultTmpfsMB = 256
	maxMsg         = 128     // agent messages are untrusted, a longer one ends the connection
	maxFileSize    = 1 << 20 // ReadFile cap
	maxCmdline     = 4 << 10 // per process: argv can be megabytes, shared by every fork
	controllers    = "+cpu +memory +pids"
)

var (
	idMap     = []syscall.SysProcIDMap{{ContainerID: 0, HostID: hostID, Size: idCount}}
	validName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`) // ids and images become paths
)

type Driver struct {
	images, state, init string
	parent              string // this driver's cgroup v2 dir, sandboxes go in s-<id>
	mu                  sync.Mutex
	boxes               map[string]*box
}

// New takes the image root, a directory for per-sandbox mounts, the
// shellcamp-init binary and the cgroup v2 dir its own cgroup goes in, which
// must hold no processes unless it is the root.
func New(images, state, init, cgroup string) (*Driver, error) {
	if os.Geteuid() != 0 {
		return nil, errors.New("native driver needs root")
	}
	if _, err := os.Stat(init); err != nil {
		return nil, err
	}
	// init runs as the sandbox's root (host 100000, see Credential in start)
	// and chdirs into its root by path after the clone: group 100000 passes
	if err := os.MkdirAll(state, 0o710); err != nil {
		return nil, err
	}
	if err := os.Chown(state, 0, hostID); err != nil {
		return nil, err
	}
	if err := os.Chmod(state, 0o710); err != nil {
		return nil, err
	}
	// one cgroup per state dir: New destroys what it finds there, so another
	// driver (a second daemon, the root test) must never share it.
	// shortcut: two state dirs with the same base name share it, pass the cgroup in if that ever happens.
	name := "shellcamp-" + strings.TrimPrefix(filepath.Base(state), "shellcamp-")
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("native: state dir %s does not make a cgroup name", state)
	}
	d := &Driver{images: images, state: state, init: init, parent: filepath.Join(cgroup, name), boxes: map[string]*box{}}
	if err := os.MkdirAll(d.parent, 0o755); err != nil {
		return nil, err
	}
	// controllers down to the driver's cgroup; the daemon must not live in
	// a cgroup that enables them (no internal processes), see README
	for _, p := range []string{filepath.Dir(d.parent), d.parent} {
		if err := os.WriteFile(filepath.Join(p, "cgroup.subtree_control"), []byte(controllers), 0o644); err != nil {
			return nil, err
		}
	}
	// a crashed run's sandboxes, so List starts clean
	var ids []string
	for _, dir := range []string{d.state, d.parent} {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			id, ok := e.Name(), true
			if dir != d.state {
				id, ok = strings.CutPrefix(id, "s-")
			}
			if ok && e.IsDir() && validName.MatchString(id) && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, id := range ids {
		if err := d.teardown(ctx, id, nil); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (d *Driver) Create(ctx context.Context, s sandbox.Spec) error {
	if !validName.MatchString(s.ID) {
		return errors.New("native: bad id or image name")
	}
	if s.Limits.MemoryMB == 0 || s.Limits.CPUMillis == 0 || s.Limits.Pids == 0 {
		return errors.New("sandbox: memory, cpu and pids limits must be set") // same rule as docker
	}
	d.mu.Lock()
	if b, err := d.settle(ctx, s.ID); err != nil || b != nil {
		d.mu.Unlock()
		return err
	}
	// a placeholder, so the slow start does not hold d.mu and List shows the id
	p := &box{starting: make(chan struct{})}
	d.boxes[s.ID] = p
	d.mu.Unlock()
	b, err := d.create(ctx, s)
	d.mu.Lock()
	if err == nil {
		d.boxes[s.ID] = b
	} else {
		delete(d.boxes, s.ID)
	}
	d.mu.Unlock()
	close(p.starting)
	return err
}

// settle waits out a Create in flight for id and returns its box, nil if
// none. d.mu is held, and released while waiting.
func (d *Driver) settle(ctx context.Context, id string) (*box, error) {
	for {
		b := d.boxes[id]
		if b == nil || b.starting == nil {
			return b, nil
		}
		d.mu.Unlock()
		select {
		case <-b.starting:
		case <-ctx.Done():
		}
		d.mu.Lock()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
}

// rootfs finds <images>/<name>/<version>/rootfs of name:version, "latest" without a version.
func (d *Driver) rootfs(image string) (string, error) {
	name, version, ok := strings.Cut(image, ":")
	if !ok {
		version = "latest"
	}
	if !validName.MatchString(name) || !validName.MatchString(version) {
		return "", fmt.Errorf("native: invalid image %q", image)
	}
	dir := filepath.Join(d.images, name, version, "rootfs")
	fi, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: image %s", sandbox.ErrNotFound, image)
	}
	if err != nil {
		return "", err
	}
	if st, _ := fi.Sys().(*syscall.Stat_t); !fi.IsDir() || st == nil || st.Uid != hostID {
		return "", fmt.Errorf("native: %s must be a directory owned by uid %d, see README", dir, hostID)
	}
	return dir, nil
}

func (d *Driver) create(ctx context.Context, s sandbox.Spec) (*box, error) {
	var lower []string
	for _, image := range append([]string{s.Image}, s.Base...) {
		dir, err := d.rootfs(image)
		if err != nil {
			return nil, err
		}
		lower = append(lower, dir)
	}
	if err := d.teardown(ctx, s.ID, nil); err != nil { // leftovers of a failed Create
		return nil, err
	}
	b, err := d.start(ctx, strings.Join(lower, ":"), s)
	if err != nil {
		return nil, errors.Join(err, d.teardown(context.WithoutCancel(ctx), s.ID, nil))
	}
	return b, nil
}

// start makes the cgroup, mounts the overlay root and clones shellcamp-init
// into new namespaces inside that cgroup.
func (d *Driver) start(ctx context.Context, lower string, s sandbox.Spec) (*box, error) {
	cgPath := d.cgroup(s.ID)
	if err := os.Mkdir(cgPath, 0o755); err != nil {
		return nil, err
	}
	for _, kv := range [][2]string{
		{"memory.max", strconv.FormatUint(uint64(s.Limits.MemoryMB)<<20, 10)},
		{"memory.swap.max", "0"},
		{"memory.oom.group", "1"}, // an OOM ends the whole sandbox, not a random process in it
		{"pids.max", strconv.FormatUint(uint64(s.Limits.Pids), 10)},
		{"cpu.max", fmt.Sprintf("%d 100000", max(uint64(s.Limits.CPUMillis)*100, 1000))}, // the kernel rejects a quota under 1 ms
	} {
		p := filepath.Join(cgPath, kv[0])
		if kv[0] == "memory.swap.max" {
			// missing without swap accounting; stat because an O_CREAT write there fails with EACCES, not ENOENT.
			// shortcut: with swap but swapaccount=0 a sandbox can swap past memory.max, refuse to start then if it matters.
			if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		if err := os.WriteFile(p, []byte(kv[1]), 0o644); err != nil {
			return nil, err
		}
	}
	cg, err := os.Open(cgPath)
	if err != nil {
		return nil, err
	}
	defer cg.Close()

	dir := filepath.Join(d.state, s.ID)
	tmpfsMB := s.Limits.TmpfsMB
	if tmpfsMB == 0 {
		tmpfsMB = defaultTmpfsMB
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := unix.Mount("tmpfs", dir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, fmt.Sprintf("size=%dm,mode=0710,gid=%d", tmpfsMB, hostID)); err != nil {
		return nil, fmt.Errorf("mount tmpfs: %w", err)
	}
	upper, work, root := filepath.Join(dir, "upper"), filepath.Join(dir, "work"), filepath.Join(dir, "root")
	for _, p := range []string{upper, work, root} {
		if err := os.Mkdir(p, 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.Chown(upper, hostID, hostID); err != nil { // the overlay root takes its owner from upper
		return nil, err
	}
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", lower, upper, work)
	if err := unix.Mount("overlay", root, "overlay", unix.MS_NODEV, opts); err != nil {
		return nil, fmt.Errorf("mount overlay: %w", err)
	}

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	ours, theirs := os.NewFile(uintptr(fds[0]), "ctl"), os.NewFile(uintptr(fds[1]), "ctl")
	defer theirs.Close()
	c, err := net.FileConn(ours)
	ours.Close()
	if err != nil {
		return nil, err
	}
	b := newBox(c.(*net.UnixConn))
	b.cg = cgPath
	bin, err := os.Open(d.init)
	if err != nil {
		b.ctl.Close()
		return nil, err
	}
	defer bin.Close()

	// init gets fd 3 = control socket, 4 = its binary. The binary goes by fd
	// because the sandbox's root may not traverse its host path. The root goes
	// by path: an fd opened before the clone points into the old mount namespace.
	var args []string
	if s.Profile == sandbox.ProfileSyslab {
		args = []string{"syslab"}
	}
	b.cmd = exec.Command("/proc/self/fd/4", args...)
	b.cmd.Dir = root
	b.cmd.ExtraFiles = []*os.File{theirs, bin}
	b.cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNS | unix.CLONE_NEWNET |
			unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWCGROUP,
		UidMappings:                idMap,
		GidMappings:                idMap,
		GidMappingsEnableSetgroups: true, // root writes the map, so su and friends can work inside
		// host root is unmapped inside, and exec drops an unmapped uid's caps; uid 0 inside keeps them
		Credential:  &syscall.Credential{Uid: 0, Gid: 0},
		Pdeathsig:   syscall.SIGKILL,
		UseCgroupFD: true, // born inside its limits, no window before they apply
		CgroupFD:    int(cg.Fd()),
	}
	if err := b.cmd.Start(); err != nil {
		b.ctl.Close()
		return nil, err
	}
	go b.read()
	if _, err := b.await(ctx); err != nil { // "ready" once init has pivoted
		b.kill()
		return nil, err
	}
	return b, nil
}

func (d *Driver) Destroy(ctx context.Context, id string) error {
	if !validName.MatchString(id) {
		return nil // never created
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	b, err := d.settle(ctx, id) // a starting box is torn down once it is up
	if err != nil {
		return err // still listed, so a later Destroy retries
	}
	delete(d.boxes, id)
	// a cancelled caller must not leave the mounts and cgroup of a box List no longer shows
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second) // short: d.mu is held
	defer cancel()
	err = d.teardown(ctx, id, b)
	if err != nil && b != nil {
		d.boxes[id] = b // so List keeps it and a later Destroy retries
	}
	return err
}

// teardown kills the cgroup, waits for it to empty, undoes start's mounts,
// then removes the cgroup. b is nil for leftovers; missing parts are fine.
func (d *Driver) teardown(ctx context.Context, id string, b *box) error {
	cg := d.cgroup(id)
	err := os.WriteFile(filepath.Join(cg, "cgroup.kill"), []byte("1"), 0o644)
	for err == nil {
		var n uint64
		if n, err = cgValue(filepath.Join(cg, "cgroup.events"), "populated"); err != nil || n == 0 {
			break
		}
		// shortcut: polls cgroup.events, switch to inotify on it if teardown latency matters.
		select {
		case <-ctx.Done():
			err = fmt.Errorf("cgroup %s still populated: %w", cg, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = nil // no cgroup, nothing to kill
	}
	if b != nil {
		b.kill() // reaps init
	}
	if err != nil {
		return err
	}
	dir := filepath.Join(d.state, id)
	for _, p := range []string{filepath.Join(dir, "root"), dir} {
		if err := unix.Unmount(p, unix.MNT_DETACH); err != nil && err != unix.EINVAL && err != unix.ENOENT {
			return fmt.Errorf("unmount %s: %w", p, err)
		}
	}
	for _, p := range []string{dir, cg} { // not RemoveAll: never recurse into a mount
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (d *Driver) List(ctx context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Collect(maps.Keys(d.boxes)), nil
}

func (d *Driver) cgroup(id string) string {
	return filepath.Join(d.parent, "s-"+id)
}

func (d *Driver) box(id string) (*box, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if b := d.boxes[id]; b != nil && b.starting == nil {
		return b, nil
	}
	return nil, sandbox.ErrNotFound
}

// Every check but RunScript reads the sandbox from outside: nothing here runs inside it.

func (d *Driver) Stats(ctx context.Context, id string) (sandbox.Stats, error) {
	b, err := d.box(id)
	if err != nil {
		return sandbox.Stats{}, err
	}
	cpu, err := cgValue(filepath.Join(b.cg, "cpu.stat"), "usage_usec")
	if err != nil {
		return sandbox.Stats{}, err
	}
	mem, err := cgValue(filepath.Join(b.cg, "memory.current"), "")
	if err != nil {
		return sandbox.Stats{}, err
	}
	pids, err := cgValue(filepath.Join(b.cg, "pids.current"), "")
	return sandbox.Stats{CPUUsageUsec: cpu, MemoryBytes: mem, Pids: uint32(pids)}, err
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

func (d *Driver) ReadFile(ctx context.Context, id, path string) ([]byte, error) {
	if _, err := d.box(id); err != nil {
		return nil, err
	}
	return readIn(filepath.Join(d.state, id, "root"), path)
}

// readIn reads path as if root were /: symlinks and .. cannot leave root.
// Mounts made inside the sandbox (proc, dev) are not seen, only its overlay.
// What exists but is no regular file reads as empty, as on docker. Paths the
// user can break (a file as a parent, a symlink loop) are missing, not errors.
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
	if err == unix.ENXIO { // a socket
		return nil, nil
	}
	if err == unix.ENOTDIR || err == unix.ELOOP {
		err = unix.ENOENT
	}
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
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(f, maxFileSize))
}

// Processes lists the sandbox's processes with host pids, without init:
// checks must not see the agent, like the docker driver hides its keep-alive.
func (d *Driver) Processes(ctx context.Context, id string) ([]sandbox.Process, error) {
	b, err := d.box(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(b.cg, "cgroup.procs"))
	if err != nil {
		return nil, err
	}
	var out []sandbox.Process
	for _, s := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(s)
		if err != nil || pid == b.cmd.Process.Pid {
			continue
		}
		f, err := os.Open(filepath.Join("/proc", s, "cmdline"))
		if err != nil {
			continue // exited meanwhile
		}
		cmd, err := io.ReadAll(io.LimitReader(f, maxCmdline))
		f.Close()
		if err != nil || len(cmd) == 0 {
			continue // same, or a zombie
		}
		out = append(out, sandbox.Process{PID: pid, Cmdline: strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))})
	}
	return out, nil
}

// ListeningPorts reads the sockets of init's network namespace.
func (d *Driver) ListeningPorts(ctx context.Context, id string) ([]uint16, error) {
	b, err := d.box(id)
	if err != nil {
		return nil, err
	}
	var data []byte
	for _, f := range []string{"tcp", "tcp6"} {
		s, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", b.cmd.Process.Pid, f))
		if err != nil && !(f == "tcp6" && errors.Is(err, fs.ErrNotExist)) { // no tcp6 without ipv6
			return nil, err
		}
		data = append(data, s...)
	}
	return sandbox.ParseListeningPorts(data), nil
}

// fields parses an agent message "verb n1 n2 ...": exactly n unsigned ints after verb.
func fields(msg []byte, verb string, n int) ([]uint32, bool) {
	f := strings.Split(string(msg), " ")
	if len(f) != n+1 || f[0] != verb {
		return nil, false
	}
	v := make([]uint32, n)
	for i, s := range f[1:] {
		x, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return nil, false
		}
		v[i] = uint32(x)
	}
	return v, true
}
