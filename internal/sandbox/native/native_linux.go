// package native is the custom runtime: namespaces and an overlay root,
// with shellcamp-init as PID 1 and agent inside each sandbox.
package native

import (
	"context"
	"errors"
	"fmt"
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
	maxMsg         = 128 // agent messages are untrusted, a longer one ends the connection
)

var (
	idMap     = []syscall.SysProcIDMap{{ContainerID: 0, HostID: hostID, Size: idCount}}
	validName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`) // ids and images become paths
)

type Driver struct {
	images, state, init string
	parent              string // this driver's cgroup v2 dir, sandboxes go in s-<id>; a field so tests can fake it
	mu                  sync.Mutex
	boxes               map[string]*box
}

// New takes the image root, a directory for per-sandbox mounts and the
// shellcamp-init binary.
func New(images, state, init string) (*Driver, error) {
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
	// shortcut: cgroup root fixed to /sys/fs/cgroup, add a flag when the daemon runs in a delegated systemd subtree.
	d := &Driver{images: images, state: state, init: init, parent: filepath.Join("/sys/fs/cgroup", name), boxes: map[string]*box{}}
	if err := d.setupCgroups(); err != nil {
		return nil, err
	}
	ids, err := d.leftovers()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, id := range ids { // a crashed run's sandboxes, so List starts clean
		if err := d.teardown(ctx, id, nil); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// leftovers finds sandboxes in the state dir and the cgroup tree.
func (d *Driver) leftovers() ([]string, error) {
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
	return ids, nil
}

func (d *Driver) Create(ctx context.Context, s sandbox.Spec) error {
	if !validName.MatchString(s.ID) || !validName.MatchString(s.Image) {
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

func (d *Driver) create(ctx context.Context, s sandbox.Spec) (*box, error) {
	lower := filepath.Join(d.images, s.Image)
	fi, err := os.Stat(lower)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: image %s", sandbox.ErrNotFound, s.Image)
	}
	if err != nil {
		return nil, err
	}
	if st, _ := fi.Sys().(*syscall.Stat_t); !fi.IsDir() || st == nil || st.Uid != hostID {
		return nil, fmt.Errorf("native: image %s must be a directory owned by uid %d, see README", s.Image, hostID)
	}
	if err := d.teardown(ctx, s.ID, nil); err != nil { // leftovers of a failed Create
		return nil, err
	}
	cg, err := d.newCgroup(s.ID, s.Limits)
	if err == nil {
		var b *box
		b, err = d.start(ctx, filepath.Join(d.state, s.ID), lower, s, cg)
		cg.Close()
		if err == nil {
			b.cg = d.cgroup(s.ID)
			return b, nil
		}
	}
	return nil, errors.Join(err, d.teardown(context.WithoutCancel(ctx), s.ID, nil))
}

// start mounts the overlay root and clones shellcamp-init into new namespaces.
func (d *Driver) start(ctx context.Context, dir, lower string, s sandbox.Spec, cg *os.File) (*box, error) {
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
	b := &box{ctl: c.(*net.UnixConn), replies: make(chan reply, 1), dead: make(chan struct{}), shells: map[uint32]*terminal{}}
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

// teardown kills the cgroup, waits for it to empty, unmounts, then removes
// the cgroup. b is nil for leftovers.
func (d *Driver) teardown(ctx context.Context, id string, b *box) error {
	cg := d.cgroup(id)
	err := killCgroup(ctx, cg)
	if b != nil {
		b.kill() // reaps init
	}
	if err != nil {
		return err
	}
	if err := unmount(filepath.Join(d.state, id)); err != nil {
		return err
	}
	if err := os.Remove(cg); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// unmount undoes start's mounts; missing ones are fine.
func unmount(dir string) error {
	for _, p := range []string{filepath.Join(dir, "root"), dir} {
		if err := unix.Unmount(p, unix.MNT_DETACH); err != nil && err != unix.EINVAL && err != unix.ENOENT {
			return fmt.Errorf("unmount %s: %w", p, err)
		}
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) { // not RemoveAll: never recurse into a mount
		return err
	}
	return nil
}

func (d *Driver) List(ctx context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Collect(maps.Keys(d.boxes)), nil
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
