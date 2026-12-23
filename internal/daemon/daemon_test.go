package daemon

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ursus161/shellcamp/internal/sandbox/fake"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

func TestRing(t *testing.T) {
	r := newRing(8)
	r.Write([]byte("abcde"))
	r.Write([]byte("fghij"))
	if got, next, _ := r.read(0); string(got) != "cdefghij" || next != 10 {
		t.Fatalf("after wrap read(0) = %q, %d", got, next)
	}
	got, off, wait := r.read(9)
	if string(got) != "j" {
		t.Fatalf("read(9) = %q", got)
	}
	go r.Write([]byte("0123456789abcdefXYZ")) // more than fits
	select {
	case <-wait:
	case <-time.After(time.Second):
		t.Fatal("write did not notify")
	}
	if got, next, _ := r.read(off); string(got) != "bcdefXYZ" || next != 29 {
		t.Fatalf("big write read = %q, %d", got, next)
	}
}

// setup serves a Server on a socket and creates the given sessions.
func setup(t *testing.T, maxSessions, maxStarting int, ids ...string) (*Server, *fake.Driver, pb.SandboxServiceClient) {
	d := &fake.Driver{}
	srv := New(d, maxSessions, maxStarting)
	lis, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	pb.RegisterSandboxServiceServer(gs, srv)
	go gs.Serve(lis)
	t.Cleanup(func() { go gs.Stop() }) // waits for creates, and a failed test leaves them hanging
	conn, err := grpc.NewClient("unix:"+lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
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
	d.In, d.Out = make(chan struct{}, 100), make(chan struct{}) // the next ones wait for close(d.Out)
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

func attach(t *testing.T, c pb.SandboxServiceClient, mode pb.AttachMode) (st pb.SandboxService_AttachClient, typ func(string)) {
	st, err := c.Attach(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Start{Start: &pb.AttachStart{SessionId: "s1", Mode: mode}}})
	return st, func(s string) { st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: []byte(s)}}) }
}

// ends reads a terminal to its end and compares all of it.
func ends(t *testing.T, st pb.SandboxService_AttachClient, output string, reason pb.EndReason, code int32) {
	t.Helper()
	var got string
	for {
		m, err := st.Recv()
		if err != nil {
			t.Fatalf("after %q: %v", got, err)
		}
		if e := m.GetEnd(); e != nil {
			if got != output || e.Reason != reason || e.ExitCode != code {
				t.Fatalf("%q, then %v", got, e)
			}
			return
		}
		got += string(m.GetData())
	}
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	for range 200 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition never held")
}

func TestAttach(t *testing.T) {
	_, _, c := setup(t, 5, 5, "s1")
	rw, typ := attach(t, c, pb.AttachMode_ATTACH_MODE_RW)
	typ("old ")
	rw.Recv() // it is in the scrollback now
	ro, evil := attach(t, c, pb.AttachMode_ATTACH_MODE_RO)
	evil("evil")
	time.Sleep(100 * time.Millisecond) // for it to land, if it is wrongly forwarded
	typ("new")
	typ("exit")
	ends(t, ro, "old new", pb.EndReason_END_REASON_EXIT, 3)
	late, _ := attach(t, c, pb.AttachMode_ATTACH_MODE_RO)
	ends(t, late, "old new", pb.EndReason_END_REASON_EXIT, 3)
}

