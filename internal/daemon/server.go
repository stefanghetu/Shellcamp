// package daemon serves SandboxService on top of a sandbox.Driver and keeps
// the session state the driver does not: scrollback, deadlines, attached clients.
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
	reserveMB     = 512 // of the host's memory, never given to a new sandbox
)

var validID = regexp.MustCompile(`^[a-z0-9-]{1,64}$`) // also names the container

type session struct {
	term  sandbox.Terminal
	out   *ring
	timer *time.Timer

	once sync.Once
	end  *pb.AttachEnd // set before done is closed
	done chan struct{} // closed when the shell ends or the session is destroyed
	gone chan struct{} // closed when the session is destroyed
}

func (s *session) finish(end *pb.AttachEnd) {
	s.once.Do(func() { s.end = end; close(s.done) })
}

type Server struct {
	pb.UnimplementedSandboxServiceServer // keeps the server compiling when the proto grows

	d           sandbox.Driver
	maxSessions int

	starting chan struct{} // bounds driver starts in flight

	mu       sync.Mutex // guards sessions, reserved, ids and closing
	sessions map[string]*session
	reserved int                // slots held by creates still in the driver
	ids      map[string]*idLock // one Create or destroy per id at a time
	closing  bool
	creates  sync.WaitGroup // reserved slots, Close waits for them
}

type idLock struct {
	ch    chan struct{} // one slot, a channel so waiters can give up on ctx
	users int           // holders and waiters, the entry goes when it drops to 0
}

func New(d sandbox.Driver, maxSessions, maxStarting int) *Server {
	return &Server{d: d, maxSessions: maxSessions, starting: make(chan struct{}, max(1, maxStarting)),
		sessions: map[string]*session{}, ids: map[string]*idLock{}}
}

