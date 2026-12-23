package session

import (
	"context"
	"encoding/json"
	"fmt"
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
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/api"
	"github.com/ursus161/shellcamp/internal/testdb"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

// fakeDaemon echoes keystrokes, answers a resize with cols "r"s, and ends the
// shell on "exit". A check passes on the file /ok; a script always does.
type fakeDaemon struct {
	pb.UnimplementedSandboxServiceServer
	in    chan struct{} // when set, Create sends on it, then waits for out
	out   chan struct{}
	fail  error               // what Create answers
	stats []*pb.StatsResponse // nil: Stats is unimplemented, as on the native driver

	starts  chan *pb.AttachStart
	mu      sync.Mutex
	boxes   map[string]chan struct{} // closed on Destroy
	created *pb.CreateRequest        // the last one
}

func (f *fakeDaemon) Create(_ context.Context, req *pb.CreateRequest) (*pb.CreateResponse, error) {
	if f.in != nil {
		f.in <- struct{}{}
		<-f.out
	}
	if f.fail != nil {
		return nil, f.fail
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = req
	if f.boxes[req.SessionId] == nil {
		f.boxes[req.SessionId] = make(chan struct{})
	}
	return &pb.CreateResponse{}, nil
}

func (f *fakeDaemon) Destroy(_ context.Context, req *pb.DestroyRequest) (*pb.DestroyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if box := f.boxes[req.SessionId]; box != nil {
		close(box)
		delete(f.boxes, req.SessionId)
	}
	return &pb.DestroyResponse{}, nil
}

func (f *fakeDaemon) List(context.Context, *pb.ListRequest) (*pb.ListResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := &pb.ListResponse{}
	for id := range f.boxes {
		res.SessionIds = append(res.SessionIds, id)
	}
	return res, nil
}

// has reports whether these are all the sandboxes there are.
func (f *fakeDaemon) has(ids ...string) bool {
	res, _ := f.List(nil, nil)
	slices.Sort(ids)
	return slices.Equal(slices.Sorted(slices.Values(res.SessionIds)), ids)
}

// set makes the daemon have exactly these sandboxes.
func (f *fakeDaemon) set(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boxes = map[string]chan struct{}{}
	for _, id := range ids {
		f.boxes[id] = make(chan struct{})
	}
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

func (f *fakeDaemon) Check(_ context.Context, req *pb.CheckRequest) (*pb.CheckResponse, error) {
	res := &pb.CheckResponse{}
	for _, c := range req.Checks {
		r := &pb.CheckResult{Passed: c.GetScript() != nil || c.GetFileExists().GetPath() == "/ok", Untrusted: c.GetScript() != nil}
		if !r.Passed {
			r.Message = "nope"
		}
		res.Results = append(res.Results, r)
	}
	return res, nil
}

func (f *fakeDaemon) Attach(st grpc.BidiStreamingServer[pb.AttachRequest, pb.AttachResponse]) error {
	req, err := st.Recv()
	if err != nil {
		return err
	}
	f.mu.Lock()
	box := f.boxes[req.GetStart().SessionId]
	f.mu.Unlock()
	if box == nil {
		return status.Error(codes.NotFound, "unknown session")
	}
	f.starts <- req.GetStart()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			req, err := st.Recv()
			if err != nil {
				return
			}
			out := req.GetData()
			if r := req.GetResize(); r != nil {
				out = []byte(strings.Repeat("r", int(r.Cols)))
			}
			if string(out) == "exit" {
				st.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_End{End: &pb.AttachEnd{Reason: pb.EndReason_END_REASON_EXIT, ExitCode: 3}}})
				return
			}
			st.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_Data{Data: out}})
		}
	}()
	select {
	case <-done:
		return nil
	case <-box:
		return st.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_End{End: &pb.AttachEnd{Reason: pb.EndReason_END_REASON_DESTROYED}}})
	}
}

// Users: tess owns the classroom of lab class, carl teaches in it and ann is a student.
const (
	guest = iota
	ann
	bob
	tess
	carl
	root // admin
)

// Labs. Steps 1-4 are of pub, 5 of class.
const (
	pub = iota + 1
	class
	draft // by ann
	archived
	unready
	layered
)

