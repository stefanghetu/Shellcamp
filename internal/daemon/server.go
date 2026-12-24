// package daemon serves SandboxService over a sandbox.Driver, adding scrollback, deadlines and clients.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ursus161/shellcamp/internal/sandbox"
	"github.com/ursus161/shellcamp/internal/sandbox/checks"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

const (
	setupTimeout  = time.Minute
	statsInterval = 2 * time.Second
	reserveMB     = 512 // host memory kept back from sandboxes
)

var validID = regexp.MustCompile(`^[a-z0-9-]{1,64}$`) // also names the container

type session struct {
	term  sandbox.Terminal
	out   *ring
	size  atomic.Pointer[pb.Resize]
	timer *time.Timer

	once sync.Once
	end  *pb.AttachEnd // set before done is closed
	done chan struct{} // closed when the shell ends or the session is destroyed
}

func (s *session) finish(end *pb.AttachEnd) {
	s.once.Do(func() { s.end = end; close(s.done) })
}

func (s *session) resize(cols, rows uint32) {
	s.term.Resize(cols, rows)
	s.size.Store(&pb.Resize{Cols: cols, Rows: rows})
	s.out.Write(nil) // wakes the watchers
}

type Server struct {
	pb.UnimplementedSandboxServiceServer // keeps the server compiling when the proto grows

	d           sandbox.Driver
	maxSessions int

	starting chan struct{} // bounds driver starts in flight

	busy sync.Map // id -> channel closed when its Create or destroy is over

	mu       sync.Mutex
	sessions map[string]*session // nil while the driver starts it
}

func New(d sandbox.Driver, maxSessions, maxStarting int) *Server {
	return &Server{d: d, maxSessions: maxSessions, starting: make(chan struct{}, max(1, maxStarting)), sessions: map[string]*session{}}
}

// GRPC serves s. Its Stop waits for creates in flight, so a DestroyAll after it misses no sandbox.
func (s *Server) GRPC() *grpc.Server {
	gs := grpc.NewServer(grpc.WaitForHandlers(true))
	pb.RegisterSandboxServiceServer(gs, s)
	return gs
}

