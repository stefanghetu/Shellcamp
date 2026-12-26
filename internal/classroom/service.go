package classroom

import (
	"context"
	"crypto/rand"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

type Service struct{ repo repo }

func NewService(db *gorm.DB) *Service { return &Service{repo{db}} }

type Input struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	JoinMode    string `json:"join_mode"`
}

func (in *Input) check() error {
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 80:
		return apperr.BadRequest("the name must have between 1 and 80 characters")
	case utf8.RuneCountInString(in.Description) > 1000:
		return apperr.BadRequest("the description is too long")
	case in.JoinMode != "open" && in.JoinMode != "request":
		return apperr.BadRequest("join_mode is open or request")
	}
	return nil
}

// newCode is 40 random bits
func newCode() string { return rand.Text()[:8] }

func (s *Service) create(ctx context.Context, a policy.Actor, in Input) (Classroom, error) {
	if err := in.check(); err != nil {
		return Classroom{}, err
	}
	id, err := s.repo.create(ctx, a.ID, in, newCode())
	if err != nil {
		return Classroom{}, err
	}
	return s.get(ctx, a, id)
}

// find is the classroom if the caller is in it. An admin counts as its owner.
func (s *Service) find(ctx context.Context, a policy.Actor, id int64) (Classroom, error) {
	c, err := s.repo.find(ctx, a.ID, "c.id = ?", id)
	if err != nil {
		return c, err
	}
	if a.Admin {
		c.Role = "owner"
	}
	if c.Role == "" {
		return Classroom{}, apperr.NotFound("classroom")
	}
	if !c.teaches() {
		c.JoinCode = ""
	}
	return c, nil
}

func (c Classroom) teaches() bool { return c.Role == "owner" || c.Role == "teacher" }

func (s *Service) get(ctx context.Context, a policy.Actor, id int64) (Classroom, error) {
	c, err := s.find(ctx, a, id)
	if err != nil || c.Role == "pending" { // only the name until accepted
		return c, err
	}
	if c.Labs, err = s.repo.labs(ctx, id, a.ID); err == nil && c.teaches() {
		c.Members, err = s.repo.members(ctx, id)
	}
	return c, err
}

func (s *Service) taught(ctx context.Context, a policy.Actor, id int64) (Classroom, error) {
	c, err := s.find(ctx, a, id)
	if err == nil && !c.teaches() {
		err = apperr.Forbidden("teachers only")
	}
	return c, err
}

func (s *Service) owned(ctx context.Context, a policy.Actor, id int64) (Classroom, error) {
	c, err := s.find(ctx, a, id)
	if err == nil && c.Role != "owner" {
		err = apperr.Forbidden("only the owner of the classroom can do this")
	}
	return c, err
}

func (s *Service) mine(ctx context.Context, a policy.Actor) ([]Classroom, error) {
	list, err := s.repo.mine(ctx, a.ID)
	for i := range list {
		if !list[i].teaches() {
			list[i].JoinCode = ""
		}
	}
	return list, err
}

func (s *Service) update(ctx context.Context, a policy.Actor, id int64, in Input) (Classroom, error) {
	if err := in.check(); err != nil {
		return Classroom{}, err
	}
	if _, err := s.owned(ctx, a, id); err != nil {
		return Classroom{}, err
	}
	if err := s.repo.update(ctx, id, map[string]any{"name": in.Name, "description": in.Description, "join_mode": in.JoinMode}); err != nil {
		return Classroom{}, err
	}
	return s.get(ctx, a, id)
}

// rotateCode makes the old code useless
func (s *Service) rotateCode(ctx context.Context, a policy.Actor, id int64) (Classroom, error) {
	if _, err := s.taught(ctx, a, id); err != nil {
		return Classroom{}, err
	}
	if err := s.repo.update(ctx, id, map[string]any{"join_code": newCode()}); err != nil {
		return Classroom{}, err
	}
	return s.find(ctx, a, id)
}

func (s *Service) delete(ctx context.Context, a policy.Actor, id int64) error {
	if _, err := s.owned(ctx, a, id); err != nil {
		return err
	}
	return s.repo.delete(ctx, id)
}

func (s *Service) join(ctx context.Context, a policy.Actor, code string) (Classroom, error) {
	c, err := s.repo.find(ctx, a.ID, "c.join_code = ?", strings.ToUpper(strings.TrimSpace(code)))
	if err != nil {
		return Classroom{}, err
	}
	if c.Role == "" {
		status := "accepted"
		if c.JoinMode == "request" {
			status = "pending"
		}
		if err := s.repo.join(ctx, c.ID, a.ID, status); err != nil {
			return Classroom{}, err
		}
	}
	return s.get(ctx, a, c.ID)
}

// MemberChange accepts a request or changes the role
type MemberChange struct {
	Accept bool   `json:"accept"`
	Role   string `json:"role"`
}

func (s *Service) changeMember(ctx context.Context, a policy.Actor, id, userID int64, ch MemberChange) error {
	set := map[string]any{}
	if ch.Accept {
		set["status"] = "accepted"
	}
	allowed := s.taught
	if ch.Role != "" {
		if ch.Role != "student" && ch.Role != "teacher" {
			return apperr.BadRequest("the role is student or teacher")
		}
		set["role"] = ch.Role
		allowed = s.owned // a teacher can't make other teachers
	}
	if len(set) == 0 {
		return apperr.BadRequest("nothing to change")
	}
	if _, err := allowed(ctx, a, id); err != nil {
		return err
	}
	return s.repo.updateMember(ctx, id, userID, set)
}

// removeMember also refuses a request or leaves
func (s *Service) removeMember(ctx context.Context, a policy.Actor, id, userID int64) error {
	c, err := s.find(ctx, a, id)
	if err != nil {
		return err
	}
	if userID != a.ID && c.Role != "owner" {
		if !c.teaches() {
			return apperr.Forbidden("teachers only")
		}
		members, err := s.repo.members(ctx, id)
		if err != nil {
			return err
		}
		for _, m := range members {
			if m.UserID == userID && m.Role == "teacher" {
				return apperr.Forbidden("only the owner can remove a teacher")
			}
		}
	}
	return s.repo.removeMember(ctx, id, userID)
}

func (s *Service) assign(ctx context.Context, a policy.Actor, id, labID int64, due *time.Time) error {
	if due != nil && due.Before(time.Now()) {
		return apperr.BadRequest("the due date must be in the future")
	}
	if _, err := s.taught(ctx, a, id); err != nil {
		return err
	}
	return s.repo.assign(ctx, a, id, labID, due)
}

func (s *Service) unassign(ctx context.Context, a policy.Actor, id, labID int64) error {
	if _, err := s.taught(ctx, a, id); err != nil {
		return err
	}
	return s.repo.unassign(ctx, id, labID)
}

func (s *Service) scores(ctx context.Context, a policy.Actor, id int64) ([]Score, error) {
	if _, err := s.taught(ctx, a, id); err != nil {
		return nil, err
	}
	return s.repo.scores(ctx, id)
}