type world struct {
	*testing.T
	f   *fakeDaemon
	s   *Service
	url string
}

func setup(t *testing.T, f *fakeDaemon) *world {
	db := testdb.New(t)
	if err := db.Exec(`
		INSERT INTO users (username, email, password_hash, role) VALUES
			('ann', 'a@x', '!', 'member'), ('bob', 'b@x', '!', 'member'), ('tess', 't@x', '!', 'member'), ('carl', 'c@x', '!', 'member'), ('root', 'r@x', '!', 'admin');
		INSERT INTO categories (slug, name) VALUES ('basics', 'Basics');
		INSERT INTO images (slug, version, rootfs_path, status) VALUES ('alpine', '1', '/', 'ready'), ('new', '1', '/', 'building');
		INSERT INTO images (slug, version, rootfs_path, status, base_image_id) VALUES ('top-syslab', '2', '/', 'ready', 1);
		INSERT INTO labs (slug, title, category_id, image_id, author_id, status, published_at) VALUES
			('pub', 'Pub', 1, 1, 1, 'published', now()), ('class', 'Class', 1, 1, 3, 'published', now()), ('draft', 'Draft', 1, 1, 1, 'draft', NULL),
			('archived', 'Archived', 1, 1, 1, 'archived', now()), ('unready', 'Unready', 1, 2, 1, 'published', now()), ('layered', 'Layered', 1, 3, 1, 'published', now());
		INSERT INTO lab_steps (lab_id, step_number, title, check_spec) VALUES
			(1, 1, 'file',   '{"checks": [{"fileExists": {"path": "/ok"}}]}'),
			(1, 2, 'script', '{"checks": [{"fileExists": {"path": "/ok"}}, {"script": {"source": "true"}}]}'),
			(1, 3, 'fails',  '{"checks": [{"fileExists": {"path": "/ok"}}, {"fileExists": {"path": "/no"}}]}'),
			(1, 4, 'broken', '{"type": "command", "run": "true"}'),
			(2, 1, 'one',    '{"checks": [{"fileExists": {"path": "/ok"}}]}');
		INSERT INTO classrooms (owner_id, name, join_code) VALUES (3, 'OS', 'x');
		INSERT INTO classroom_labs (classroom_id, lab_id) VALUES (1, 2);
		INSERT INTO classroom_members (classroom_id, user_id, role) VALUES (1, 1, 'student'), (1, 4, 'teacher')`).Error; err != nil {
		t.Fatal(err)
	}

	f.set()
	f.starts = make(chan *pb.AttachStart, 10)
	w := serve(t, db, f)
	w.f = f
	return w
}

// serve puts the session routes on top of a daemon.
func serve(t *testing.T, db *gorm.DB, daemon pb.SandboxServiceServer) *world {
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	pb.RegisterSandboxServiceServer(gs, daemon)
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	s := NewService(db, pb.NewSandboxServiceClient(conn))
	who := func(c *gin.Context) (a Actor) {
		fmt.Sscan(c.GetHeader("X-User"), &a.ID)
		a.Admin = a.ID == root
		return a
	}
	gin.SetMode(gin.TestMode)
	srv := httptest.NewServer(api.Handler([]string{"127.0.0.1"}, nil, NewHandler(s, who).Register))
	t.Cleanup(srv.Close)
	return &world{t, nil, s, srv.URL}
}

// reply is any answer of the session routes.
type reply struct {
	Session
	verdict
	Code       int
	Location   string
	Ticket     string
	Mode       string
	Sessions   []Session
	NextCursor string `json:"next_cursor"`
	SessionID  string `json:"session_id"`
	Error      string
}

func (w *world) try(ctx context.Context, who int, method, path string) (r reply) {
	req, _ := http.NewRequestWithContext(ctx, method, w.url+"/api/v1"+path, nil)
	req.Header.Set("X-User", fmt.Sprint(who))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return r // Code 0
	}
	defer resp.Body.Close()
	json.NewDecoder(resp.Body).Decode(&r)
	r.Code, r.Location = resp.StatusCode, resp.Header.Get("Location")
	return r
}

