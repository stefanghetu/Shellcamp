// Package fake is a sandbox.Driver in memory, for tests.
package fake

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"sync"

	"github.com/ursus161/shellcamp/internal/sandbox"
)

// Driver has shells that echo what is typed, print a resize as "80x24" and end
// with code 3 on "exit". The only file is /ok and every script passes.
type Driver struct {
	sandbox.Driver               // panics on what no test uses
	In, Out        chan struct{} // when set, Create sends on In, then waits for Out
	Fail           error         // what Create answers

	boxes sync.Map // id -> sandbox.Spec
}

func (d *Driver) Create(_ context.Context, s sandbox.Spec) error {
	if d.In != nil {
		d.In <- struct{}{}
		<-d.Out
	}
	if d.Fail == nil {
		d.boxes.Store(s.ID, s)
	}
	return d.Fail
}

func (d *Driver) Destroy(_ context.Context, id string) error { d.boxes.Delete(id); return nil }

func (d *Driver) List(context.Context) (ids []string, _ error) {
	d.boxes.Range(func(id, _ any) bool { ids = append(ids, id.(string)); return true })
	slices.Sort(ids)
	return ids, nil
}

// Has reports whether these are all the sandboxes there are.
func (d *Driver) Has(ids ...string) bool {
	got, _ := d.List(context.Background())
	slices.Sort(ids)
	return slices.Equal(got, ids)
}

// Set makes these all the sandboxes there are, behind the daemon's back.
func (d *Driver) Set(ids ...string) {
	d.boxes.Clear()
	for _, id := range ids {
		d.boxes.Store(id, sandbox.Spec{})
	}
}

// Spec is what the sandbox was created with.
func (d *Driver) Spec(id string) sandbox.Spec { s, _ := d.boxes.Load(id); return s.(sandbox.Spec) }

func (d *Driver) Stats(context.Context, string) (sandbox.Stats, error) {
	return sandbox.Stats{CPUUsageUsec: 1500, MemoryBytes: 4 << 20, Pids: 3}, nil
}

func (d *Driver) ReadFile(_ context.Context, _, path string) ([]byte, error) {
	if path != "/ok" {
		return nil, fs.ErrNotExist
	}
	return nil, nil
}

func (d *Driver) RunScript(context.Context, string, string) (int, []byte, error) { return 0, nil, nil }

func (d *Driver) Spawn(context.Context, string, uint32, uint32) (sandbox.Terminal, error) {
	r, w := io.Pipe()
	return &terminal{PipeReader: r, w: w}, nil
}

type terminal struct {
	*io.PipeReader
	w    *io.PipeWriter
	code int
}

func (t *terminal) Write(p []byte) (int, error) {
	if string(p) == "exit" {
		t.code = 3
		return len(p), t.w.Close()
	}
	return t.w.Write(p)
}

func (t *terminal) Resize(cols, rows uint32) error {
	_, err := fmt.Fprintf(t.w, "%dx%d", cols, rows)
	return err
}

func (t *terminal) Close() error                            { return t.w.Close() }
func (t *terminal) Wait(context.Context) (int, bool, error) { return t.code, false, nil }
