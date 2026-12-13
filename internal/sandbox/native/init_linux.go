package native

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const ctlFD = 3

var (
	devices = []string{"null", "zero", "full", "random", "urandom", "tty"}
	// masked hides host details; files get /dev/null, dirs an empty read-only tmpfs.
	// shortcut: syslab root keeps SYS_ADMIN and umount, so it can unmount these; lock them in a child mount namespace if syslab must not see them.
	masked = []string{
		"/proc/acpi", "/proc/asound", "/proc/interrupts", "/proc/kcore", "/proc/keys",
		"/proc/latency_stats", "/proc/sched_debug", "/proc/scsi", "/proc/timer_list", "/proc/timer_stats",
	}
	shellEnv = []string{
		"TERM=xterm-256color",
		"HOME=/root",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	}
)

// Init is shellcamp-init: PID 1 of a sandbox and the daemon's agent in it.
// The daemon starts it in the new root with fd 3 = control socket, 4 = this
// binary, and argument "syslab" for that profile. Requests: "spawn <cols>
// <rows>", "run" with the script source as an fd, "kill <pgid>" (no reply).
func Init() error {
	unix.CloseOnExec(ctlFD) // shells must not reach the daemon
	// shells keep no ptrace rights over a non-dumpable init: its threads keep full caps and fd 3
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return err
	}
	err := setup()
	if err == nil {
		runtime.LockOSThread() // harden is per thread, spawn forks shells from this one
		err = harden(len(os.Args) > 1 && os.Args[1] == "syslab")
	}
	if err != nil {
		send(fmt.Appendf(nil, "err %v", err), nil)
		return err
	}
	if err := send([]byte("ready"), nil); err != nil {
		return err
	}

	var mu sync.Mutex // holds pty before exit for the same pid
	shells := map[int]bool{}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, unix.SIGCHLD)
	// Go exits on most signals, so root inside could end the sandbox with kill -ALRM 1.
	// Caught into a channel nobody reads, not ignored: shells would inherit SIG_IGN.
	signal.Notify(make(chan os.Signal, 1))
	go func() {
		for range sigs {
			mu.Lock()
			reap(shells)
			mu.Unlock()
		}
	}()

	buf := make([]byte, maxMsg)
	oob := make([]byte, unix.CmsgSpace(4))
	for {
		// CLOEXEC: a script's source fd must not leak into what spawn forks
		n, oobn, flags, _, err := unix.Recvmsg(ctlFD, buf, oob, unix.MSG_CMSG_CLOEXEC)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return err // the daemon is gone, the sandbox goes with it
		}
		fd, msg, bad := takeFD(oob[:oobn]), buf[:n], flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0
		if v, ok := fields(msg, "kill", 1); ok && v[0] > 1 { // -1 and 0 would hit every process or init's own group
			unix.Kill(-int(v[0]), unix.SIGKILL) // no reply: the daemon has stopped waiting
			closeFD(fd)
			continue
		}
		mu.Lock()
		if v, ok := fields(msg, "spawn", 2); ok && !bad {
			err = spawn(v[0], v[1], shells)
		} else if string(msg) == "run" && fd >= 0 && !bad {
			err, fd = run(fd, shells), -1 // run closes it
		} else {
			err = errors.New("bad request")
		}
		mu.Unlock()
		closeFD(fd)
		if err != nil {
			send(fmt.Appendf(nil, "err %v", err), nil)
		}
	}
}

func send(msg, oob []byte) error {
	return unix.Sendmsg(ctlFD, msg[:min(len(msg), maxMsg)], oob, nil, 0)
}