// lock serializes work on one id and returns the unlock, or ctx's error.
func (s *Server) lock(ctx context.Context, id string) (func(), error) {
	s.mu.Lock()
	l := s.ids[id]
	if l == nil {
		l = &idLock{ch: make(chan struct{}, 1)}
		s.ids[id] = l
	}
	l.users++
	s.mu.Unlock()
	leave := func() {
		s.mu.Lock()
		if l.users--; l.users == 0 {
			delete(s.ids, id)
		}
		s.mu.Unlock()
	}
	select {
	case l.ch <- struct{}{}:
		return func() { <-l.ch; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// Close refuses new creates and waits for those in flight, so a DestroyAll after it sees their sandboxes.
// shortcut: no timeout of its own, relies on the driver honoring setupTimeout; add a ctx if a driver hangs.
func (s *Server) Close() {
	s.mu.Lock()
	s.closing = true // every creates.Add happened under mu before this, so Wait cannot race an Add
	s.mu.Unlock()
	s.creates.Wait()
}

// grpcErr keeps driver details out of gRPC codes: missing things are NotFound, the rest Internal.
func grpcErr(err error) error {
	if errors.Is(err, sandbox.ErrNotFound) {
		return status.Error(codes.NotFound, err.Error())
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Err()
	}
	return status.Error(codes.Internal, err.Error())
}

// DestroyAll removes every sandbox the driver knows. Run at start and stop:
// sessions do not survive the daemon.
func (s *Server) DestroyAll(ctx context.Context) error {
	ids, err := s.d.List(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.destroy(ctx, id, pb.EndReason_END_REASON_DESTROYED, nil); err != nil {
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
	closing := s.closing
	_, exists := s.sessions[req.SessionId]
	full := tight || len(s.sessions)+s.reserved >= s.maxSessions
	if !closing && !exists && !full {
		s.reserved++ // before the driver call, so a burst cannot overshoot maxSessions
		s.creates.Add(1)
	}
	s.mu.Unlock()
	if closing {
		return nil, status.Error(codes.Unavailable, "shutting down")
	}
	if exists {
		return &pb.CreateResponse{}, nil
	}
	if full {
		return nil, status.Error(codes.ResourceExhausted, "no room for another session")
	}
	var sess *session
	defer func() { // the slot turns into the session, or frees on failure
		s.mu.Lock()
		s.reserved--
		if sess != nil {
			s.sessions[req.SessionId] = sess
		}
		s.mu.Unlock()
		s.creates.Done()
	}()

	select { // nothing exists yet, so a client hanging up here may cancel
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
	// the sandbox outlives this RPC, so a client hanging up must not cancel setup
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setupTimeout)
	defer cancel()
	if err := s.d.Create(ctx, spec); err != nil {
		return nil, grpcErr(err)
	}
	term, err := s.d.Spawn(ctx, spec.ID, 80, 24)
	if err != nil {
		s.d.Destroy(ctx, spec.ID)
		return nil, grpcErr(err)
	}

	sess = &session{term: term, out: newRing(scrollback), done: make(chan struct{}), gone: make(chan struct{})}
	go pump(sess)
	sess.timer = time.AfterFunc(time.Until(spec.Deadline), func() {
		ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
		defer cancel()
		if err := s.destroy(ctx, spec.ID, pb.EndReason_END_REASON_EXPIRED, sess); err != nil {
			log.Printf("expire %s: %v", spec.ID, err)
		}
	})
	return &pb.CreateResponse{}, nil
}

// pump copies shell output into the scrollback until the shell ends.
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

// destroy removes id's session and sandbox. A non-nil want limits it to that session:
// a deadline timer that fired while a destroy held the id must spare a session re-created since.
func (s *Server) destroy(ctx context.Context, id string, reason pb.EndReason, want *session) error {
	unlock, err := s.lock(ctx, id) // after a Create of the same id, so the sandbox it made goes too
	if err != nil {
		return err
	}
	defer unlock()
	s.mu.Lock()
	sess := s.sessions[id]
	if want != nil && sess != want {
		s.mu.Unlock()
		return nil
	}
	delete(s.sessions, id)
	s.mu.Unlock()
	if sess != nil {
		sess.timer.Stop()
		sess.finish(&pb.AttachEnd{Reason: reason}) // before the driver kills the shell, so the reason wins over EXIT
		sess.term.Close()
		close(sess.gone)
	}
	return s.d.Destroy(ctx, id) // also for unknown ids, cleans leftovers
}

func (s *Server) Destroy(ctx context.Context, req *pb.DestroyRequest) (*pb.DestroyResponse, error) {
	if !validID.MatchString(req.SessionId) {
		return nil, status.Error(codes.InvalidArgument, "bad session_id")
	}
	if err := s.destroy(ctx, req.SessionId, pb.EndReason_END_REASON_DESTROYED, nil); err != nil {
		return nil, grpcErr(err)
	}
	return &pb.DestroyResponse{}, nil
}

func (s *Server) List(ctx context.Context, _ *pb.ListRequest) (*pb.ListResponse, error) {
	ids, err := s.d.List(ctx)
	if err != nil {
		return nil, grpcErr(err)
	}
	return &pb.ListResponse{SessionIds: ids}, nil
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
		sess.term.Resize(start.Cols, start.Rows)
	}
	go func() { // ends with the stream
		for rw {
			req, err := stream.Recv()
			if err != nil {
				return
			}
			if d := req.GetData(); d != nil {
				sess.term.Write(d)
			} else if r := req.GetResize(); r != nil {
				sess.term.Resize(r.Cols, r.Rows)
			}
		}
	}()

	for off := int64(0); ; {
		data, next, wait := sess.out.read(off)
		off = next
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
	sess, err := s.get(req.SessionId)
	if err != nil {
		return err
	}
	t := time.NewTicker(statsInterval)
	defer t.Stop()
	for {
		st, err := s.d.Stats(stream.Context(), req.SessionId)
		select {
		case <-sess.gone: // destroyed meanwhile, a driver error here is expected
			return nil
		default:
		}
		if err != nil {
			return grpcErr(err)
		}
		if err := stream.Send(&pb.StatsResponse{CpuUsageUsec: st.CPUUsageUsec, MemoryBytes: st.MemoryBytes, Pids: st.Pids}); err != nil {
			return err
		}
		select {
		case <-t.C:
		case <-sess.gone:
			return nil
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}
