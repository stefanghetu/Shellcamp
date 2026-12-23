// Package session runs a user's sandbox for a lab. The sessions table holds the
// desired state, shellcampd the real one; reconcile brings them together.
package session

import (
	"context"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/sandbox/checks"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

const (
	firstLife     = time.Hour
	extension     = 15 * time.Minute
	maxExtensions = 2
	maxLife       = 2 * time.Hour // the daemon's own deadline, past every extension, for when api is down

	createTimeout  = 90 * time.Second
	destroyTimeout = 30 * time.Second
	checkTimeout   = time.Minute
	verifyEvery    = time.Second // per session
)

// Actor is the caller. The zero value is nobody.
type Actor struct {
	ID    int64
	Admin bool
}

func (a Actor) owns(s Session) bool { return a.Admin || a.ID == s.UserID }

// Error is an answer for the client; any other error is a 500 without details.
type Error struct {
	Status    int
	Message   string
	SessionID string // the live session that is in the way of a start
}

func (e *Error) Error() string { return e.Message }

func refuse(status int, msg string) error { return &Error{Status: status, Message: msg} }

// Session is a row of sessions, with what a client shows next to it. Its id also names the sandbox.
type Session struct {
	ID        string     `json:"id" gorm:"default:gen_random_uuid()"`
	UserID    int64      `json:"user_id"`
	Username  string     `json:"username" gorm:"->"`
	LabID     int64      `json:"lab_id"`
	LabSlug   string     `json:"lab_slug" gorm:"->"`
	LabTitle  string     `json:"lab_title" gorm:"->"`
	ImageID   int64      `json:"-"`
	State     string     `json:"state"`
	StartedAt *time.Time `json:"started_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	EndedAt   *time.Time `json:"ended_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"-"`

	Steps []Step `json:"steps,omitzero" gorm:"-"` // absent in lists
}

// Step is what a user sees of a lab step, so not its check_spec.
type Step struct {
	ID           int64  `json:"id"`
	Title        string `json:"title"`
	Instructions string `json:"instructions"`
	Hint         string `json:"hint"`
	Completed    bool   `json:"completed"` // by the session's owner, in this or an earlier session
}

// usable is the error of a session that has no sandbox to work with right now.
func (s Session) usable() error {
	if s.State == starting {
		return refuse(409, "the session is still starting")
	}
	if s.State != running || time.Now().After(s.ExpiresAt) {
		return refuse(409, "the session has ended")
	}
	return nil
}

type Service struct {
	// Image replaces the image of every lab when set, for development.
	Image string
	// Profile is for every session when set, for development.
	// shortcut: otherwise an image named *-syslab gets syslab, and limits are the same for all; read both from the images table once it has them.
	Profile pb.Profile

	repo   repo
	daemon pb.SandboxServiceClient
	born   time.Time      // rows still starting from before belong to an api that is gone
	misses map[string]int // passes in a row the daemon did not list a session; reconcile only

	// shortcut: these live in one process, move them to postgres to run more than one api.
	tickets   sync.Map // value -> ticket
	terminals sync.Map // chan gin.H of an open terminal -> session id
	reasons   sync.Map // session id -> why it ended, for its terminals; emptied by reconcile
	verified  sync.Map // session id -> time of the last verify; emptied by reconcile
}

func NewService(db *gorm.DB, daemon pb.SandboxServiceClient) *Service {
	return &Service{repo: repo{db}, daemon: daemon, born: time.Now()}
}

// start gives the user a session of the lab: a new one, or the live one they
// already have. A live session of another lab is a conflict that names it.
func (s *Service) start(ctx context.Context, a Actor, labID int64) (sess Session, created bool, err error) {
	lab, err := s.repo.lab(ctx, a, labID)
	if err != nil {
		return sess, false, err
	}
	if !lab.Ready {
		return sess, false, refuse(409, "the image of this lab is not ready")
	}
	// from here a client that hangs up changes nothing: the row and its sandbox must not come apart
	ctx = context.WithoutCancel(ctx)
	if err := s.expire(ctx); err != nil { // one that reconcile did not get to yet must not stand in the way
		return sess, false, err
	}
	sess = Session{UserID: a.ID, LabID: labID, ImageID: lab.ImageID, State: starting, ExpiresAt: time.Now().Add(firstLife)}
	if created, err = s.repo.claim(ctx, &sess); err != nil {
		return sess, false, err
	}
	if sess.LabID != labID {
		return sess, false, &Error{409, "you already have a session of another lab, stop it first", sess.ID}
	}
	// shortcut: a shell that exited with no browser attached is handed out dead, the client gets its end on attach; skip it here once the daemon's List reports exited sessions.
	if created {
		if err := s.launch(ctx, sess); err != nil {
			return sess, false, err
		}
	}
	sess, err = s.get(ctx, a, sess.ID)
	return sess, created, err
}

// launch makes the sandbox of a starting session and marks it running. The
// daemon ignores a repeated create, so it also finishes what a crashed api began.
func (s *Service) launch(ctx context.Context, sess Session) error {
	images, err := s.repo.images(ctx, sess.ImageID)
	if err != nil {
		return err // the row stays starting, reconcile finishes it
	}
	profile := s.Profile
	if name, _, _ := strings.Cut(images[0], ":"); strings.HasSuffix(name, "-syslab") {
		profile = pb.Profile_PROFILE_SYSLAB
	}
	if s.Image != "" {
		images = []string{s.Image}
	}
	cctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	_, err = s.daemon.Create(cctx, &pb.CreateRequest{
		SessionId:  sess.ID,
		Image:      images[0],
		BaseImages: images[1:],
		Profile:    profile,
		Limits:     &pb.Limits{MemoryMb: 256, CpuMillis: 1000, Pids: 256},
		Deadline:   timestamppb.New(time.Now().Add(maxLife)),
	})
	if err != nil {
		log.Printf("create %s: %v", sess.ID, err)
		// a sandbox made after a timeout has no live row, reconcile destroys it
		if err := s.end(ctx, sess.ID, failed, "lost"); err != nil {
			return err // the row stays starting, reconcile closes it
		}
		if status.Code(err) == codes.ResourceExhausted {
			return refuse(503, "no free sandboxes, try again later")
		}
		return refuse(502, "could not start the sandbox")
	}
	ok, err := s.repo.activate(ctx, sess.ID, time.Now())
	if err != nil {
		return err // the row stays starting, reconcile finishes it
	}
	if !ok { // stopped while starting, or the user was deleted
		s.destroy(ctx, sess.ID)
		return refuse(409, "the session was stopped while it was starting")
	}
	return nil
}

// end closes the row. It comes before destroy, so the terminals can tell why the sandbox went.
func (s *Service) end(ctx context.Context, id, state, reason string) error {
	return s.endAll(context.WithoutCancel(ctx), state, reason, "id = ?", id)
}

func (s *Service) endAll(ctx context.Context, state, reason, cond string, arg any) error {
	ids, err := s.repo.end(ctx, state, cond, arg)
	for _, id := range ids {
		s.reasons.Store(id, reason)
	}
	return err
}

// expire closes the rows out of time; reconcile destroys their sandboxes.
func (s *Service) expire(ctx context.Context) error {
	return s.endAll(ctx, expired, "expired", "expires_at <= ?", time.Now())
}

// destroy removes the sandbox of an ended session. A failure is only logged:
// with no live row, reconcile tries again.
func (s *Service) destroy(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), destroyTimeout)
	defer cancel()
	if _, err := s.daemon.Destroy(ctx, &pb.DestroyRequest{SessionId: id}); err != nil {
		log.Printf("destroy %s: %v", id, err)
	}
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// get loads a session the actor may see: its owner, an admin, or a teacher of
// a classroom that has both the lab and the owner. For anyone else it does not exist.
func (s *Service) get(ctx context.Context, a Actor, id string) (Session, error) {
	if !uuid.MatchString(id) {
		return Session{}, refuse(404, "session not found")
	}
	sess, err := s.repo.get(ctx, id)
	if err != nil {
		return sess, err
	}
	if !a.owns(sess) {
		ok, err := s.repo.teaches(ctx, a.ID, id)
		if err != nil {
			return sess, err
		}
		if !ok {
			return sess, refuse(404, "session not found")
		}
	}
	sess.Steps, err = s.repo.steps(ctx, sess)
	return sess, err
}