// call fails the test unless the answer has the wanted status.
func (w *world) call(want, who int, method, path string) reply {
	w.Helper()
	r := w.try(w.Context(), who, method, path)
	if r.Code != want {
		w.Fatalf("user %d %s %s = %d %s, want %d", who, method, path, r.Code, r.Error, want)
	}
	return r
}

func (w *world) start(who, lab int) string {
	w.Helper()
	return w.call(201, who, "POST", fmt.Sprintf("/labs/%d/sessions", lab)).ID
}

func (w *world) exec(sql string, args ...any) {
	w.Helper()
	if err := w.s.repo.db.Exec(sql, args...).Error; err != nil {
		w.Fatal(err)
	}
}

func (w *world) is(id, want string) {
	w.Helper()
	var got string
	if w.s.repo.db.Raw("SELECT state FROM sessions WHERE id = ?", id).Scan(&got); got != want {
		w.Fatalf("session %s is %q, want %q", id, got, want)
	}
}

func (w *world) reconcile() {
	w.Helper()
	if err := w.s.reconcile(w.Context()); err != nil {
		w.Fatal(err)
	}
}

func (w *world) eventually(what string, ok func() bool) {
	w.Helper()
	for start := time.Now(); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			w.Fatal("never: " + what)
		}
	}
}

func TestStart(t *testing.T) {
	f := &fakeDaemon{}
	w := setup(t, f)
	for _, c := range []struct {
		who  int
		lab  any
		want int
	}{
		{guest, pub, 401}, {bob, 999, 404}, {bob, "x", 404}, {bob, draft, 404}, {ann, archived, 404}, {bob, unready, 409},
	} {
		w.call(c.want, c.who, "POST", fmt.Sprintf("/labs/%v/sessions", c.lab))
	}
	if !f.has() {
		t.Fatal("a refused start made a sandbox")
	}
	w.start(ann, draft)
	w.start(root, draft)

	r := w.call(201, bob, "POST", "/labs/1/sessions")
	if r.Location != "/api/v1/sessions/"+r.ID || r.State != "running" || r.LabSlug != "pub" || r.Username != "bob" || len(r.Steps) != 4 {
		t.Fatalf("created %+v", r)
	}
	within := func(at time.Time, d time.Duration) bool {
		left := time.Until(at)
		return left > d-time.Minute && left <= d
	}
	if req := f.created; req.SessionId != r.ID || req.Image != "alpine:1" || len(req.BaseImages) != 0 || req.Profile != pb.Profile_PROFILE_UNSPECIFIED || !within(r.ExpiresAt, time.Hour) || !within(req.Deadline.AsTime(), 2*time.Hour) {
		t.Fatalf("session until %v, create = %v", r.ExpiresAt, req)
	}
	if again := w.call(200, bob, "POST", "/labs/1/sessions"); again.ID != r.ID {
		t.Fatalf("again = %s, want %s", again.ID, r.ID)
	}
	if e := w.call(409, bob, "POST", "/labs/2/sessions"); e.SessionID != r.ID {
		t.Fatalf("another lab: %+v", e)
	}
	w.exec("UPDATE sessions SET expires_at = now() - interval '1 second' WHERE id = ?", r.ID)
	w.start(bob, class) // the old one is over, reconciled or not
	w.is(r.ID, expired)

	w.start(carl, layered)
	if req := f.created; req.Image != "top-syslab:2" || !slices.Equal(req.BaseImages, []string{"alpine:1"}) || req.Profile != pb.Profile_PROFILE_SYSLAB {
		t.Fatalf("layered create = %v", req)
	}

	for want, err := range map[int]error{503: status.Error(codes.ResourceExhausted, ""), 502: status.Error(codes.Internal, "")} {
		f.fail = err
		w.call(want, tess, "POST", "/labs/1/sessions")
	}
	f.fail = nil
	w.start(tess, pub) // failures are not in the way
}

