// package api serves the REST and WebSocket front of shellcamp and keeps the
// session policy; shellcampd only runs what api asks for.
package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

const sessionTTL = 2 * time.Hour

type session struct {
	deadline time.Time
	misses   int // consecutive reconciles the daemon did not list it
}

// tickets authorize one WebSocket upgrade: browsers cannot set headers on it,
// and a short one-time value in the URL is harmless if it lands in a log.
type ticket struct {
	session string
	exp     time.Time
}

type Server struct {
	// shortcut: one image and profile for every lab, read them from the labs table once it lands.
	Image   string
	Profile pb.Profile

	// Auth sets the caller of each /api/v1 request, nil leaves everyone a guest.
	Auth gin.HandlerFunc
	// Routes are the other packages' routes, registered on /api/v1.
	Routes []func(*gin.RouterGroup)

	daemon  pb.SandboxServiceClient
	tickets sync.Map // value string -> ticket

	// shortcut: one dev user owns every session and sessions are lost on restart, add the owner (JWT subject) and the DB table `sessions` once auth and the DB land.
	mu       sync.Mutex // also serializes creates, so the user cannot get two sessions
	sessions map[string]session
}

func New(daemon pb.SandboxServiceClient) *Server {
	return &Server{Image: "alpine", daemon: daemon, sessions: map[string]session{}}
}

func (s *Server) Handler(index []byte) http.Handler {
	r := gin.Default()
	r.Use(loopbackHost)
	r.GET("/", func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", index) })
	v1 := r.Group("/api/v1")
	if s.Auth != nil {
		v1.Use(s.Auth)
	}
	for _, register := range s.Routes {
		register(v1)
	}
	v1.POST("/labs/:id/sessions", s.create)
	v1.POST("/sessions/:id/ticket", s.ticket)
	v1.GET("/sessions/:id/terminal", s.terminal)
	v1.DELETE("/sessions/:id", s.destroy)
	return r
}

func errJSON(c *gin.Context, code int, msg string) {
	c.AbortWithStatusJSON(code, gin.H{"error": gin.H{"code": strings.ToLower(strings.ReplaceAll(http.StatusText(code), " ", "_")), "message": msg}})
}

// loopbackHost rejects any Host but loopback: with DNS rebinding a page on
// evil.example resolves to 127.0.0.1, and its Origin then matches its Host.
// shortcut: only for the loopback dev api, drop it once auth and a real host config land.
func loopbackHost(c *gin.Context) {
	h, _, err := net.SplitHostPort(c.Request.Host)
	if err != nil {
		h = strings.Trim(c.Request.Host, "[]")
	}
	if h != "localhost" && h != "127.0.0.1" && h != "::1" {
		errJSON(c, http.StatusForbidden, "bad host")
	}
}

func (s *Server) owned(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	return ok && time.Now().Before(sess.deadline)
}

// shortcut: the lab id is ignored, read limits from the labs table once it is wired.
func (s *Server) create(c *gin.Context) {
	// shortcut: mu serializes creates across all users (one dev user today), move to a per-user lock or the DB partial unique index from the plan when real users land.
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		// shortcut: a shell that exited with no browser attached keeps its sandbox and is handed out dead until the deadline, skip it here once the daemon's List reports exited sessions.
		if time.Now().Before(sess.deadline) {
			c.JSON(http.StatusOK, gin.H{"id": id})
			return
		}
	}
	id := strings.ToLower(rand.Text()) // the daemon wants ^[a-z0-9-]+$
	deadline := time.Now().Add(sessionTTL)
	// the sandbox outlives the request: if the client hangs up mid-start, api must still record it.
	// The timeout bounds how long a stuck daemon holds mu; a sandbox started anyway is an orphan for reconcile.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 90*time.Second)
	defer cancel()
	_, err := s.daemon.Create(ctx, &pb.CreateRequest{
		SessionId: id,
		Image:     s.Image,
		Profile:   s.Profile,
		Limits:    &pb.Limits{MemoryMb: 256, CpuMillis: 1000, Pids: 256},
		Deadline:  timestamppb.New(deadline),
	})
	if status.Code(err) == codes.ResourceExhausted {
		c.Header("Retry-After", "30")
		errJSON(c, http.StatusServiceUnavailable, "no free sandboxes, try again later")
		return
	}
	if err != nil {
		log.Printf("create %s: %v", id, err)
		errJSON(c, http.StatusBadGateway, "could not start the sandbox")
		return
	}
	s.sessions[id] = session{deadline: deadline}
	c.JSON(http.StatusCreated, gin.H{"id": id})
}

func (s *Server) ticket(c *gin.Context) {
	id := c.Param("id")
	if !s.owned(id) {
		errJSON(c, http.StatusNotFound, "unknown session")
		return
	}
	now := time.Now()
	s.tickets.Range(func(k, v any) bool { // unused tickets would pile up otherwise
		if now.After(v.(ticket).exp) {
			s.tickets.Delete(k)
		}
		return true
	})
	k := rand.Text()
	s.tickets.Store(k, ticket{session: id, exp: now.Add(30 * time.Second)})
	c.JSON(http.StatusOK, gin.H{"ticket": k})
}

