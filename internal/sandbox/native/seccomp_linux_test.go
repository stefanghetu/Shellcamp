package native

import (
	"encoding/binary"
	"runtime"
	"testing"

	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

func TestDockerCaps(t *testing.T) {
	var mask uint64
	for _, c := range dockerCaps {
		mask |= 1 << c
	}
	if mask != 0xa80425fb { // Docker's CapBnd
		t.Errorf("dockerCaps = %#x", mask)
	}
}

// TestArchTable checks the host arch's numbers against x/sys.
func TestArchTable(t *testing.T) {
	want := map[string]uint32{
		"mount": unix.SYS_MOUNT, "umount2": unix.SYS_UMOUNT2, "fsopen": unix.SYS_FSOPEN, "fsconfig": unix.SYS_FSCONFIG,
		"fsmount": unix.SYS_FSMOUNT, "move_mount": unix.SYS_MOVE_MOUNT, "open_tree": unix.SYS_OPEN_TREE,
		"open_tree_attr": unix.SYS_OPEN_TREE_ATTR, "fspick": unix.SYS_FSPICK, "mount_setattr": unix.SYS_MOUNT_SETATTR,
		"unshare": unix.SYS_UNSHARE, "setns": unix.SYS_SETNS, "ptrace": unix.SYS_PTRACE, "clone": unix.SYS_CLONE,
		"clone3": unix.SYS_CLONE3, "bpf": unix.SYS_BPF, "perf_event_open": unix.SYS_PERF_EVENT_OPEN,
		"io_uring_setup": unix.SYS_IO_URING_SETUP, "io_uring_enter": unix.SYS_IO_URING_ENTER,
		"io_uring_register": unix.SYS_IO_URING_REGISTER, "userfaultfd": unix.SYS_USERFAULTFD,
		"keyctl": unix.SYS_KEYCTL, "add_key": unix.SYS_ADD_KEY, "request_key": unix.SYS_REQUEST_KEY,
		"kexec_load": unix.SYS_KEXEC_LOAD, "kexec_file_load": unix.SYS_KEXEC_FILE_LOAD,
		"init_module": unix.SYS_INIT_MODULE, "finit_module": unix.SYS_FINIT_MODULE, "delete_module": unix.SYS_DELETE_MODULE,
		"syslog": unix.SYS_SYSLOG,
	}
	a, ok := arches[runtime.GOARCH]
	if !ok {
		t.Skip("no table for", runtime.GOARCH)
	}
	for name, nr := range want {
		if a.nr[name] != nr {
			t.Errorf("%s = %d, want %d", name, a.nr[name], nr)
		}
	}
	for _, other := range arches {
		if len(other.nr) != len(want) {
			t.Errorf("arch %#x has %d syscalls, want %d", other.audit, len(other.nr), len(want))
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
	type call struct { // flags is clone's args[0]
		name  string
		flags uint32
		want  uint32 // default profile
		lab   uint32 // syslab
	}
	calls := []call{
		{"mount", 0, eperm, allow},
		{"umount2", 0, eperm, allow},
		{"fsopen", 0, eperm, allow},
		{"move_mount", 0, eperm, allow},
		{"mount_setattr", 0, eperm, allow},
		{"unshare", 0, eperm, allow},
		{"setns", 0, eperm, allow},
		{"ptrace", 0, eperm, allow},
		{"clone", unix.CLONE_NEWUSER, eperm, allow},
		{"clone", unix.CLONE_NEWNS | unix.CLONE_VM, eperm, allow},
		{"clone", unix.CLONE_VM | unix.CLONE_VFORK | uint32(unix.SIGCHLD), allow, allow},
		{"clone", unix.CLONE_THREAD | unix.CLONE_VM | unix.CLONE_SIGHAND, allow, allow},
		{"clone3", 0, enosys, enosys},
		{"bpf", 0, eperm, eperm},
		{"perf_event_open", 0, eperm, eperm},
		{"io_uring_setup", 0, eperm, eperm},
		{"userfaultfd", 0, eperm, eperm},
		{"keyctl", 0, eperm, eperm},
		{"kexec_load", 0, eperm, eperm},
		{"finit_module", 0, eperm, eperm},
	}
	for goarch, a := range arches {
		for _, syslab := range []bool{false, true} {
			raw, err := seccompFilter(goarch, syslab)
			if err != nil {
				t.Fatal(err)
			}
			prog, ok := bpf.Disassemble(raw)
			if !ok {
				t.Fatalf("%s: filter does not disassemble", goarch)
			}
			vm, err := bpf.NewVM(prog)
			if err != nil {
				t.Fatal(err)
			}
			run := func(audit, nr, flags uint32) uint32 {
				// seccomp_data; the VM loads big-endian where the kernel loads
				// native order, so each word goes big-endian where a
				// little-endian kernel keeps it
				data := make([]byte, 64)
				binary.BigEndian.PutUint32(data[0:], nr)
				binary.BigEndian.PutUint32(data[4:], audit)
				binary.BigEndian.PutUint32(data[16:], flags)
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
				if got := run(a.audit, a.nr[c.name], c.flags); got != want {
					t.Errorf("%s syslab=%v %s(%#x) = %#x, want %#x", goarch, syslab, c.name, c.flags, got, want)
				}
			}
			read := map[string]uint32{"amd64": 0, "arm64": 63}[goarch]
			if got := run(a.audit, read, 0); got != allow {
				t.Errorf("%s: read = %#x", goarch, got)
			}
			if got := run(unix.AUDIT_ARCH_I386, read, 0); got != kill {
				t.Errorf("%s: i386 read = %#x, want kill", goarch, got)
			}
			if got := run(a.audit, read|0x40000000, 0); a.x32 && got != kill {
				t.Errorf("%s: x32 read = %#x, want kill", goarch, got)
			}
			if got := run(a.audit, 0xffffffff, 0); got != allow {
				t.Errorf("%s: nr -1 = %#x, want allow", goarch, got)
			}
		}
	}
	if _, err := seccompFilter("mips", false); err == nil {
		t.Error("filter for an arch without a table")
	}
}
