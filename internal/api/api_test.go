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

// fakeDaemon echoes keystrokes, answers a resize with cols "r"s, and ends the shell on "exit".
type fakeDaemon struct {
	pb.UnimplementedSandboxServiceServer
	starts chan *pb.AttachStart
	hold   chan struct{} // when set, Create sends on it, then waits for a receive

	stats     []*pb.StatsResponse // nil: Stats is unimplemented, as on the native driver
	list      []string
	destroyed []string // Destroy calls come one at a time in every test
}

func (f *fakeDaemon) Stats(_ *pb.StatsRequest, st grpc.ServerStreamingServer[pb.StatsResponse]) error {
	if f.stats == nil {
		return status.Error(codes.Unimplemented, "no stats")
	}
	for _, m := range f.stats {
		st.Send(m)
	}
	<-st.Context().Done()
	return nil
}

func (f *fakeDaemon) List(context.Context, *pb.ListRequest) (*pb.ListResponse, error) {
	return &pb.ListResponse{SessionIds: f.list}, nil
}

func (f *fakeDaemon) Create(context.Context, *pb.CreateRequest) (*pb.CreateResponse, error) {
	if f.hold != nil {
		f.hold <- struct{}{}
		<-f.hold
	}
	return &pb.CreateResponse{}, nil
}

func (f *fakeDaemon) Destroy(_ context.Context, req *pb.DestroyRequest) (*pb.DestroyResponse, error) {
	f.destroyed = append(f.destroyed, req.SessionId)
	return &pb.DestroyResponse{}, nil
}

func (f *fakeDaemon) Attach(st grpc.BidiStreamingServer[pb.AttachRequest, pb.AttachResponse]) error {
	for {
		req, err := st.Recv()
		if err != nil {
			return err
		}
		out := req.GetData()
		switch {
		case req.GetStart() != nil:
			f.starts <- req.GetStart()
			continue
		case req.GetResize() != nil:
			out = []byte(strings.Repeat("r", int(req.GetResize().Cols)))
		case string(out) == "exit":
			return st.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_End{End: &pb.AttachEnd{Reason: pb.EndReason_END_REASON_EXIT, ExitCode: 3}}})
		}
		st.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_Data{Data: out}})
	}
}

// serve runs api in front of f over bufconn.
func serve(t *testing.T, f *fakeDaemon) (*Server, string) {
	gin.SetMode(gin.TestMode)
	if f.starts == nil {
		f.starts = make(chan *pb.AttachStart, 1)
	}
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
	return s, srv.URL
}

// post returns the string field of the JSON answer, failing on any non-2xx.
func post(t *testing.T, url, field string) string {
	t.Helper()
	resp, err := http.Post(url, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("POST %s: %s", url, resp.Status)
	}
	var m map[string]string
	json.NewDecoder(resp.Body).Decode(&m)
	return m[field]
}

func TestTerminal(t *testing.T) {
	f := &fakeDaemon{}
	s, url := serve(t, f)
	ctx := t.Context()

	id := post(t, url+"/api/v1/labs/1/sessions", "id")
	if again := post(t, url+"/api/v1/labs/1/sessions", "id"); again != id {
		t.Fatalf("second create gave %q, want the active %q", again, id)
	}
	issue := func() string { return post(t, url+"/api/v1/sessions/"+id+"/ticket", "ticket") }
	wsURL := "ws" + strings.TrimPrefix(url, "http") + "/api/v1/sessions/" + id + "/terminal?cols=100&rows=30&ticket="
	evil := &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"http://evil.example"}}}
	dials := []struct {
		url  string
		opts *websocket.DialOptions
	}{
		{wsURL + issue(), evil},
		{strings.Replace(wsURL, id, "other", 1) + issue(), nil},
		{wsURL + "old", nil},
	}
	s.tickets.Store("old", ticket{session: id, exp: time.Now().Add(-time.Second)}) // after the issues, which prune it
	for _, bad := range dials {
		if _, _, err := websocket.Dial(ctx, bad.url, bad.opts); err == nil {
			t.Fatalf("%s accepted", bad.url)
		}
	}
	k := issue()
	ws, _, err := websocket.Dial(ctx, wsURL+k, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, _, err := websocket.Dial(ctx, wsURL+k, nil); err == nil {
		t.Fatal("ticket reused")
	}

	if s := <-f.starts; s.SessionId != id || s.Mode != pb.AttachMode_ATTACH_MODE_RW || s.Cols != 100 || s.Rows != 30 {
		t.Fatalf("start = %v", s)
	}
	ws.SetReadLimit(1 << 20)
	paste := strings.Repeat("x", 100<<10)
	for _, c := range []struct {
		typ      websocket.MessageType
		in, want string
	}{
		{websocket.MessageBinary, "ls\r", "ls\r"},
		{websocket.MessageText, `{"type":"resize","cols":4,"rows":2}`, "rrrr"},
		{websocket.MessageBinary, paste, paste},
		{websocket.MessageBinary, "exit", `{"exit_code":3,"reason":"exit","type":"end"}` + "\n"},
	} {
		ws.Write(ctx, c.typ, []byte(c.in))
		typ, p, err := ws.Read(ctx)
		if err != nil || (typ == websocket.MessageText) != (c.in == "exit") || string(p) != c.want {
			t.Fatalf("after %.20q: read %v %.40q %v, want %.40q", c.in, typ, p, err, c.want)
		}
	}
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("after end: %v", err)
	}
	if post(t, url+"/api/v1/labs/1/sessions", "id") == id {
		t.Fatal("ended session handed out again")
	}
}