func TestStartParallel(t *testing.T) {
	f := &fakeDaemon{in: make(chan struct{}), out: make(chan struct{})}
	w := setup(t, f)
	const clicks = 20
	replies := make(chan reply, clicks)
	for i := range clicks { // two users, each on two labs at once
		go func() {
			replies <- w.try(t.Context(), []int{ann, bob}[i%2], "POST", fmt.Sprintf("/labs/%d/sessions", pub+i/2%2))
		}()
	}
	<-f.in // both users' creates are in the daemon together
	<-f.in
	got := map[int]int{}
	for range clicks - 2 { // the other clicks do not wait for them
		got[(<-replies).Code]++
	}
	f.out <- struct{}{}
	f.out <- struct{}{}
	got[(<-replies).Code]++
	got[(<-replies).Code]++
	if got[201] != 2 || got[200] != 8 || got[409] != 10 {
		t.Fatalf("answers = %v", got)
	}
}

// Whatever happens while a sandbox starts, it ends up with a live row or destroyed.
func TestStartInterrupted(t *testing.T) {
	f := &fakeDaemon{in: make(chan struct{}), out: make(chan struct{})}
	w := setup(t, f)
	interrupt := func(who int, how func(id string, hangUp func())) string {
		ctx, hangUp := context.WithCancel(t.Context())
		defer hangUp()
		done := make(chan struct{})
		go func() { w.try(ctx, who, "POST", "/labs/1/sessions"); close(done) }()
		<-f.in
		id := w.call(200, who, "GET", "/me/sessions").Sessions[0].ID
		w.call(409, who, "POST", "/sessions/"+id+"/ticket") // still starting
		how(id, hangUp)
		f.out <- struct{}{}
		<-done
		return id
	}
	id := interrupt(ann, func(_ string, hangUp func()) { hangUp() })
	w.eventually("running after the client hung up", func() bool { return w.call(200, ann, "GET", "/sessions/"+id).State == running })
	interrupt(bob, func(id string, _ func()) { w.call(204, bob, "DELETE", "/sessions/"+id) })
	interrupt(tess, func(string, func()) { w.exec("DELETE FROM users WHERE id = ?", tess) })
	if !f.has(id) {
		t.Fatal("a stopped start left its sandbox")
	}
}

func TestAccess(t *testing.T) {
	f := &fakeDaemon{}
	w := setup(t, f)
	id := w.start(ann, class)
	for _, c := range []struct {
		who                               int
		get, ticket, verify, extend, stop int
		mode                              string
	}{
		{guest, 401, 401, 401, 401, 401, ""},
		{bob, 404, 404, 404, 404, 404, ""},
		{tess, 200, 200, 403, 403, 403, "ro"}, // owns the classroom
		{carl, 200, 200, 403, 403, 403, "ro"}, // teaches in it
		{root, 200, 200, 403, 200, 0, "ro"},
		{ann, 200, 200, 200, 200, 204, "rw"},
		{ann, 200, 409, 409, 409, 204, ""}, // ended: there to read, nothing to use
		{root, 200, 409, 403, 409, 204, ""},
	} {
		w.call(c.get, c.who, "GET", "/sessions/"+id)
		if r := w.call(c.ticket, c.who, "POST", "/sessions/"+id+"/ticket"); r.Mode != c.mode {
			t.Fatalf("user %d mode = %q, want %q", c.who, r.Mode, c.mode)
		}
		w.call(c.verify, c.who, "POST", "/sessions/"+id+"/steps/5/verify")
		w.call(c.extend, c.who, "POST", "/sessions/"+id+"/extend")
		if c.stop != 0 {
			w.call(c.stop, c.who, "DELETE", "/sessions/"+id)
		}
	}
	w.is(id, stopped)
	if !f.has() {
		t.Fatal("the sandbox outlived its session")
	}
	w.call(404, root, "GET", "/sessions/x")
	w.call(404, tess, "GET", "/sessions/"+w.start(ann, pub))   // not a lab of the classroom
	w.call(404, tess, "GET", "/sessions/"+w.start(bob, class)) // not a student of it
	w.start(tess, class)
	w.exec("INSERT INTO classroom_members (classroom_id, user_id) VALUES (1, 2)") // now bob is
	w.call(401, guest, "GET", "/sessions")
	for who, want := range map[int]string{root: "tess bob ann", tess: "bob", carl: "bob", bob: ""} {
		var got []string
		for _, s := range w.call(200, who, "GET", "/sessions").Sessions {
			got = append(got, s.Username)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("user %d watches %q, want %q", who, got, want)
		}
	}
}