func TestDeadline(t *testing.T) {
	_, d, c := setup(t, 5, 5)
	close(d.Out)
	if _, err := c.Create(t.Context(), req("s1", 300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	st, _ := attach(t, c, pb.AttachMode_ATTACH_MODE_RW)
	ends(t, st, "", pb.EndReason_END_REASON_EXPIRED, 0)
	eventually(t, func() bool { return d.Has() })
}

// create starts n creates, s1 the first, and returns their status codes.
func create(t *testing.T, c pb.SandboxServiceClient, n int) chan codes.Code {
	got := make(chan codes.Code, n)
	for i := range n {
		go func() {
			_, err := c.Create(t.Context(), req(fmt.Sprint("s", i+1), time.Hour))
			got <- status.Code(err)
		}()
	}
	return got
}

// settled fails unless n sessions and n sandboxes exist and no slot or id lock is held.
func settled(t *testing.T, srv *Server, d *fake.Driver, n int) {
	t.Helper()
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if live, _ := d.List(t.Context()); len(srv.sessions) != n || srv.reserved != 0 || len(srv.ids) != 0 || len(live) != n {
		t.Fatalf("sessions %d, reserved %d, id locks %d, live %d; want %d", len(srv.sessions), srv.reserved, len(srv.ids), len(live), n)
	}
}

func TestCreate(t *testing.T) {
	srv, d, c := setup(t, 5, 3)
	for want, l := range map[codes.Code]*pb.Limits{
		codes.InvalidArgument:   {MemoryMb: 64, CpuMillis: 500}, // 0 is unlimited on docker
		codes.ResourceExhausted: {MemoryMb: 1 << 30, CpuMillis: 1, Pids: 1},
	} {
		r := req("s", time.Hour)
		r.Limits = l
		if _, err := c.Create(t.Context(), r); status.Code(err) != want {
			t.Errorf("limits %v: %v", l, err)
		}
	}
	burst := create(t, c, 20)
	for range 15 { // refused while the others are still starting
		if code := <-burst; code != codes.ResourceExhausted {
			t.Fatal(code)
		}
	}
	time.Sleep(50 * time.Millisecond) // a fourth start would show up here
	if len(d.In) != 3 {
		t.Fatalf("%d starts at once, want 3", len(d.In))
	}
	close(d.Out)
	for range 5 {
		if code := <-burst; code != codes.OK {
			t.Fatal(code)
		}
	}
	settled(t, srv, d, 5)
}

func TestDestroyDuringCreate(t *testing.T) {
	srv, d, c := setup(t, 5, 5, "other")
	destroy := func(id string, timeout time.Duration) codes.Code {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		_, err := srv.Destroy(ctx, &pb.DestroyRequest{SessionId: id})
		return status.Code(err)
	}
	created := create(t, c, 1)
	<-d.In
	if code := destroy("other", time.Second); code != codes.OK {
		t.Fatalf("another session: %v", code)
	}
	if code := destroy("s1", 50*time.Millisecond); code != codes.DeadlineExceeded {
		t.Fatalf("the one starting: %v", code)
	}
	time.AfterFunc(50*time.Millisecond, func() { close(d.Out) })
	if code := cmp.Or(destroy("s1", time.Minute), <-created); code != codes.OK {
		t.Fatal(code)
	}
	settled(t, srv, d, 0)
}

func TestExpireSparesRecreated(t *testing.T) {
	srv, d, c := setup(t, 5, 5)
	close(d.Out)
	if _, err := c.Create(t.Context(), req("s1", 200*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	unlock, err := srv.lock(t.Context(), "s1") // a destroy holding the id while the deadline passes
	if err != nil {
		t.Fatal(err)
	}
	users := func() int { srv.mu.Lock(); defer srv.mu.Unlock(); return cmp.Or(srv.ids["s1"], &idLock{}).users }
	eventually(t, func() bool { return users() == 2 }) // the fired timer waits for the id
	// the destroy drops the old one and a Create re-makes s1, all before the timer gets the id
	fresh := &session{}
	srv.mu.Lock()
	srv.sessions["s1"] = fresh
	srv.mu.Unlock()
	unlock()
	eventually(t, func() bool { return users() == 0 })
	if got, _ := srv.get("s1"); got != fresh || !d.Has("s1") {
		t.Fatal("the old timer destroyed the re-created session")
	}
}

func TestCloseWaitsForCreates(t *testing.T) {
	srv, d, c := setup(t, 5, 5)
	created := create(t, c, 1)
	<-d.In
	closed := make(chan struct{})
	go func() { srv.Close(); close(closed) }()
	eventually(t, func() bool { srv.mu.Lock(); defer srv.mu.Unlock(); return srv.closing })
	if _, err := c.Create(t.Context(), req("s2", time.Hour)); status.Code(err) != codes.Unavailable {
		t.Fatalf("create while closing: %v", err)
	}
	select {
	case <-closed:
		t.Fatal("close returned with a create in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(d.Out)
	<-closed
	if err := srv.DestroyAll(t.Context()); err != nil || <-created != codes.OK {
		t.Fatal(err)
	}
	settled(t, srv, d, 0)
}
