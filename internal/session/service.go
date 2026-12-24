// Package session runs lab sandboxes; reconcile syncs the table with shellcampd.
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

// Error is an answer for the client; other errors are a bare 500.
type Error struct {
	Status    int
	Message   string
	SessionID string // the live session in the way
}

func (e *Error) Error() string { return e.Message }

func refuse(status int, msg string) error { return &Error{Status: status, Message: msg} }

// Session is a row of sessions. Its id also names the sandbox.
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

// Step is a lab step as users see it, without its check_spec.
type Step struct {
	ID           int64  `json:"id"`
	Title        string `json:"title"`
	Instructions string `json:"instructions"`
	Hint         string `json:"hint"`
	Completed    bool   `json:"completed"` // by the owner, in this or an earlier session
}

// usable says why a session has no sandbox to work with right now.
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
	// Image replaces every lab's image when set, for development.
	Image string
	// Profile applies to all sessions when set, for development.
	// shortcut: else images named *-syslab get syslab, and limits are fixed; read both from the images table.
	Profile pb.Profile

	repo   repo
	daemon pb.SandboxServiceClient
	born   time.Time      // starting rows from before this belong to a dead api
	misses map[string]int // passes in a row without a listing; reconcile only

	// shortcut: one process only, move to postgres to run more than one api.
	tickets   sync.Map // value -> ticket
	terminals sync.Map // channel -> session id
	reasons   sync.Map // session id -> why it ended; emptied by reconcile
	verified  sync.Map // session id -> last verify; emptied by reconcile
}

func NewService(db *gorm.DB, daemon pb.SandboxServiceClient) *Service {
	return &Service{repo: repo{db}, daemon: daemon, born: time.Now()}
}

// start returns the user's live session of the lab, or a new one.
// Another lab's live session is a conflict.
func (s *Service) start(ctx context.Context, a Actor, labID int64) (sess Session, created bool, err error) {
	lab, err := s.repo.lab(ctx, a, labID)
	if err != nil {
		return sess, false, err
	}
	if !lab.Ready {
		return sess, false, refuse(409, "the image of this lab is not ready")
	}
	// from here a hang-up changes nothing; row and sandbox must not split
	ctx = context.WithoutCancel(ctx)
	if err := s.expire(ctx); err != nil { // unreconciled expired rows must not block the start
		return sess, false, err
	}
	if _, err := s.list(ctx); err != nil { // nor must a shell that ended with no terminal open
		log.Printf("list: %v", err)
	}
	sess = Session{UserID: a.ID, LabID: labID, ImageID: lab.ImageID, State: starting, ExpiresAt: time.Now().Add(firstLife)}
	if created, err = s.repo.claim(ctx, &sess); err != nil {
		return sess, false, err
	}
	if sess.LabID != labID {
		return sess, false, &Error{409, "you already have a session of another lab, stop it first", sess.ID}
	}
	if created {
		if err := s.launch(ctx, sess); err != nil {
			return sess, false, err
		}
	}
	sess, err = s.get(ctx, a, sess.ID)
	return sess, created, err
}

// launch makes the sandbox of a starting session and marks it running.
// The daemon ignores repeated creates, so a crashed api's start finishes here.
func (s *Service) launch(ctx context.Context, sess Session) error {
	images, err := s.repo.images(ctx, sess.ImageID)
	if err != nil {
		return err // reconcile finishes it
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
			return err // reconcile closes it
		}
		if status.Code(err) == codes.ResourceExhausted {
			return refuse(503, "no free sandboxes, try again later")
		}
		return refuse(502, "could not start the sandbox")
	}
	ok, err := s.repo.activate(ctx, sess.ID, time.Now())
	if err != nil {
		return err // reconcile finishes it
	}
	if !ok { // stopped while starting, or user deleted
		s.destroy(ctx, sess.ID)
		return refuse(409, "the session was stopped while it was starting")
	}
	return nil
}

// end closes the row first, so terminals can tell why the sandbox went.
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

// expire closes the rows out of time.
func (s *Service) expire(ctx context.Context) error {
	return s.endAll(ctx, expired, "expired", "expires_at <= ?", time.Now())
}

// destroy removes an ended session's sandbox; reconcile retries on failure.
func (s *Service) destroy(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), destroyTimeout)
	defer cancel()
	if _, err := s.daemon.Destroy(ctx, &pb.DestroyRequest{SessionId: id}); err != nil {
		log.Printf("destroy %s: %v", id, err)
	}
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// get loads a session for its owner, an admin, or a teacher of a classroom
// with both the lab and the owner; for others it does not exist.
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

// watchable lists live sessions the actor may watch; -max-sessions bounds them.
func (s *Service) watchable(ctx context.Context, a Actor) ([]Session, error) {
	if a.Admin {
		return s.repo.live(ctx)
	}
	return s.repo.live(ctx, taught(a.ID))
}

// stop ends a session for its owner or an admin; ended ones are fine.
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

// verdict is the result of one verify. LabCompleted: the user now has every step.
type verdict struct {
	Passed       bool     `json:"passed"`
	Results      []result `json:"results"`
	LabCompleted bool     `json:"lab_completed"`
}

type result struct {
	Passed    bool   `json:"passed"`
	Message   string `json:"message"`
	Untrusted bool   `json:"untrusted"` // a script in the sandbox checks it; root there can fake it
}

// verify runs a step's checks and records the step if all pass.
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
	if v.Passed { // recorded even if the client hung up
		if v.LabCompleted, err = s.repo.complete(context.WithoutCancel(ctx), sess, stepID); err != nil {
			return v, err
		}
	}
	s.notify(id, gin.H{"type": "step", "step_id": stepID, "passed": v.Passed, "lab_completed": v.LabCompleted})
	return v, nil
}

// notify sends an event to a session's open terminals.
func (s *Service) notify(id string, event gin.H) {
	s.terminals.Range(func(ch, of any) bool {
		if of == id {
			select {
			case ch.(chan gin.H) <- event:
			default: // a terminal this far behind is stuck; skip it
			}
		}
		return true
	})
}

// gone closes the row of a sandbox that is gone and returns the reason to show:
// when api destroyed it, the one stored first.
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
		return sess.State // less precise: reconcile emptied the reasons since
	}
	return reason
}