func TestExtend(t *testing.T) {
	w := setup(t, &fakeDaemon{})
	id := w.start(ann, pub)
	for _, want := range []time.Duration{75 * time.Minute, 90 * time.Minute} {
		if r := w.call(200, ann, "POST", "/sessions/"+id+"/extend"); r.ExpiresAt.Sub(*r.StartedAt) != want {
			t.Fatalf("life = %v, want %v", r.ExpiresAt.Sub(*r.StartedAt), want)
		}
	}
	w.call(409, ann, "POST", "/sessions/"+id+"/extend")
	w.exec("UPDATE sessions SET expires_at = now() - interval '1 second', started_at = now() - interval '1 hour'")
	w.call(409, ann, "POST", "/sessions/"+id+"/extend") // not back from the dead
}

func TestHistory(t *testing.T) {
	w := setup(t, &fakeDaemon{})
	if r := w.call(200, ann, "GET", "/me/sessions"); r.Sessions == nil {
		t.Fatal("an empty history is null")
	}
	w.start(bob, pub)
	var want, got []string
	for range 5 {
		id := w.start(ann, pub)
		w.call(204, ann, "DELETE", "/sessions/"+id)
		want = slices.Insert(want, 0, id)
	}
	for r := (reply{NextCursor: ""}); len(got) == 0 || r.NextCursor != ""; {
		r = w.call(200, ann, "GET", "/me/sessions?limit=2&cursor="+r.NextCursor)
		for _, s := range r.Sessions {
			got = append(got, s.ID)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("history = %v, want %v", got, want)
	}
	w.call(401, guest, "GET", "/me/sessions")
	w.call(400, ann, "GET", "/me/sessions?limit=0")
	w.call(400, ann, "GET", "/me/sessions?cursor=x")
}

func TestVerify(t *testing.T) {
	w := setup(t, &fakeDaemon{})
	id := w.start(ann, pub)
	verify := func(want, step int) reply {
		w.Helper()
		w.s.verified.Clear() // no waiting between checks
		return w.call(want, ann, "POST", fmt.Sprintf("/sessions/%s/steps/%d/verify", id, step))
	}
	verify(404, 999)
	verify(404, 5) // of another lab
	verify(409, 4) // broken spec
	if r := verify(200, 3); r.Passed || r.LabCompleted || !slices.Equal(r.Results, []result{{Passed: true}, {Message: "nope"}}) {
		t.Fatalf("failing step: %+v", r.verdict)
	}
	w.call(429, ann, "POST", "/sessions/"+id+"/steps/3/verify")
	w.exec("DELETE FROM lab_steps WHERE id IN (3, 4)")
	if r := verify(200, 2); !r.Passed || r.LabCompleted || !r.Results[1].Untrusted {
		t.Fatalf("one of two steps: %+v", r.verdict)
	}
	if r := w.call(200, ann, "GET", "/sessions/"+id); !slices.Equal(r.Steps, []Step{{ID: 1, Title: "file"}, {ID: 2, Title: "script", Completed: true}}) {
		t.Fatalf("steps = %+v", r.Steps)
	}
	for range 2 { // again changes nothing
		if r := verify(200, 1); !r.Passed || !r.LabCompleted {
			t.Fatalf("last step: %+v", r.verdict)
		}
	}
}

func (w *world) wsURL(id string) string {
	return "ws" + strings.TrimPrefix(w.url, "http") + "/api/v1/sessions/" + id + "/terminal?cols=100&rows=30&ticket="
}

// dial opens the terminal with a fresh ticket of who.
func (w *world) dial(who int, id string) *websocket.Conn {
	w.Helper()
	ws, _, err := websocket.Dial(w.Context(), w.wsURL(id)+w.call(200, who, "POST", "/sessions/"+id+"/ticket").Ticket, nil)
	if err != nil {
		w.Fatal(err)
	}
	w.Cleanup(func() { ws.CloseNow() })
	ws.SetReadLimit(1 << 20)
	return ws
}

// read wants a text frame when want is JSON, else a binary one; the end message also closes.
func (w *world) read(ws *websocket.Conn, want string) {
	w.Helper()
	ctx, cancel := context.WithTimeout(w.Context(), 5*time.Second)
	defer cancel()
	typ, p, err := ws.Read(ctx)
	if err != nil || (typ == websocket.MessageText) != strings.HasPrefix(want, "{") || strings.TrimSpace(string(p)) != want {
		w.Fatalf("read %v %.90q %v, want %.90q", typ, p, err, want)
	}
	if strings.Contains(want, `"type":"end"`) {
		if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			w.Fatalf("after end: %v", err)
		}
	}
}

