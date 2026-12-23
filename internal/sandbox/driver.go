// package sandbox is the runtime contract shellcampd drives. The native
// driver and the docker fallback both implement Driver.
package sandbox

import (
	"context"
	"errors"
	"io"
	"time"
)

var ErrNotFound = errors.New("not found")

type Profile int

const (
	ProfileDefault Profile = iota
	ProfileSyslab          // unshare, mount and ptrace allowed inside the user namespace
)

type Limits struct {
	MemoryMB  uint32 // no swap on top
	CPUMillis uint32 // 1000 = one CPU
	Pids      uint32
	TmpfsMB   uint32 // writable layer size
}

type Spec struct {
	ID       string   // from api, also names the cgroup / container
	Image    string   // name:version
	Base     []string // images below Image, nearest first
	Limits   Limits
	Profile  Profile
	Deadline time.Time // absolute, the daemon destroys the sandbox at it, usually something big
}

type Stats struct {
	CPUUsageUsec uint64 // cumulative since start
	MemoryBytes  uint64
	Pids         uint32
}

// Terminal is a shell on a PTY inside the sandbox.
type Terminal interface {
	io.ReadWriteCloser // read = shell output, write = keystrokes
	Resize(cols, rows uint32) error
	// Wait reports how the shell ended; call it after Read returns an error.
	Wait(ctx context.Context) (exitCode int, oom bool, err error)
}

type Process struct {
	PID     int
	Cmdline string // argv joined by spaces
}

// Driver holds no session state: scrollback and deadlines live in the daemon,
// which also runs one Create or Destroy of an id at a time.
type Driver interface {
	Create(ctx context.Context, spec Spec) error
	// Destroy is idempotent: an unknown id is not an error.
	Destroy(ctx context.Context, id string) error
	List(ctx context.Context) ([]string, error) // ids that really exist, for reconciliation
	Stats(ctx context.Context, id string) (Stats, error)
	Spawn(ctx context.Context, id string, cols, rows uint32) (Terminal, error)

	// Check primitives. ReadFile resolves path inside the sandbox root and
	// returns an error wrapping fs.ErrNotExist when it is missing.
	ReadFile(ctx context.Context, id, path string) ([]byte, error)
	Processes(ctx context.Context, id string) ([]Process, error)
	ListeningPorts(ctx context.Context, id string) ([]uint16, error)
	// RunScript runs inside the sandbox, so its result is untrusted. that could be something like a fork bomb
	RunScript(ctx context.Context, id, source string) (exitCode int, output []byte, err error)
}

// What a driver returns at most of a file and of a script's output.
const (
	MaxFile   = 1 << 20
	MaxOutput = 64 << 10
)

// ReadOutput reads all of a script's output and keeps the start: a script that
// is not read to its end blocks on a full pipe.
func ReadOutput(r io.Reader) ([]byte, error) {
	out, err := io.ReadAll(io.LimitReader(r, MaxOutput))
	if err == nil {
		_, err = io.Copy(io.Discard, r)
	}
	return out, err
}
