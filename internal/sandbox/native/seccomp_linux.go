package native

import (
	"fmt"
	"runtime"
	"slices"
	"unsafe"

	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

// dockerCaps is Docker's default capability set, what shells keep.
var dockerCaps = []int{
	unix.CAP_CHOWN, unix.CAP_DAC_OVERRIDE, unix.CAP_FSETID, unix.CAP_FOWNER, unix.CAP_MKNOD,
	unix.CAP_NET_RAW, unix.CAP_SETGID, unix.CAP_SETUID, unix.CAP_SETFCAP, unix.CAP_SETPCAP,
	unix.CAP_NET_BIND_SERVICE, unix.CAP_SYS_CHROOT, unix.CAP_KILL, unix.CAP_AUDIT_WRITE,
}

var (
	// denied to every profile: kernel attack surface no lab needs
	alwaysDenied = []string{
		"bpf", "perf_event_open", "io_uring_setup", "io_uring_enter", "io_uring_register", "userfaultfd",
		"keyctl", "add_key", "request_key", "kexec_load", "kexec_file_load",
		"init_module", "finit_module", "delete_module", "syslog",
	}
	// allowed only to ProfileSyslab, with clone's CLONE_NEW* flags
	nsDenied = []string{
		"mount", "umount2", "fsopen", "fsconfig", "fsmount", "move_mount", "open_tree", "open_tree_attr",
		"fspick", "mount_setattr", "unshare", "setns", "ptrace",
	}
)

const cloneNS = unix.CLONE_NEWNS | unix.CLONE_NEWUTS | unix.CLONE_NEWIPC | unix.CLONE_NEWUSER |
	unix.CLONE_NEWPID | unix.CLONE_NEWNET | unix.CLONE_NEWCGROUP

type arch struct {
	audit uint32
	x32   bool // amd64: x32 syscalls share its audit arch, with bit 30 set in the number
	nr    map[string]uint32
}

// Numbers per arch, not unix.SYS_*, so the tests check every arch from any host.
var arches = map[string]arch{
	"amd64": {unix.AUDIT_ARCH_X86_64, true, map[string]uint32{
		"mount": 165, "umount2": 166, "fsopen": 430, "fsconfig": 431, "fsmount": 432, "move_mount": 429,
		"open_tree": 428, "open_tree_attr": 467, "fspick": 433, "mount_setattr": 442, "unshare": 272,
		"setns": 308, "ptrace": 101, "clone": 56, "clone3": 435, "bpf": 321, "perf_event_open": 298,
		"io_uring_setup": 425, "io_uring_enter": 426, "io_uring_register": 427, "userfaultfd": 323,
		"keyctl": 250, "add_key": 248, "request_key": 249, "kexec_load": 246, "kexec_file_load": 320,
		"init_module": 175, "finit_module": 313, "delete_module": 176, "syslog": 103,
	}},
	"arm64": {unix.AUDIT_ARCH_AARCH64, false, map[string]uint32{
		"mount": 40, "umount2": 39, "fsopen": 430, "fsconfig": 431, "fsmount": 432, "move_mount": 429,
		"open_tree": 428, "open_tree_attr": 467, "fspick": 433, "mount_setattr": 442, "unshare": 97,
		"setns": 268, "ptrace": 117, "clone": 220, "clone3": 435, "bpf": 280, "perf_event_open": 241,
		"io_uring_setup": 425, "io_uring_enter": 426, "io_uring_register": 427, "userfaultfd": 282,
		"keyctl": 219, "add_key": 217, "request_key": 218, "kexec_load": 104, "kexec_file_load": 294,
		"init_module": 105, "finit_module": 273, "delete_module": 106, "syslog": 116,
	}},
}

// seccompFilter builds the shells' filter: a foreign arch kills, denied
// syscalls get EPERM, clone3 ENOSYS so libc falls back to clone, whose flags
// a filter can read.
func seccompFilter(goarch string, syslab bool) ([]bpf.RawInstruction, error) {
	a, ok := arches[goarch]
	if !ok {
		return nil, fmt.Errorf("seccomp: no syscall table for %s", goarch)
	}
	deny := slices.Concat(alwaysDenied, []string{"clone3"})
	if !syslab {
		deny = append(deny, nsDenied...)
	}
	kill := bpf.RetConstant{Val: unix.SECCOMP_RET_KILL_PROCESS}
	eperm := bpf.RetConstant{Val: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)}
	prog := []bpf.Instruction{
		bpf.LoadAbsolute{Off: 4, Size: 4}, // seccomp_data.arch
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: a.audit, SkipTrue: 1},
		kill,
		bpf.LoadAbsolute{Off: 0, Size: 4}, // seccomp_data.nr
	}
	if a.x32 {
		prog = append(prog,
			bpf.JumpIf{Cond: bpf.JumpEqual, Val: 0xffffffff, SkipTrue: 2}, // nr -1: a tracer skipping the syscall, not x32
			bpf.JumpIf{Cond: bpf.JumpGreaterOrEqual, Val: 0x40000000, SkipFalse: 1}, kill)
	}
	for _, name := range deny {
		nr, ok := a.nr[name]
		if !ok {
			return nil, fmt.Errorf("seccomp: no %s on %s", name, goarch)
		}
		ret := eperm
		if name == "clone3" {
			ret = bpf.RetConstant{Val: unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)}
		}
		prog = append(prog, bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: nr, SkipTrue: 1}, ret)
	}
	if !syslab {
		prog = append(prog,
			bpf.JumpIf{Cond: bpf.JumpNotEqual, Val: a.nr["clone"], SkipTrue: 3},
			bpf.LoadAbsolute{Off: 16, Size: 4}, // low half of args[0], the flags, on a little-endian arch
			bpf.JumpIf{Cond: bpf.JumpBitsSet, Val: cloneNS, SkipFalse: 1},
			eperm,
		)
	}
	return bpf.Assemble(append(prog, bpf.RetConstant{Val: unix.SECCOMP_RET_ALLOW}))
}

// harden confines the calling thread and what it forks: Docker's capability
// bounding set, no_new_privs and the seccomp filter. All three are per
// thread, so the caller locks its OS thread and spawns shells from it.
// init's other threads keep full caps: dropping a thread's permitted set
// would let the shells, with the same caps, ptrace it through /proc.
func harden(syslab bool) error {
	keep := dockerCaps
	if syslab {
		keep = append(slices.Clone(dockerCaps), unix.CAP_SYS_PTRACE, unix.CAP_SYS_ADMIN)
	}
	for c := 0; ; c++ {
		if slices.Contains(keep, c) {
			continue
		}
		err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0)
		if err == unix.EINVAL {
			break // past the kernel's last cap
		}
		if err != nil {
			return fmt.Errorf("drop cap %d: %w", c, err)
		}
	}
	// root's exec adds inheritable caps past the bounding set
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return err
	}
	data[0].Inheritable, data[1].Inheritable = 0, 0
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capset: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	raw, err := seccompFilter(runtime.GOARCH, syslab)
	if err != nil {
		return err
	}
	f := make([]unix.SockFilter, len(raw))
	for i, r := range raw {
		f[i] = unix.SockFilter{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}
	prog := unix.SockFprog{Len: uint16(len(f)), Filter: &f[0]}
	if _, _, errno := unix.Syscall(unix.SYS_PRCTL, unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog))); errno != 0 {
		return fmt.Errorf("seccomp: %w", errno)
	}
	return nil
}