// lock serializes work on one id; returns the unlock or ctx's error.
func (s *Server) lock(ctx context.Context, id string) (func(), error) {
	for mine := make(chan struct{}); ; {
		theirs, busy := s.busy.LoadOrStore(id, mine)
		if !busy {
			return func() { s.busy.Delete(id); close(mine) }, nil
		}
		select {
		case <-theirs.(chan struct{}):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// grpcErr picks the gRPC code: missing things are NotFound, the rest Internal.
func grpcErr(err error) error {
	if errors.Is(err, sandbox.ErrNotFound) {
		return status.Error(codes.NotFound, err.Error())
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Err()
	}
	return status.Error(codes.Internal, err.Error())
}

// DestroyAll removes every sandbox the driver knows; sessions do not survive the daemon.
func (s *Server) DestroyAll(ctx context.Context) error {
	ids, err := s.d.List(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.destroy(ctx, id, pb.EndReason_END_REASON_DESTROYED); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) get(id string) (*session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[id]; sess != nil {
		return sess, nil
	}
	return nil, status.Error(codes.NotFound, "unknown session")
}

// freeMB is the host's MemAvailable, unlimited where /proc does not say.
func freeMB() uint64 {
	b, _ := os.ReadFile("/proc/meminfo")
	_, rest, _ := strings.Cut(string(b), "MemAvailable:")
	var kb uint64
	if _, err := fmt.Sscan(rest, &kb); err != nil {
		return math.MaxUint64
	}
	return kb >> 10
}

func (s *Server) Create(ctx context.Context, req *pb.CreateRequest) (*pb.CreateResponse, error) {
	l := req.GetLimits()
	if !validID.MatchString(req.SessionId) || l.GetMemoryMb() == 0 || l.GetCpuMillis() == 0 || l.GetPids() == 0 ||
		!req.GetDeadline().AsTime().After(time.Now()) {
		return nil, status.Error(codes.InvalidArgument, "need session_id matching ^[a-z0-9-]{1,64}$, memory, cpu and pids limits, a future deadline")
	}

	unlock, err := s.lock(ctx, req.SessionId)
	if err != nil {
		return nil, grpcErr(err)
	}
	defer unlock()
	tight := freeMB() < uint64(l.MemoryMb)+reserveMB
	s.mu.Lock()
	sess := s.sessions[req.SessionId]
	full := sess == nil && (tight || len(s.sessions) >= s.maxSessions)
	if sess == nil && !full {
		s.sessions[req.SessionId] = nil // before the driver call, so a burst cannot overshoot maxSessions
	}
	s.mu.Unlock()
	if sess != nil {
		return &pb.CreateResponse{}, nil
	}
	if full {
		return nil, status.Error(codes.ResourceExhausted, "no room for another session")
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.sessions[req.SessionId] = sess; sess == nil {
			delete(s.sessions, req.SessionId)
		}
	}()

	select { // nothing exists yet, so a hang-up may cancel
	case s.starting <- struct{}{}:
		defer func() { <-s.starting }()
	case <-ctx.Done():
		return nil, grpcErr(ctx.Err())
	}

	spec := sandbox.Spec{
		ID:       req.SessionId,
		Image:    req.Image,
		Base:     req.BaseImages,
		Limits:   sandbox.Limits{MemoryMB: l.MemoryMb, CPUMillis: l.CpuMillis, Pids: l.Pids, TmpfsMB: l.TmpfsMb},
		Deadline: req.Deadline.AsTime(),
	}
	if req.Profile == pb.Profile_PROFILE_SYSLAB {
		spec.Profile = sandbox.ProfileSyslab
	}
	// the sandbox outlives this RPC, so a hang-up must not cancel setup
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setupTimeout)
	defer cancel()
	if err := s.d.Create(ctx, spec); err != nil {
		return nil, grpcErr(err)
	}
	size := &pb.Resize{Cols: 80, Rows: 24}
	term, err := s.d.Spawn(ctx, spec.ID, size.Cols, size.Rows)
	if err != nil {
		s.d.Destroy(ctx, spec.ID)
		return nil, grpcErr(err)
	}

	sess = &session{term: term, out: newRing(scrollback), done: make(chan struct{})}
	sess.size.Store(size)
	go pump(sess)
	sess.timer = time.AfterFunc(time.Until(spec.Deadline), func() {
		ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
		defer cancel()
		if err := s.destroy(ctx, spec.ID, pb.EndReason_END_REASON_EXPIRED); err != nil {
			log.Printf("expire %s: %v", spec.ID, err)
		}
	})
	return &pb.CreateResponse{}, nil
}

func pump(sess *session) {
	io.Copy(sess.out, sess.term)
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	code, oom, err := sess.term.Wait(ctx)
	end := &pb.AttachEnd{Reason: pb.EndReason_END_REASON_EXIT, ExitCode: int32(code)}
	if oom {
		end.Reason = pb.EndReason_END_REASON_OOM
	}
	if err != nil {
		end.ExitCode = -1
	}
	sess.finish(end) // no-op when destroy got there first
}

// destroy removes id's session and sandbox.
func (s *Server) destroy(ctx context.Context, id string, reason pb.EndReason) error {
	unlock, err := s.lock(ctx, id) // after a Create of the same id, so its sandbox goes too
	if err != nil {
		return err
	}
	defer unlock()
	s.mu.Lock()
	sess := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()
	if sess != nil {
		sess.timer.Stop()
		sess.finish(&pb.AttachEnd{Reason: reason}) // before the driver kills the shell, so the reason wins over EXIT
		sess.term.Close()
	}
	return s.d.Destroy(ctx, id) // also cleans leftovers of unknown ids
}

func (s *Server) Destroy(ctx context.Context, req *pb.DestroyRequest) (*pb.DestroyResponse, error) {
	if !validID.MatchString(req.SessionId) {
		return nil, status.Error(codes.InvalidArgument, "bad session_id")
	}
	if err := s.destroy(ctx, req.SessionId, pb.EndReason_END_REASON_DESTROYED); err != nil {
		return nil, grpcErr(err)
	}
	return &pb.DestroyResponse{}, nil
}

func (s *Server) List(ctx context.Context, _ *pb.ListRequest) (*pb.ListResponse, error) {
	ids, err := s.d.List(ctx)
	if err != nil {
		return nil, grpcErr(err)
	}
	ended := map[string]pb.EndReason{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		if sess == nil {
			continue
		}
		select {
		case <-sess.done:
			ended[id] = sess.end.Reason
		default:
		}
	}
	return &pb.ListResponse{SessionIds: ids, Ended: ended}, nil
}

func (s *Server) Attach(stream grpc.BidiStreamingServer[pb.AttachRequest, pb.AttachResponse]) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	start := req.GetStart()
	if start == nil {
		return status.Error(codes.InvalidArgument, "first message must be start")
	}
	sess, err := s.get(start.SessionId)
	if err != nil {
		return err
	}
	rw := start.Mode == pb.AttachMode_ATTACH_MODE_RW // RO clients only watch
	if rw && start.Cols > 0 && start.Rows > 0 {
		sess.resize(start.Cols, start.Rows)
	}
	go func() {
		for rw {
			req, err := stream.Recv()
			if err != nil {
				return
			}
			if d := req.GetData(); d != nil {
				sess.term.Write(d)
			} else if r := req.GetResize(); r != nil {
				sess.resize(r.Cols, r.Rows)
			}
		}
	}()

	var sent *pb.Resize
	for off := int64(0); ; {
		data, next, wait := sess.out.read(off)
		off = next
		if size := sess.size.Load(); size != sent { // after the read, so wait sees any later resize
			if err := stream.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_Resize{Resize: size}}); err != nil {
				return err
			}
			sent = size
		}
		if len(data) > 0 {
			if err := stream.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_Data{Data: data}}); err != nil {
				return err
			}
			continue
		}
		select {
		case <-wait:
		case <-sess.done:
			if rest, _, _ := sess.out.read(off); len(rest) > 0 {
				continue // flush what the shell wrote before it ended
			}
			return stream.Send(&pb.AttachResponse{Msg: &pb.AttachResponse_End{End: sess.end}})
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}

func (s *Server) Check(ctx context.Context, req *pb.CheckRequest) (*pb.CheckResponse, error) {
	if _, err := s.get(req.SessionId); err != nil {
		return nil, err
	}
	res, err := checks.Run(ctx, s.d, req.SessionId, req.Checks)
	if err != nil {
		return nil, grpcErr(err)
	}
	return &pb.CheckResponse{Results: res}, nil
}

func (s *Server) Stats(req *pb.StatsRequest, stream grpc.ServerStreamingServer[pb.StatsResponse]) error {
	if _, err := s.get(req.SessionId); err != nil {
		return err
	}
	t := time.NewTicker(statsInterval)
	defer t.Stop()
	for {
		st, err := s.d.Stats(stream.Context(), req.SessionId)
		if _, gone := s.get(req.SessionId); gone != nil {
			return nil // destroyed meanwhile, so a driver error is expected
		}
		if err != nil {
			return grpcErr(err)
		}
		if err := stream.Send(&pb.StatsResponse{CpuUsageUsec: st.CPUUsageUsec, MemoryBytes: st.MemoryBytes, Pids: st.Pids}); err != nil {
			return err
		}
		select {
		case <-t.C:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}