func TestTerminal(t *testing.T) {
	f := &fakeDaemon{}
	w := setup(t, f)
	ctx := t.Context()
	id := w.start(ann, pub)
	issue := func() string { return w.call(200, ann, "POST", "/sessions/"+id+"/ticket").Ticket }
	evil := &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"http://evil.example"}}}
	used := issue()
	dials := []struct {
		url  string
		opts *websocket.DialOptions
	}{
		{w.wsURL(id) + issue(), evil},
		{w.wsURL("other") + used, nil},
		{w.wsURL(id) + used, nil},
		{w.wsURL(id) + "old", nil},
		{w.wsURL(id), nil},
	}
	w.s.tickets.Store("old", ticket{session: id, exp: time.Now().Add(-time.Second)}) // after the issues, which prune it
	for _, bad := range dials {
		if _, _, err := websocket.Dial(ctx, bad.url, bad.opts); err == nil {
			t.Fatalf("%s accepted", bad.url)
		}
	}
	ws := w.dial(ann, id)
	if s := <-f.starts; s.SessionId != id || s.Mode != pb.AttachMode_ATTACH_MODE_RW || s.Cols != 100 || s.Rows != 30 {
		t.Fatalf("start = %v", s)
	}

	w.exec("UPDATE sessions SET last_activity_at = now() - interval '10 minutes'")
	active := func() (ok bool) {
		w.s.repo.db.Raw("SELECT last_activity_at > now() - interval '1 minute' FROM sessions").Scan(&ok)
		return ok
	}
	ws.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":4,"rows":2}`))
	w.read(ws, "rrrr")
	if active() {
		t.Fatal("a resize counts as activity")
	}
	for _, in := range []string{"ls\r", strings.Repeat("x", 100<<10)} { // the second is a paste
		ws.Write(ctx, websocket.MessageBinary, []byte(in))
		w.read(ws, strings.TrimSpace(in))
	}
	w.eventually("a keystroke counts as activity", active)
	ws.Write(ctx, websocket.MessageBinary, []byte("exit"))
	w.read(ws, `{"exit_code":3,"reason":"exit","type":"end"}`)
	w.is(id, stopped)
	next := w.start(ann, pub) // not the dead one again
	w.eventually("the sandbox of the exited shell is destroyed", func() bool { return f.has(next) })

	f.set() // the daemon restarted
	w.read(w.dial(ann, next), `{"exit_code":0,"reason":"lost","type":"end"}`)
	w.is(next, failed)

	ws = w.dial(ann, w.start(ann, pub))
	w.exec("UPDATE sessions SET expires_at = now() - interval '1 second' WHERE state = 'running'")
	w.start(ann, class) // closes the expired one, reconcile takes its sandbox later
	w.reconcile()
	w.read(ws, `{"exit_code":0,"reason":"expired","type":"end"}`)
}

func TestStats(t *testing.T) {
	w := setup(t, &fakeDaemon{stats: []*pb.StatsResponse{
		{CpuUsageUsec: 1500, MemoryBytes: 4 << 20, Pids: 3},
		{CpuUsageUsec: 2500, MemoryBytes: 5 << 20, Pids: 4},
	}})
	ws := w.dial(ann, w.start(ann, pub))
	w.read(ws, `{"cpu_usec":1500,"memory_bytes":4194304,"pids":3,"type":"stats"}`)
	w.read(ws, `{"cpu_usec":2500,"memory_bytes":5242880,"pids":4,"type":"stats"}`)
}

