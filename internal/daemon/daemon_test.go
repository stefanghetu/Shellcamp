package daemon

import (
	"bytes"
	"context"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ursus161/shellcamp/internal/sandbox"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

func TestRing(t *testing.T) {
	r := newRing(8)
	r.Write([]byte("abcde"))
	r.Write([]byte("fghij"))
	if got, next, _ := r.read(0); string(got) != "cdefghij" || next != 10 {
		t.Fatalf("after wrap read(0) = %q, %d", got, next)
	}
	if got, _, _ := r.read(9); string(got) != "j" {
		t.Fatalf("read(9) = %q", got)
	}
	_, off, wait := r.read(10)
	go r.Write([]byte("k"))
	select {
	case <-wait:
	case <-time.After(time.Second):
		t.Fatal("write did not notify")
	}
	if n, _ := r.Write([]byte("0123456789abcdefXYZ")); n != 19 {
		t.Fatalf("big write n = %d", n)
	}
	if got, next, _ := r.read(off); string(got) != "bcdefXYZ" || next != 30 {
		t.Fatalf("big write read = %q, %d", got, next)
	}
}

// fakeTerm: the test writes shell output to out, the daemon's keystrokes land in in.
type fakeTerm struct {
	r    *io.PipeReader
	out  *io.PipeWriter
	mu   sync.Mutex
	in   bytes.Buffer
	code int
}

func (f *fakeTerm) Read(p []byte) (int, error) { return f.r.Read(p) }
func (f *fakeTerm) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.in.Write(p)
}
func (f *fakeTerm) Close() error             { return f.out.Close() }
func (f *fakeTerm) Resize(_, _ uint32) error { return nil }
func (f *fakeTerm) input() string            { f.mu.Lock(); defer f.mu.Unlock(); return f.in.String() }
func (f *fakeTerm) exit(code int)            { f.mu.Lock(); f.code = code; f.mu.Unlock(); f.out.Close() }
func (f *fakeTerm) Wait(context.Context) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.code, false, nil
}

type fakeDriver struct {
	sandbox.Driver // check primitives are not used here

	mu        sync.Mutex
	terms     map[string]*fakeTerm
	destroyed []string
}

func (d *fakeDriver) Create(context.Context, sandbox.Spec) error { return nil }
func (d *fakeDriver) Destroy(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.destroyed = append(d.destroyed, id)
	return nil
}
func (d *fakeDriver) Spawn(_ context.Context, id string, _, _ uint32) (sandbox.Terminal, error) {
	r, w := io.Pipe()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.terms[id] = &fakeTerm{r: r, out: w}
	return d.terms[id], nil
}
func (d *fakeDriver) term(id string) *fakeTerm { d.mu.Lock(); defer d.mu.Unlock(); return d.terms[id] }
func (d *fakeDriver) wasDestroyed(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Contains(d.destroyed, id)
}

// setup serves a Server over an in-memory connection and creates the given sessions.
func setup(t *testing.T, maxSessions int, ids ...string) (*Server, *fakeDriver, pb.SandboxServiceClient) {
	d := &fakeDriver{terms: map[string]*fakeTerm{}}
	srv := New(d, maxSessions)
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	pb.RegisterSandboxServiceServer(gs, srv)
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := pb.NewSandboxServiceClient(conn)
	for _, id := range ids {
		if _, err := c.Create(t.Context(), req(id, time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	return srv, d, c
}

func req(id string, ttl time.Duration) *pb.CreateRequest {
	return &pb.CreateRequest{
		SessionId: id,
		Image:     "alpine",
		Limits:    &pb.Limits{MemoryMb: 64, CpuMillis: 500, Pids: 32},
		Deadline:  timestamppb.New(time.Now().Add(ttl)),
	}
}

func attach(t *testing.T, c pb.SandboxServiceClient, id string, mode pb.AttachMode) pb.SandboxService_AttachClient {
	st, err := c.Attach(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Start{Start: &pb.AttachStart{SessionId: id, Mode: mode}}}); err != nil {
		t.Fatal(err)
	}
	return st
}

// readUntil collects output until it contains want, or fails.
func readUntil(t *testing.T, st pb.SandboxService_AttachClient, want string) string {
	var got strings.Builder
	for !strings.Contains(got.String(), want) {
		m, err := st.Recv()
		if err != nil {
			t.Fatalf("waiting for %q, got %q: %v", want, got.String(), err)
		}
		got.Write(m.GetData())
	}
	return got.String()
}

func eventually(t *testing.T, cond func() bool) {
	for range 200 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition never held")
}

func TestAttach(t *testing.T) {
	srv, d, c := setup(t, 5, "s1")
	term := d.term("s1")
	term.out.Write([]byte("old "))
	sess, _ := srv.get("s1")
	eventually(t, func() bool { b, _, _ := sess.out.read(0); return len(b) == 4 })

	st := attach(t, c, "s1", pb.AttachMode_ATTACH_MODE_RW)
	if got := readUntil(t, st, "old "); got != "old " {
		t.Fatalf("scrollback = %q", got)
	}
	term.out.Write([]byte("new"))
	readUntil(t, st, "new")
	st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: []byte("ls\n")}})
	eventually(t, func() bool { return term.input() == "ls\n" })

	term.exit(3)
	if m, err := st.Recv(); err != nil || m.GetEnd().GetReason() != pb.EndReason_END_REASON_EXIT || m.GetEnd().GetExitCode() != 3 {
		t.Fatalf("end = %v, %v", m, err)
	}
	// a late attach gets the scrollback, then end right away
	st = attach(t, c, "s1", pb.AttachMode_ATTACH_MODE_RO)
	readUntil(t, st, "old new")
	if m, err := st.Recv(); err != nil || m.GetEnd().GetExitCode() != 3 {
		t.Fatalf("late end = %v, %v", m, err)
	}
}

func TestAttachRO(t *testing.T) {
	_, d, c := setup(t, 5, "s1")
	ro := attach(t, c, "s1", pb.AttachMode_ATTACH_MODE_RO)
	ro.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: []byte("evil")}})
	ro.CloseSend()
	rw := attach(t, c, "s1", pb.AttachMode_ATTACH_MODE_RW)
	rw.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: []byte("good")}})
	term := d.term("s1")
	eventually(t, func() bool { return strings.Contains(term.input(), "good") })
	time.Sleep(100 * time.Millisecond) // give a wrongly forwarded RO write time to land
	if got := term.input(); got != "good" {
		t.Fatalf("terminal input = %q", got)
	}
}

func TestDeadline(t *testing.T) {
	_, d, c := setup(t, 5)
	if _, err := c.Create(t.Context(), req("s1", 300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	st := attach(t, c, "s1", pb.AttachMode_ATTACH_MODE_RW)
	if m, err := st.Recv(); err != nil || m.GetEnd().GetReason() != pb.EndReason_END_REASON_EXPIRED {
		t.Fatalf("end = %v, %v", m, err)
	}
	eventually(t, func() bool { return d.wasDestroyed("s1") })
}
