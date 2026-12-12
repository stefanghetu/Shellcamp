// package api serves the REST and WebSocket front of shellcamp and keeps the
// session policy; shellcampd only runs what api asks for.
package api

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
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

const (
	sessionTTL     = 2 * time.Hour
	retryAfter     = "30" // seconds, when the daemon is full
	reconcileEvery = 30 * time.Second
	createTimeout  = 90 * time.Second
	destroyTimeout = 30 * time.Second
)

// shortcut: one fixed dev user, replace with the JWT subject once auth lands.
const devUser = "dev"

type session struct {
	user     string
	deadline time.Time
	misses   int // consecutive reconciles the daemon did not list it
}

type Server struct {
	daemon  pb.SandboxServiceClient
	tickets *tickets

	// shortcut: in-memory sessions are lost on restart, replace with the DB table `sessions` once it lands.
	mu       sync.Mutex // also serializes creates, so a user cannot get two sessions
	sessions map[string]session
}

func New(daemon pb.SandboxServiceClient) *Server {
	return &Server{daemon: daemon, tickets: newTickets(), sessions: map[string]session{}}
}

func (s *Server) Handler(index []byte) http.Handler {
	r := gin.Default()
	r.Use(loopbackHost)
	r.GET("/", func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", index) })
	v1 := r.Group("/api/v1")
	v1.POST("/labs/:id/sessions", s.create)
	v1.POST("/sessions/:id/ticket", s.ticket)
	v1.GET("/sessions/:id/terminal", s.terminal)
	v1.DELETE("/sessions/:id", s.destroy)
	return r
}

func errJSON(c *gin.Context, code int, msg string) {
	c.AbortWithStatusJSON(code, gin.H{"error": msg})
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

// owned reports whether id is a live session of user.
func (s *Server) owned(id, user string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	return ok && sess.user == user && time.Now().Before(sess.deadline)
}

// shortcut: the lab id is ignored and every lab runs alpine, read image and limits from the labs table once it is wired.
func (s *Server) create(c *gin.Context) {
	// shortcut: mu serializes creates across all users (one dev user today), move to a per-user lock or the DB partial unique index from the plan when real users land.
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		// shortcut: a shell that exited with no browser attached keeps its sandbox and is handed out dead until the deadline, skip it here once the daemon's List reports exited sessions.
		if sess.user == devUser && time.Now().Before(sess.deadline) {
			c.JSON(http.StatusOK, gin.H{"id": id})
			return
		}
	}
	id := randHex(16)
	deadline := time.Now().Add(sessionTTL)
	// the sandbox outlives the request: if the client hangs up mid-start, api must still record it.
	// The timeout bounds how long a stuck daemon holds mu; a sandbox started anyway is an orphan for reconcile.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), createTimeout)
	defer cancel()
	_, err := s.daemon.Create(ctx, &pb.CreateRequest{
		SessionId: id,
		Image:     "alpine",
		Limits:    &pb.Limits{MemoryMb: 256, CpuMillis: 1000, Pids: 256},
		Deadline:  timestamppb.New(deadline),
	})
	if status.Code(err) == codes.ResourceExhausted {
		c.Header("Retry-After", retryAfter)
		errJSON(c, http.StatusServiceUnavailable, "no free sandboxes, try again later")
		return
	}
	if err != nil {
		log.Printf("create %s: %v", id, err)
		errJSON(c, http.StatusBadGateway, "could not start the sandbox")
		return
	}
	s.sessions[id] = session{user: devUser, deadline: deadline}
	c.JSON(http.StatusCreated, gin.H{"id": id})
}

func (s *Server) ticket(c *gin.Context) {
	id := c.Param("id")
	if !s.owned(id, devUser) {
		errJSON(c, http.StatusNotFound, "unknown session")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ticket": s.tickets.issue(id)})
}

func (s *Server) destroy(c *gin.Context) {
	id := c.Param("id")
	if !s.owned(id, devUser) {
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), destroyTimeout)
	defer cancel()
	_, err := s.daemon.Destroy(ctx, &pb.DestroyRequest{SessionId: id})
	return err
}

// Adopt registers every sandbox the daemon runs as a dev user session, so the
// first reconcile after an api restart does not destroy them.
// shortcut: no sessions table yet, load it here instead once the DB lands.
func (s *Server) Adopt(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := s.daemon.List(ctx, &pb.ListRequest{})
	if err != nil {
		return err
	}
	deadline := time.Now().Add(sessionTTL) // the daemon enforces the real one
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range resp.SessionIds {
		s.sessions[id] = session{user: devUser, deadline: deadline}
	}
	return nil
}

// Reconcile syncs the sessions with the daemon now and every 30 s until ctx ends.
func (s *Server) Reconcile(ctx context.Context) {
	t := time.NewTicker(reconcileEvery)
	defer t.Stop()
	for {
		if err := s.reconcile(ctx); err != nil {
			log.Printf("reconcile: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// reconcile drops sessions that expired or the daemon missed twice in a row
// (one miss is tolerated, so a blip does not get a live sandbox destroyed as an
// orphan next pass), and destroys sandboxes api does not know.
func (s *Server) reconcile(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// under mu, so a create cannot land between List and the compare
	s.mu.Lock()
	resp, err := s.daemon.List(ctx, &pb.ListRequest{})
	if err != nil {
		s.mu.Unlock()
		return err
	}
	live := map[string]bool{}
	for _, id := range resp.SessionIds {
		live[id] = true
	}
	now := time.Now()
	for id, sess := range s.sessions {
		if live[id] {
			sess.misses = 0
		} else {
			sess.misses++
		}
		if sess.misses >= 2 || now.After(sess.deadline) {
			delete(s.sessions, id)
		} else {
			s.sessions[id] = sess
		}
	}
	var orphans []string
	for id := range live {
		if _, ok := s.sessions[id]; !ok {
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

func dim(c *gin.Context, key string) uint32 {
	n, _ := strconv.ParseUint(c.Query(key), 10, 16)
	return uint32(n)
}

// stats forwards the daemon's usage samples as text frames until ctx ends.
// Any error, e.g. a driver without stats, just stops them: the terminal goes on.
func (s *Server) stats(ctx context.Context, ws *websocket.Conn, id string) {
	st, err := s.daemon.Stats(ctx, &pb.StatsRequest{SessionId: id})
	for err == nil {
		var m *pb.StatsResponse
		if m, err = st.Recv(); err == nil {
			err = wsjson.Write(ctx, ws, gin.H{"type": "stats", "cpu_usec": m.CpuUsageUsec, "memory_bytes": m.MemoryBytes, "pids": m.Pids})
		}
	}
}

// terminal proxies a WebSocket to the daemon's Attach: binary frames carry
// terminal bytes both ways, text frames carry JSON control messages and stats.
func (s *Server) terminal(c *gin.Context) {
	id := c.Param("id")
	if !s.tickets.take(c.Query("ticket"), id) {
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

	st, err := s.daemon.Attach(ctx)
	if err == nil {
		err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Start{Start: &pb.AttachStart{
			SessionId: id, Mode: pb.AttachMode_ATTACH_MODE_RW, Cols: dim(c, "cols"), Rows: dim(c, "rows"),
		}}})
	}
	if err != nil {
		ws.Close(websocket.StatusInternalError, "daemon unavailable")
		return
	}

	go s.stats(ctx, ws, id)
	go func() {
		defer cancel()
		for {
			typ, p, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: p}})
			} else {
				var m struct {
					Type       string
					Cols, Rows uint16
				}
				if json.Unmarshal(p, &m) == nil && m.Type == "resize" && m.Cols > 0 && m.Rows > 0 {
					err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Resize{Resize: &pb.Resize{Cols: uint32(m.Cols), Rows: uint32(m.Rows)}}})
				}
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