// A student and the teacher watching see the same events; the teacher cannot type.
func TestWatch(t *testing.T) {
	f := &fakeDaemon{}
	w := setup(t, f)
	id := w.start(ann, class)
	w.exec("UPDATE sessions SET expires_at = now() + interval '4 minutes'") // under five: warned at once
	event := func(typ string) string {
		b, _ := json.Marshal(gin.H{"type": typ, "expires_at": w.call(200, ann, "GET", "/sessions/"+id).ExpiresAt})
		return string(b)
	}
	student, teacher := w.dial(ann, id), w.dial(tess, id)
	if a, b := <-f.starts, <-f.starts; a.Mode == b.Mode {
		t.Fatalf("both modes are %v", a.Mode)
	}
	warning := event("expiring")
	w.read(student, warning)
	w.read(teacher, warning)
	teacher.Write(t.Context(), websocket.MessageBinary, []byte("rm -rf /"))
	teacher.Write(t.Context(), websocket.MessageText, []byte(`{"type":"resize","cols":4,"rows":2}`))
	w.call(200, ann, "POST", "/sessions/"+id+"/extend")
	w.call(200, ann, "POST", "/sessions/"+id+"/steps/5/verify")
	longer := event("extended")
	w.call(204, root, "DELETE", "/sessions/"+id)
	for _, ws := range []*websocket.Conn{student, teacher} {
		w.read(ws, longer)
		w.read(ws, `{"lab_completed":true,"passed":true,"step_id":5,"type":"step"}`)
		w.read(ws, `{"exit_code":0,"reason":"admin","type":"end"}`)
	}
}

func TestReconcile(t *testing.T) {
	f := &fakeDaemon{}
	w := setup(t, f)
	a, b, c := w.start(ann, pub), w.start(bob, pub), w.start(tess, pub)
	w.exec("UPDATE sessions SET created_at = now() - interval '30 minutes' WHERE id IN (?, ?)", a, b)
	w.exec("UPDATE sessions SET last_activity_at = now() - interval '20 minutes' WHERE id = ?", a)

	// a new process over the same table kills nothing, even after a long time down
	w.s = &Service{repo: w.s.repo, daemon: w.s.daemon, born: time.Now()}
	w.reconcile()
	if !f.has(a, b, c) {
		t.Fatal("an api restart destroyed a sandbox")
	}

	f.set(a, "orphan") // b and c missed once
	w.reconcile()
	if w.is(b, running); !f.has(a) {
		t.Fatal("the orphan is still there")
	}
	f.set(a, b)
	w.reconcile() // back: the misses start over
	f.set(a)
	w.reconcile()
	w.is(b, running)
	w.reconcile()
	w.is(b, failed)
	w.is(c, running) // too young to judge

	w.s.born = time.Now().Add(-time.Hour) // long enough to have seen a keystroke
	b = w.start(bob, pub)
	w.start(carl, pub)
	f.set(a, b, c, "carl's")
	w.exec("DELETE FROM users WHERE id = ?", carl) // takes the session along
	w.exec("UPDATE sessions SET expires_at = now() - interval '1 second' WHERE id = ?", b)
	w.reconcile()
	w.is(a, stopped) // idle
	w.is(b, expired)
	if !f.has(c) {
		t.Fatal("an ended session kept its sandbox")
	}
}

func TestReconcileStarting(t *testing.T) {
	f := &fakeDaemon{}
	w := setup(t, f)
	row := func(who int, age string) (id string) {
		w.s.repo.db.Raw(`INSERT INTO sessions (user_id, lab_id, image_id, created_at, expires_at)
			VALUES (?, 1, 1, now() - ?::interval, now() + interval '30 minutes') RETURNING id`, who, age).Scan(&id)
		return id
	}
	// left by a process that is gone: with a sandbox it carries on, without one it failed
	made, unmade := row(ann, "10 seconds"), row(bob, "10 seconds")
	f.set(made)
	w.reconcile()
	w.is(made, running)
	w.is(unmade, failed)

	// our own: a young one is in flight, whatever the daemon says
	w.s.born = time.Now().Add(-time.Hour)
	young, stuck := row(tess, "10 seconds"), row(carl, "10 minutes")
	w.reconcile()
	w.reconcile()
	w.is(young, starting)
	w.is(stuck, failed)
}