func TestStats(t *testing.T) {
	_, url := serve(t, &fakeDaemon{stats: []*pb.StatsResponse{
		{CpuUsageUsec: 1500, MemoryBytes: 4 << 20, Pids: 3},
		{CpuUsageUsec: 2500, MemoryBytes: 5 << 20, Pids: 4},
	}})
	id := post(t, url+"/api/v1/labs/1/sessions", "id")
	k := post(t, url+"/api/v1/sessions/"+id+"/ticket", "ticket")
	ws, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(url, "http")+"/api/v1/sessions/"+id+"/terminal?ticket="+k, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	for _, want := range []string{
		`{"cpu_usec":1500,"memory_bytes":4194304,"pids":3,"type":"stats"}`,
		`{"cpu_usec":2500,"memory_bytes":5242880,"pids":4,"type":"stats"}`,
	} {
		typ, p, err := ws.Read(t.Context())
		if err != nil || typ != websocket.MessageText || strings.TrimSpace(string(p)) != want {
			t.Fatalf("read = %v %q %v, want %s", typ, p, err, want)
		}
	}
}

func TestCreateHangUp(t *testing.T) {
	f := &fakeDaemon{hold: make(chan struct{})}
	s, url := serve(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url+"/api/v1/labs/1/sessions", nil)
	done := make(chan struct{})
	go func() { http.DefaultClient.Do(req); close(done) }()
	<-f.hold
	cancel()
	<-done
	f.hold <- struct{}{}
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
	f := &fakeDaemon{}
	s, _ := serve(t, f)
	pass := func(adopt bool, list []string, want ...string) {
		t.Helper()
		f.list = list
		if err := s.Reconcile(t.Context(), adopt); err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(s.sessions)); !slices.Equal(got, want) {
			t.Fatalf("list %v: sessions = %v, want %v", list, got, want)
		}
	}
	pass(true, []string{"a", "b"}, "a", "b") // adopted after an api restart, not destroyed
	s.sessions["expired"] = session{deadline: time.Now().Add(-time.Second)}
	pass(false, []string{"a", "expired", "orphan"}, "a", "b") // b missed once: kept
	if slices.Sort(f.destroyed); !slices.Equal(f.destroyed, []string{"expired", "orphan"}) {
		t.Fatalf("destroyed = %v, want expired and orphan", f.destroyed)
	}
	pass(false, []string{"a", "b"}, "a", "b") // back: misses reset, not an orphan
	pass(false, []string{"a"}, "a", "b")
	pass(false, []string{"a"}, "a") // second miss in a row
	if len(f.destroyed) != 2 {
		t.Fatalf("destroyed = %v, want only expired and orphan", f.destroyed)
	}
}

func TestLoopbackHost(t *testing.T) {
	_, url := serve(t, &fakeDaemon{})
	for host, want := range map[string]int{
		"localhost:8080":   http.StatusNotFound, // past the check, unknown session
		"127.0.0.1":        http.StatusNotFound,
		"[::1]:8080":       http.StatusNotFound,
		"evil.example":     http.StatusForbidden,
		"evil.example:80":  http.StatusForbidden,
		"localhost.evil.x": http.StatusForbidden,
	} {
		req, _ := http.NewRequest(http.MethodPost, url+"/api/v1/sessions/x/ticket", nil)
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
