package session

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

const warnBefore = 5 * time.Minute

// ticket authorizes one WebSocket upgrade: browsers cannot set headers on it,
// and a short one-time value in the URL is harmless if it lands in a log.
type ticket struct {
	session string
	mode    pb.AttachMode
	exp     time.Time
}

// ticket gives the owner a terminal to type in, a teacher or an admin one to watch.
func (s *Service) ticket(ctx context.Context, a Actor, id string) (key, mode string, err error) {
	sess, err := s.get(ctx, a, id)
	if err != nil {
		return "", "", err
	}
	if err := sess.usable(); err != nil {
		return "", "", err
	}
	now := time.Now()
	s.tickets.Range(func(k, v any) bool { // unused tickets would pile up otherwise
		if now.After(v.(ticket).exp) {
			s.tickets.Delete(k)
		}
		return true
	})
	t := ticket{id, pb.AttachMode_ATTACH_MODE_RO, now.Add(30 * time.Second)}
	mode = "ro"
	if a.ID == sess.UserID {
		t.mode, mode = pb.AttachMode_ATTACH_MODE_RW, "rw"
	}
	key = rand.Text()
	s.tickets.Store(key, t)
	return key, mode, nil
}

// terminal proxies a WebSocket to the daemon's Attach: binary frames carry
// terminal bytes both ways, text frames carry JSON control messages, stats and events.
func (h *Handler) terminal(c *gin.Context) {
	id := c.Param("id")
	v, _ := h.s.tickets.LoadAndDelete(c.Query("ticket"))
	t, _ := v.(ticket)
	if t.session != id || time.Now().After(t.exp) {
		answer(c, 0, nil, refuse(401, "bad or expired ticket"))
		return
	}
	events := make(chan gin.H, 16)
	h.s.terminals.Store(events, id) // before the read, so no extension falls between
	defer h.s.terminals.Delete(events)
	sess, err := h.s.repo.get(c.Request.Context(), id)
	if err != nil {
		answer(c, 0, nil, err)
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
	st, err := h.s.daemon.Attach(ctx)
	if err == nil {
		err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Start{Start: &pb.AttachStart{
			SessionId: id, Mode: t.mode, Cols: uint32(cols), Rows: uint32(rows),
		}}})
	}
	if err != nil {
		ws.Close(websocket.StatusInternalError, "daemon unavailable")
		return
	}

	// usage samples as text frames; any error, e.g. a driver without stats, just stops them
	go func() {
		stats, err := h.s.daemon.Stats(ctx, &pb.StatsRequest{SessionId: id})
		for err == nil {
			var m *pb.StatsResponse
			if m, err = stats.Recv(); err == nil {
				err = wsjson.Write(ctx, ws, gin.H{"type": "stats", "cpu_usec": m.CpuUsageUsec, "memory_bytes": m.MemoryBytes, "pids": m.Pids})
			}
		}
	}()
	go forward(ctx, ws, events, sess.ExpiresAt)
	go func() {
		defer cancel()
		h.input(ctx, ws, st, t)
	}()

	for {
		m, err := st.Recv()
		if status.Code(err) == codes.NotFound { // gone while its row was live, e.g. the daemon restarted
			m, err = &pb.AttachResponse{Msg: &pb.AttachResponse_End{End: &pb.AttachEnd{Reason: pb.EndReason_END_REASON_DESTROYED}}}, nil
		}
		if err != nil {
			ws.Close(websocket.StatusInternalError, "terminal stream lost")
			return
		}
		if end := m.GetEnd(); end != nil {
			// the row first: the shell is gone for good, so the next start gets a fresh sandbox
			reason := h.s.gone(ctx, id, end.Reason)
			wsjson.Write(ctx, ws, gin.H{"type": "end", "reason": reason, "exit_code": end.ExitCode})
			ws.Close(websocket.StatusNormalClosure, "")
			h.s.destroy(ctx, id) // after the close: it can wait on the daemon's create lock
			return
		}
		if err := ws.Write(ctx, websocket.MessageBinary, m.GetData()); err != nil {
			return
		}
	}
}

// input sends keystrokes and resizes to the shell until the socket closes. A
// watcher's frames are dropped here: the daemon does not read them off the stream.
func (h *Handler) input(ctx context.Context, ws *websocket.Conn, st pb.SandboxService_AttachClient, t ticket) {
	var touched time.Time
	for {
		typ, p, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var m struct {
			Type       string
			Cols, Rows uint16
		}
		if t.mode != pb.AttachMode_ATTACH_MODE_RW {
			continue
		}
		if typ == websocket.MessageBinary {
			err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: p}})
			if time.Since(touched) >= touchEvery {
				touched = time.Now()
				if err := h.s.repo.touch(ctx, t.session); err != nil {
					log.Printf("touch %s: %v", t.session, err)
				}
			}
		} else if json.Unmarshal(p, &m) == nil && m.Type == "resize" && m.Cols > 0 && m.Rows > 0 {
			err = st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Resize{Resize: &pb.Resize{Cols: uint32(m.Cols), Rows: uint32(m.Rows)}}})
		}
		if err != nil {
			return
		}
	}
}

// forward writes the events of the session, and a warning before it expires.
func forward(ctx context.Context, ws *websocket.Conn, events <-chan gin.H, expires time.Time) {
	warn := time.NewTimer(time.Until(expires.Add(-warnBefore)))
	defer warn.Stop()
	for {
		var e gin.H
		select {
		case e = <-events:
			if e["type"] == "extended" {
				expires = e["expires_at"].(time.Time)
				warn.Reset(time.Until(expires.Add(-warnBefore)))
			}
		case <-warn.C:
			e = gin.H{"type": "expiring", "expires_at": expires}
		case <-ctx.Done():
			return
		}
		if wsjson.Write(ctx, ws, e) != nil {
			return
		}
	}
}