func (s *Server) destroy(c *gin.Context) {
	id := c.Param("id")
	if !s.owned(id) {
		errJSON(c, http.StatusNotFound, "unknown session")
		return
	}
	if err := s.forget(c, id); err != nil {
		log.Printf("destroy %s: %v", id, err)
		errJSON(c, http.StatusBadGateway, "could not destroy the sandbox")
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) drop(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

func (s *Server) forget(ctx context.Context, id string) error {
	s.drop(id)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_, err := s.daemon.Destroy(ctx, &pb.DestroyRequest{SessionId: id})
	return err
}

// Reconcile syncs the sessions with the daemon once. It drops sessions that
// expired or the daemon missed twice in a row (one miss is tolerated, so a
// blip does not get a live sandbox destroyed as an orphan next pass). Sandboxes
// api does not know are destroyed, or with adopt registered: run it with adopt
// at start, so the first pass after an api restart does not destroy them all.
func (s *Server) Reconcile(ctx context.Context, adopt bool) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// under mu, so a create cannot land between List and the compare
	s.mu.Lock()
	resp, err := s.daemon.List(ctx, &pb.ListRequest{})
	if err != nil {
		s.mu.Unlock()
		return err
	}
	now := time.Now()
	for id, sess := range s.sessions {
		sess.misses++
		if slices.Contains(resp.SessionIds, id) {
			sess.misses = 0
		}
		if sess.misses >= 2 || now.After(sess.deadline) {
			delete(s.sessions, id)
		} else {
			s.sessions[id] = sess
		}
	}
	var orphans []string
	for _, id := range resp.SessionIds {
		if _, ok := s.sessions[id]; !ok && adopt {
			s.sessions[id] = session{deadline: now.Add(sessionTTL)} // the daemon enforces the real one
		} else if !ok {
			orphans = append(orphans, id)
		}
	}
	s.mu.Unlock()
	for _, id := range orphans {
		if _, err := s.daemon.Destroy(ctx, &pb.DestroyRequest{SessionId: id}); err != nil {
			return err
		}
	}
	return nil
}

// terminal proxies a WebSocket to the daemon's Attach: binary frames carry
// terminal bytes both ways, text frames carry JSON control messages and stats.
func (s *Server) terminal(c *gin.Context) {
	id := c.Param("id")
	v, _ := s.tickets.LoadAndDelete(c.Query("ticket"))
	if t, _ := v.(ticket); t.session != id || time.Now().After(t.exp) {
		errJSON(c, http.StatusUnauthorized, "bad or expired ticket")
		return
	}
	ws, err := websocket.Accept(c.Writer, c.Request, nil) // nil options: Origin must match Host
	if err != nil {
		return // Accept already answered
	}
	defer ws.CloseNow()
	ws.SetReadLimit(1 << 20) // a big paste is one frame
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()

	cols, _ := strconv.ParseUint(c.Query("cols"), 10, 16)
	rows, _ := strconv.ParseUint(c.Query("rows"), 10, 16)
	st, err := s.daemon.Attach(ctx)
	if err == nil {
		err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Start{Start: &pb.AttachStart{
			SessionId: id, Mode: pb.AttachMode_ATTACH_MODE_RW, Cols: uint32(cols), Rows: uint32(rows),
		}}})
	}
	if err != nil {
		ws.Close(websocket.StatusInternalError, "daemon unavailable")
		return
	}

	// usage samples as text frames; any error, e.g. a driver without stats, just stops them
	go func() {
		stats, err := s.daemon.Stats(ctx, &pb.StatsRequest{SessionId: id})
		for err == nil {
			var m *pb.StatsResponse
			if m, err = stats.Recv(); err == nil {
				err = wsjson.Write(ctx, ws, gin.H{"type": "stats", "cpu_usec": m.CpuUsageUsec, "memory_bytes": m.MemoryBytes, "pids": m.Pids})
			}
		}
	}()
	go func() {
		defer cancel()
		for {
			typ, p, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var m struct {
				Type       string
				Cols, Rows uint16
			}
			if typ == websocket.MessageBinary {
				err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: p}})
			} else if json.Unmarshal(p, &m) == nil && m.Type == "resize" && m.Cols > 0 && m.Rows > 0 {
				err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Resize{Resize: &pb.Resize{Cols: uint32(m.Cols), Rows: uint32(m.Rows)}}})
			}
			if err != nil {
				return
			}
		}
	}()

	for {
		m, err := st.Recv()
		if status.Code(err) == codes.NotFound { // gone while api still listed it, e.g. the daemon restarted
			m, err = &pb.AttachResponse{Msg: &pb.AttachResponse_End{End: &pb.AttachEnd{Reason: pb.EndReason_END_REASON_DESTROYED}}}, nil
		}
		if err != nil {
			ws.Close(websocket.StatusInternalError, "terminal stream lost")
			return
		}
		if end := m.GetEnd(); end != nil {
			s.drop(id) // the shell is gone for good, so the next Start gets a fresh sandbox
			wsjson.Write(ctx, ws, gin.H{
				"type":      "end",
				"reason":    strings.ToLower(strings.TrimPrefix(end.Reason.String(), "END_REASON_")),
				"exit_code": end.ExitCode,
			})
			ws.Close(websocket.StatusNormalClosure, "")
			// after the close: Destroy can wait on the daemon's create lock
			if err := s.forget(ctx, id); err != nil {
				log.Printf("destroy %s: %v", id, err)
			}
			return
		}
		if err := ws.Write(ctx, websocket.MessageBinary, m.GetData()); err != nil {
			return
		}
	}
}