// watchable is the live sessions the actor may watch, newest first: all for an
// admin, those of their classes for a teacher. The daemon's -max-sessions bounds it.
func (s *Service) watchable(ctx context.Context, a Actor) ([]Session, error) {
	if a.Admin {
		return s.repo.live(ctx)
	}
	return s.repo.live(ctx, taught(a.ID))
}

// stop ends a session for its owner or an admin. Stopping an ended one is fine.
func (s *Service) stop(ctx context.Context, a Actor, id string) error {
	sess, err := s.get(ctx, a, id)
	if err != nil {
		return err
	}
	if !a.owns(sess) {
		return refuse(403, "only its owner can stop this session")
	}
	reason := "stopped"
	if a.ID != sess.UserID {
		reason = "admin"
	}
	if err := s.end(ctx, id, stopped, reason); err != nil {
		return err
	}
	s.destroy(ctx, id)
	return nil
}

func (s *Service) extend(ctx context.Context, a Actor, id string) (Session, error) {
	sess, err := s.get(ctx, a, id)
	if err != nil {
		return sess, err
	}
	if !a.owns(sess) {
		return sess, refuse(403, "only its owner can extend this session")
	}
	if err := sess.usable(); err != nil {
		return sess, err
	}
	ok, err := s.repo.extend(ctx, id, time.Now())
	if err != nil {
		return sess, err
	}
	if !ok {
		return sess, refuse(409, "the session cannot be extended any more")
	}
	if sess, err = s.get(ctx, a, id); err == nil {
		s.notify(id, gin.H{"type": "extended", "expires_at": sess.ExpiresAt})
	}
	return sess, err
}

