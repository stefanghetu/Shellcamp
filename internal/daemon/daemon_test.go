package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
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
	live      map[string]bool
	slow      chan struct{} // when set, Create waits for it to close
	starting  int           // Creates in flight
	peak      int
}

func (d *fakeDriver) Create(_ context.Context, s sandbox.Spec) error {
	d.mu.Lock()
	d.starting++
	d.peak = max(d.peak, d.starting)
	slow := d.slow
	d.mu.Unlock()
	if slow != nil {
		<-slow
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.starting--
	d.live[s.ID] = true
	return nil
}
func (d *fakeDriver) Destroy(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.destroyed = append(d.destroyed, id)
	delete(d.live, id)
	return nil
}
func (d *fakeDriver) List(context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Collect(maps.Keys(d.live)), nil
}
func (d *fakeDriver) inFlight() int { d.mu.Lock(); defer d.mu.Unlock(); return d.starting }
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
func setup(t *testing.T, maxSessions, maxStarting int, ids ...string) (*Server, *fakeDriver, pb.SandboxServiceClient) {
	d := &fakeDriver{terms: map[string]*fakeTerm{}, live: map[string]bool{}}
	srv := New(d, maxSessions, maxStarting)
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
	srv, d, c := setup(t, 5, 5, "s1")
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
	_, d, c := setup(t, 5, 5, "s1")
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
	_, d, c := setup(t, 5, 5)
	if _, err := c.Create(t.Context(), req("s1", 300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	st := attach(t, c, "s1", pb.AttachMode_ATTACH_MODE_RW)
	if m, err := st.Recv(); err != nil || m.GetEnd().GetReason() != pb.EndReason_END_REASON_EXPIRED {
		t.Fatalf("end = %v, %v", m, err)
	}
	eventually(t, func() bool { return d.wasDestroyed("s1") })
}

// slowCreates makes the fake driver's Create block until the returned func is called.
func slowCreates(d *fakeDriver) func() {
	ch := make(chan struct{})
	d.mu.Lock()
	d.slow = ch
	d.mu.Unlock()
	return sync.OnceFunc(func() { close(ch) })
}

// counts returns sessions, reserved slots, id locks held and sandboxes alive in the driver.
func counts(srv *Server, d *fakeDriver) (int, int, int, int) {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(srv.sessions), srv.reserved, len(srv.ids), len(d.live)
}

func TestCreateParallel(t *testing.T) {
	srv, d, c := setup(t, 10, 3)
	release := slowCreates(d)
	defer release()
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := range 6 {
		wg.Go(func() { _, err := c.Create(t.Context(), req(fmt.Sprint("s", i), time.Hour)); errs <- err })
	}
	eventually(t, func() bool { return d.inFlight() == 3 })
	time.Sleep(50 * time.Millisecond) // a fourth start would show up here
	if n := d.inFlight(); n != 3 {
		t.Fatalf("in flight = %d, want 3", n)
	}
	release()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n, r, l, live := counts(srv, d); n != 6 || r != 0 || l != 0 || live != 6 || d.peak != 3 {
		t.Fatalf("sessions %d, reserved %d, id locks %d, live %d, peak %d", n, r, l, live, d.peak)
	}
}

func TestMaxSessionsBurst(t *testing.T) {
	srv, d, c := setup(t, 5, 20)
	time.AfterFunc(50*time.Millisecond, slowCreates(d)) // the whole burst checks the limit while creates are in flight
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, full := 0, 0
	for i := range 20 {
		wg.Go(func() {
			_, err := c.Create(t.Context(), req(fmt.Sprint("s", i), time.Hour))
			mu.Lock()
			defer mu.Unlock()
			switch status.Code(err) {
			case codes.OK:
				ok++
			case codes.ResourceExhausted:
				full++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n, r, l, live := counts(srv, d); ok != 5 || full != 15 || n != 5 || r != 0 || l != 0 || live != 5 {
		t.Fatalf("ok %d, full %d, sessions %d, reserved %d, id locks %d, live %d", ok, full, n, r, l, live)
	}
}

func TestDestroyDuringCreate(t *testing.T) {
	srv, d, c := setup(t, 5, 5)
	release := slowCreates(d)
	defer release()
	created := make(chan error, 1)
	go func() { _, err := c.Create(t.Context(), req("s1", time.Hour)); created <- err }()
	eventually(t, func() bool { return d.inFlight() == 1 })
	destroyed := make(chan error, 1)
	go func() { _, err := c.Destroy(t.Context(), &pb.DestroyRequest{SessionId: "s1"}); destroyed <- err }()
	time.Sleep(50 * time.Millisecond) // let destroy reach the id lock
	release()
	if err := <-created; err != nil {
		t.Fatal(err)
	}
	if err := <-destroyed; err != nil {
		t.Fatal(err)
	}
	if _, err := srv.get("s1"); status.Code(err) != codes.NotFound {
		t.Fatalf("get after destroy: %v", err)
	}
	if n, r, l, live := counts(srv, d); n != 0 || r != 0 || l != 0 || live != 0 {
		t.Fatalf("sessions %d, reserved %d, id locks %d, live %d", n, r, l, live)
	}
}

func TestDestroyNotBlockedByCreate(t *testing.T) {
	_, d, c := setup(t, 5, 5, "a")
	release := slowCreates(d)
	defer release()
	created := make(chan error, 1)
	go func() { _, err := c.Create(t.Context(), req("b", time.Hour)); created <- err }()
	eventually(t, func() bool { return d.inFlight() == 1 })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := c.Destroy(ctx, &pb.DestroyRequest{SessionId: "a"}); err != nil {
		t.Fatalf("destroy a while b starts: %v", err)
	}
	release()
	if err := <-created; err != nil {
		t.Fatal(err)
	}
}

func TestExpireSparesRecreated(t *testing.T) {
	srv, d, c := setup(t, 5, 5)
	if _, err := c.Create(t.Context(), req("s1", 200*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	old, _ := srv.get("s1")
	unlock, err := srv.lock(t.Context(), "s1") // a destroy holding the id while the deadline passes
	if err != nil {
		t.Fatal(err)
	}
	users := func() int { srv.mu.Lock(); defer srv.mu.Unlock(); return srv.ids["s1"].users }
	eventually(t, func() bool { return users() == 2 }) // the fired timer waits for the id
	// the destroy drops old and a Create re-makes s1, all before the timer gets the id
	fresh := &session{term: old.term, out: old.out, timer: time.NewTimer(time.Hour), done: make(chan struct{}), gone: make(chan struct{})}
	srv.mu.Lock()
	srv.sessions["s1"] = fresh
	srv.mu.Unlock()
	unlock()
	eventually(t, func() bool { _, _, l, _ := counts(srv, d); return l == 0 })
	if got, _ := srv.get("s1"); got != fresh || d.wasDestroyed("s1") {
		t.Fatal("the old timer destroyed the re-created session")
	}
}

func TestCloseWaitsForCreates(t *testing.T) {
	srv, d, c := setup(t, 5, 5)
	release := slowCreates(d)
	defer release()
	created := make(chan error, 1)
	go func() { _, err := c.Create(t.Context(), req("s1", time.Hour)); created <- err }()
	eventually(t, func() bool { return d.inFlight() == 1 })
	closed := make(chan error, 1)
	go func() { closed <- srv.Close(t.Context()) }()
	eventually(t, func() bool { srv.mu.Lock(); defer srv.mu.Unlock(); return srv.closing })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second) // a create let through would hang in the slow driver
	defer cancel()
	if _, err := c.Create(ctx, req("s2", time.Hour)); status.Code(err) != codes.Unavailable {
		t.Fatalf("create while closing: %v", err)
	}
	select {
	case <-closed:
		t.Fatal("close returned with a create in flight")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if err := srv.DestroyAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-created; err != nil {
		t.Fatal(err)
	}
	if _, _, _, live := counts(srv, d); live != 0 {
		t.Fatalf("live %d after close and DestroyAll", live)
	}
}

func TestDestroyLockHonorsCtx(t *testing.T) {
	srv, d, c := setup(t, 5, 5)
	release := slowCreates(d)
	defer release()
	created := make(chan error, 1)
	go func() { _, err := c.Create(t.Context(), req("s1", time.Hour)); created <- err }()
	eventually(t, func() bool { return d.inFlight() == 1 })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := srv.Destroy(ctx, &pb.DestroyRequest{SessionId: "s1"}); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("destroy on a held id: %v", err)
	}
	if el := time.Since(start); el > time.Second {
		t.Fatalf("destroy took %v", el)
	}
	release()
	if err := <-created; err != nil {
		t.Fatal(err)
	}
	if n, r, l, live := counts(srv, d); n != 1 || r != 0 || l != 0 || live != 1 {
		t.Fatalf("sessions %d, reserved %d, id locks %d, live %d", n, r, l, live)
	}
}