// setup builds the sandbox's filesystem view and pivots into it.
func setup() error {
	unix.Close(4)
	// paths are relative to the new root until the pivot
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make / private: %w", err)
	}
	// the overlay came from the daemon's namespace, so it is locked here and
	// pivot_root refuses it; a bind of it onto itself is ours
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := unix.Mount(root, root, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind root: %w", err)
	}
	if err := unix.Chdir(root); err != nil { // onto the bind, not the mount under it
		return err
	}
	for _, p := range []string{"proc", "dev"} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	}
	// proc before the pivot: the kernel wants a fully visible proc in the namespace to allow a new one
	if err := unix.Mount("proc", "proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mount proc: %w", err)
	}
	if err := unix.Mount("tmpfs", "dev", "tmpfs", unix.MS_NOSUID|unix.MS_NOEXEC, "mode=755,size=64k"); err != nil {
		return fmt.Errorf("mount dev: %w", err)
	}
	for _, n := range devices { // mknod is not allowed in a user namespace, bind the host's nodes
		if err := os.WriteFile("dev/"+n, nil, 0o666); err != nil {
			return err
		}
		if err := unix.Mount("/dev/"+n, "dev/"+n, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind /dev/%s: %w", n, err)
		}
	}
	if err := os.Mkdir("dev/pts", 0o755); err != nil {
		return err
	}
	if err := unix.Mount("devpts", "dev/pts", "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=0620,gid=5"); err != nil {
		return fmt.Errorf("mount devpts: %w", err)
	}
	links := map[string]string{"ptmx": "pts/ptmx", "fd": "/proc/self/fd", "stdin": "/proc/self/fd/0", "stdout": "/proc/self/fd/1", "stderr": "/proc/self/fd/2"}
	for name, target := range links {
		if err := os.Symlink(target, "dev/"+name); err != nil {
			return err
		}
	}
	for _, p := range masked {
		if err := mask(strings.TrimPrefix(p, "/")); err != nil {
			return fmt.Errorf("mask %s: %w", p, err)
		}
	}
	if err := unix.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil { // the old root, stacked on top
		return fmt.Errorf("detach old root: %w", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return err
	}
	if err := unix.Sethostname([]byte("shellcamp")); err != nil {
		return err
	}
	return loUp()
}

func mask(p string) error {
	fi, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return unix.Mount("tmpfs", p, "tmpfs", unix.MS_RDONLY, "")
	}
	return unix.Mount("dev/null", p, "", unix.MS_BIND, "")
}

func loUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}

// spawn starts a shell on a new PTY and sends the master to the daemon.
func spawn(cols, rows uint32, shells map[int]bool) error {
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(master)
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil { // unlockpt
		return err
	}
	slave, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(master), unix.TIOCGPTPEER, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC)
	if errno != 0 {
		return errno
	}
	defer unix.Close(int(slave))
	if err := unix.IoctlSetWinsize(master, unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)}); err != nil {
		return err
	}
	sh := "/bin/sh"
	if _, err := os.Stat("/bin/bash"); err == nil {
		sh = "/bin/bash"
	}
	pid, err := syscall.ForkExec(sh, []string{sh, "-l"}, &syscall.ProcAttr{
		Dir:   "/",
		Env:   shellEnv,
		Files: []uintptr{slave, slave, slave},
		Sys:   &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0},
	})
	if err != nil {
		return err
	}
	shells[pid] = true
	return send(fmt.Appendf(nil, "pty %d", pid), unix.UnixRights(master))
}

// run starts /bin/sh -c with the source read from src, in its own process
// group for kill, and sends the read end of its stdout and stderr.
func run(src int, shells map[int]bool) error {
	f := os.NewFile(uintptr(src), "script")
	source, err := io.ReadAll(f)
	f.Close()
	if err != nil {
		return err
	}
	null, err := unix.Open("/dev/null", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(null)
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		return err
	}
	defer unix.Close(p[0])
	// shortcut: source travels as an argv string, so it is capped by MAX_ARG_STRLEN (128 KiB) and E2BIG past it; feed it on a fd if checks grow that big.
	pid, err := syscall.ForkExec("/bin/sh", []string{"/bin/sh", "-c", string(source)}, &syscall.ProcAttr{
		Dir:   "/",
		Env:   shellEnv,
		Files: []uintptr{uintptr(null), uintptr(p[1]), uintptr(p[1])},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	unix.Close(p[1]) // only the script writes, so the daemon sees EOF when it is done
	if err != nil {
		return err
	}
	shells[pid] = true
	return send(fmt.Appendf(nil, "out %d", pid), unix.UnixRights(p[0]))
}

// reap collects every exited child, PID 1's job, and reports the shells.
func reap(shells map[int]bool) {
	for {
		var ws unix.WaitStatus
		pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil || pid <= 0 {
			return
		}
		if shells[pid] {
			delete(shells, pid)
			code := ws.ExitStatus()
			if ws.Signaled() {
				code = 128 + int(ws.Signal())
			}
			send(fmt.Appendf(nil, "exit %d %d", pid, code), nil)
		}
	}
}