// verdict is the result of one verify. LabCompleted: this step passed and now
// the user has every step of the lab.
type verdict struct {
	Passed       bool     `json:"passed"`
	Results      []result `json:"results"`
	LabCompleted bool     `json:"lab_completed"`
}

type result struct {
	Passed    bool   `json:"passed"`
	Message   string `json:"message"`
	Untrusted bool   `json:"untrusted"` // checked by a script inside the sandbox, root there can fake it
}

// verify runs the checks of a step in the sandbox and records the step when all pass.
func (s *Service) verify(ctx context.Context, a Actor, id string, stepID int64) (v verdict, err error) {
	sess, err := s.get(ctx, a, id)
	if err != nil {
		return v, err
	}
	if a.ID != sess.UserID {
		return v, refuse(403, "only its owner can verify the steps of this session")
	}
	if err := sess.usable(); err != nil {
		return v, err
	}
	spec, err := s.repo.checkSpec(ctx, sess.LabID, stepID)
	if err != nil {
		return v, err
	}
	list, err := checks.ParseSpec(spec)
	if err != nil {
		return v, refuse(409, "this step cannot be verified, its check_spec is not valid: "+err.Error())
	}
	now := time.Now()
	if last, ok := s.verified.Swap(id, now); ok && now.Sub(last.(time.Time)) < verifyEvery {
		return v, refuse(429, "too many checks, wait a second")
	}
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	resp, err := s.daemon.Check(cctx, &pb.CheckRequest{SessionId: id, Checks: list})
	if err != nil {
		log.Printf("check %s step %d: %v", id, stepID, err)
		return v, refuse(502, "could not check the sandbox")
	}
	v.Passed = true
	for _, r := range resp.Results {
		v.Results = append(v.Results, result{r.Passed, r.Message, r.Untrusted})
		v.Passed = v.Passed && r.Passed
	}
	if v.Passed { // recorded even if the client hung up meanwhile
		if v.LabCompleted, err = s.repo.complete(context.WithoutCancel(ctx), sess, stepID); err != nil {
			return v, err
		}
	}
	s.notify(id, gin.H{"type": "step", "step_id": stepID, "passed": v.Passed, "lab_completed": v.LabCompleted})
	return v, nil
}

// notify sends an event to the terminals open on a session.
func (s *Service) notify(id string, event gin.H) {
	s.terminals.Range(func(ch, of any) bool {
		if of == id {
			select {
			case ch.(chan gin.H) <- event:
			default: // a terminal this far behind is stuck, never wait for it
			}
		}
		return true
	})
}

// gone closes the row of a sandbox the daemon says is gone and returns the
// reason to show: when api destroyed it, the row was closed first, with the real one.
func (s *Service) gone(ctx context.Context, id string, why pb.EndReason) string {
	state, reason := stopped, strings.ToLower(strings.TrimPrefix(why.String(), "END_REASON_")) // exit or oom
	switch why {
	case pb.EndReason_END_REASON_EXPIRED:
		state = expired
	case pb.EndReason_END_REASON_DESTROYED:
		state, reason = failed, "lost"
	}
	if err := s.end(ctx, id, state, reason); err != nil {
		log.Printf("end %s: %v", id, err) // reconcile finds it lost
	}
	if known, ok := s.reasons.Load(id); ok {
		return known.(string)
	}
	if sess, err := s.repo.get(ctx, id); err == nil && sess.State != failed {
		return sess.State // less precise, but reconcile emptied reasons since
	}
	return reason
}
