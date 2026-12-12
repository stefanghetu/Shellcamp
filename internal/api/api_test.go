package api

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

func TestTickets(t *testing.T) {
	ts := newTickets()
	k := ts.issue("s1")
	if ts.take(k, "s2") {
		t.Fatal("ticket accepted for another session")
	}
	k = ts.issue("s1")
	if !ts.take(k, "s1") {
		t.Fatal("fresh ticket rejected")
	}
	if ts.take(k, "s1") {
		t.Fatal("ticket accepted twice")
	}
	k = ts.issue("s1")
	ts.m[k] = ticket{session: "s1", exp: time.Now().Add(-time.Second)}
	if ts.take(k, "s1") {
		t.Fatal("expired ticket accepted")
	}
}

// fakeDaemon echoes keystrokes, reports the start and the resize, then ends the shell on "exit".
type fakeDaemon struct {
	pb.UnimplementedSandboxServiceServer
	starts   chan *pb.AttachStart
	slow     chan struct{} // when set, Create reports on creating and waits for it to close
	creating chan struct{}

	stats     []*pb.StatsResponse // nil: Stats is unimplemented, as on the native driver
	list      []string
	mu        sync.Mutex
	destroyed []string
}

func (f *fakeDaemon) Stats(_ *pb.StatsRequest, st grpc.ServerStreamingServer[pb.StatsResponse]) error {
	if f.stats == nil {
		return status.Error(codes.Unimplemented, "no stats")
	}
	for _, m := range f.stats {
		if err := st.Send(m); err != nil {
			return err
		}
	}
	<-st.Context().Done()
	return nil
}

func (f *fakeDaemon) List(context.Context, *pb.ListRequest) (*pb.ListResponse, error) {
	return &pb.ListResponse{SessionIds: f.list}, nil
}

func (f *fakeDaemon) Create(ctx context.Context, _ *pb.CreateRequest) (*pb.CreateResponse, error) {
	if f.slow != nil {
		f.creating <- struct{}{}
		select {
		case <-f.slow:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &pb.CreateResponse{}, nil
}

func (f *fakeDaemon) Destroy(_ context.Context, req *pb.DestroyRequest) (*pb.DestroyResponse, error) {
	f.mu.Lock()
	f.destroyed = append(f.destroyed, req.SessionId)
	f.mu.Unlock()
	return &pb.DestroyResponse{}, nil
}

func (f *fakeDaemon) Attach(st grpc.BidiStreamingServer[pb.AttachRequest, pb.AttachResponse]) error {
	req, err := st.Recv()
	if err != nil {
		return err
	}
	f.starts <- req.GetStart()
	for {
		req, err := st.Recv()
		if err != nil {
			return err
		}
		var out []byte
		if r := req.GetResize(); r != nil {
			out = []byte(strings.Repeat("r", int(r.Cols)))
		} else if string(req.GetData()) == "exit" {
			return st.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_End{End: &pb.AttachEnd{Reason: pb.EndReason_END_REASON_EXIT, ExitCode: 3}}})
		} else {
			out = req.GetData()
		}
		if err := st.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_Data{Data: out}}); err != nil {
			return err
		}
	}
}

func post(t *testing.T, url string, into any) {
	resp, err := http.Post(url, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("POST %s: %s", url, resp.Status)
	}
	json.NewDecoder(resp.Body).Decode(into)
}

// serve runs api in front of f over bufconn.
func serve(t *testing.T, f pb.SandboxServiceServer) (*Server, *httptest.Server) {
	gin.SetMode(gin.TestMode)
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	pb.RegisterSandboxServiceServer(gs, f)
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	s := New(pb.NewSandboxServiceClient(conn))
	srv := httptest.NewServer(s.Handler(nil))
	t.Cleanup(srv.Close)
	return s, srv
}

func TestTerminal(t *testing.T) {
	f := &fakeDaemon{starts: make(chan *pb.AttachStart, 1)}
	_, srv := serve(t, f)
	ctx := t.Context()

	var sess struct{ ID string }
	post(t, srv.URL+"/api/v1/labs/1/sessions", &sess)
	var again struct{ ID string }
	post(t, srv.URL+"/api/v1/labs/1/sessions", &again)
	if again.ID != sess.ID {
		t.Fatalf("second create gave %q, want the active %q", again.ID, sess.ID)
	}
	var tk struct{ Ticket string }
	post(t, srv.URL+"/api/v1/sessions/"+sess.ID+"/ticket", &tk)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/sessions/" + sess.ID + "/terminal?cols=100&rows=30&ticket="
	if _, _, err := websocket.Dial(ctx, wsURL+tk.Ticket, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"http://evil.example"}}}); err == nil {
		t.Fatal("cross-origin upgrade accepted")
	}
	post(t, srv.URL+"/api/v1/sessions/"+sess.ID+"/ticket", &tk) // the rejected dial used the last one up
	ws, _, err := websocket.Dial(ctx, wsURL+tk.Ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, _, err := websocket.Dial(ctx, wsURL+tk.Ticket, nil); err == nil {
		t.Fatal("ticket reused")
	}

	if s := <-f.starts; s.SessionId != sess.ID || s.Mode != pb.AttachMode_ATTACH_MODE_RW || s.Cols != 100 || s.Rows != 30 {
		t.Fatalf("start = %v", s)
	}
	expect := func(typ websocket.MessageType, want string) {
		t.Helper()
		got, p, err := ws.Read(ctx)
		if err != nil || got != typ || string(p) != want {
			t.Fatalf("read = %v %q %v, want %v %q", got, p, err, typ, want)
		}
	}
	ws.Write(ctx, websocket.MessageBinary, []byte("ls\r"))
	expect(websocket.MessageBinary, "ls\r")
	ws.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":4,"rows":2}`))
	expect(websocket.MessageBinary, "rrrr")
	ws.SetReadLimit(1 << 20)
	paste := strings.Repeat("x", 100<<10)
	ws.Write(ctx, websocket.MessageBinary, []byte(paste))
	expect(websocket.MessageBinary, paste)
	ws.Write(ctx, websocket.MessageBinary, []byte("exit"))
	expect(websocket.MessageText, `{"exit_code":3,"reason":"exit","type":"end"}`+"\n")
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("after end: %v", err)
	}

	post(t, srv.URL+"/api/v1/labs/1/sessions", &again)
	if again.ID == sess.ID {
		t.Fatal("ended session handed out again")
	}
}

func TestCreateHangUp(t *testing.T) {
	f := &fakeDaemon{slow: make(chan struct{}), creating: make(chan struct{})}
	s, srv := serve(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/labs/1/sessions", nil)
	done := make(chan error)
	go func() {
		_, err := http.DefaultClient.Do(req)
		done <- err
	}()
	<-f.creating
	cancel()
	<-done
	close(f.slow)
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		n := len(s.sessions)
		s.mu.Unlock()
		if n == 1 {
			return
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("sandbox created but not recorded after the client hung up")
		}
	}
}

func TestReconcile(t *testing.T) {
	f := &fakeDaemon{list: []string{"both", "expired", "orphan"}}
	s, _ := serve(t, f)
	later := time.Now().Add(time.Hour)
	s.sessions = map[string]session{
		"both":    {user: devUser, deadline: later},
		"expired": {user: devUser, deadline: time.Now().Add(-time.Second)},
		"lost":    {user: devUser, deadline: later},
	}
	pass := func(list []string, want ...string) {
		t.Helper()
		f.list = list
		if err := s.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := slices.Sorted(maps.Keys(s.sessions))
		if !slices.Equal(got, want) {
			t.Fatalf("list %v: sessions = %v, want %v", list, got, want)
		}
	}
	pass([]string{"both", "expired", "orphan"}, "both", "lost") // lost missed once: kept
	slices.Sort(f.destroyed)
	if !slices.Equal(f.destroyed, []string{"expired", "orphan"}) {
		t.Fatalf("destroyed = %v, want expired and orphan", f.destroyed)
	}
	pass([]string{"both", "lost"}, "both", "lost") // back: misses reset, not an orphan
	pass([]string{"both"}, "both", "lost")
	pass([]string{"both"}, "both") // second miss in a row
	if len(f.destroyed) != 2 {
		t.Fatalf("destroyed = %v, want only expired and orphan", f.destroyed)
	}
}

func TestAdopt(t *testing.T) {
	f := &fakeDaemon{list: []string{"a", "b"}}
	s, _ := serve(t, f)
	if err := s.Adopt(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !s.owned("a", devUser) || !s.owned("b", devUser) {
		t.Fatalf("sessions = %v, want a and b owned by %s", s.sessions, devUser)
	}
	if err := s.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.destroyed) != 0 || len(s.sessions) != 2 {
		t.Fatalf("after reconcile: destroyed %v, sessions %v", f.destroyed, s.sessions)
	}
}

func TestLoopbackHost(t *testing.T) {
	_, srv := serve(t, &fakeDaemon{})
	for host, want := range map[string]int{
		"localhost:8080":   http.StatusNotFound, // past the check, unknown session
		"127.0.0.1":        http.StatusNotFound,
		"[::1]:8080":       http.StatusNotFound,
		"evil.example":     http.StatusForbidden,
		"evil.example:80":  http.StatusForbidden,
		"localhost.evil.x": http.StatusForbidden,
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/sessions/x/ticket", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("Host %s: %s, want %d", host, resp.Status, want)
		}
	}
}

func TestStats(t *testing.T) {
	f := &fakeDaemon{starts: make(chan *pb.AttachStart, 1), stats: []*pb.StatsResponse{
		{CpuUsageUsec: 1500, MemoryBytes: 4 << 20, Pids: 3},
		{CpuUsageUsec: 2500, MemoryBytes: 5 << 20, Pids: 4},
	}}
	_, srv := serve(t, f)
	ctx := t.Context()
	var sess struct{ ID string }
	post(t, srv.URL+"/api/v1/labs/1/sessions", &sess)
	var tk struct{ Ticket string }
	post(t, srv.URL+"/api/v1/sessions/"+sess.ID+"/ticket", &tk)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/sessions/"+sess.ID+"/terminal?ticket="+tk.Ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	for _, want := range []string{
		`{"cpu_usec":1500,"memory_bytes":4194304,"pids":3,"type":"stats"}`,
		`{"cpu_usec":2500,"memory_bytes":5242880,"pids":4,"type":"stats"}`,
	} {
		typ, p, err := ws.Read(ctx)
		if err != nil || typ != websocket.MessageText || strings.TrimSpace(string(p)) != want {
			t.Fatalf("read = %v %q %v, want %s", typ, p, err, want)
		}
	}
}
