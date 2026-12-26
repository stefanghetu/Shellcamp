package lab

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
	"github.com/ursus161/shellcamp/internal/query"
	"github.com/ursus161/shellcamp/internal/sandbox/checks"
)

type Service struct{ repo repo }

func NewService(db *gorm.DB) *Service { return &Service{repo{db}} }

func (s *Service) catalog(ctx context.Context, v url.Values) (query.Page[Card], error) {
	l, err := query.Parse(v, sorts, "newest")
	if err != nil {
		return query.Page[Card]{}, err
	}
	f := filter{category: v.Get("category"), difficulty: v.Get("difficulty"), search: strings.TrimSpace(v.Get("q"))}
	if m := v.Get("minutes"); m != "" {
		if f.minutes, err = strconv.Atoi(m); err != nil || f.minutes < 1 || f.minutes > 600 {
			return query.Page[Card]{}, apperr.BadRequest("minutes must be between 1 and 600")
		}
	}
	if len(f.search) > 100 || !utf8.ValidString(f.search) || strings.ContainsRune(f.search, 0) {
		return query.Page[Card]{}, apperr.BadRequest("the search is too long or not text")
	}
	return s.repo.catalog(ctx, f, l)
}

func (s *Service) mine(ctx context.Context, a policy.Actor, v url.Values) (query.Page[Card], error) {
	l, err := query.Parse(v, mySorts, "recent")
	if err != nil {
		return query.Page[Card]{}, err
	}
	return s.repo.mine(ctx, a.ID, l)
}

// get is for everyone who can open the lab if it is published, otherwise only for who can edit it
func (s *Service) get(ctx context.Context, a policy.Actor, id int64) (Lab, error) {
	l, err := s.repo.lab(ctx, id, a.ID)
	if err != nil {
		return l, err
	}
	l.CanEdit = a.Owns(l.AuthorID)
	if !l.CanEdit {
		if ok, err := s.repo.canOpen(ctx, a, id); err != nil {
			return Lab{}, err
		} else if !ok || l.Status != "published" {
			return Lab{}, apperr.NotFound("lab")
		}
		for i := range l.Steps {
			l.Steps[i].CheckSpec = nil
		}
	}
	return l, nil
}

// editable is get, for changes
func (s *Service) editable(ctx context.Context, a policy.Actor, id int64) (Lab, error) {
	l, err := s.get(ctx, a, id)
	if err == nil && !l.CanEdit {
		err = apperr.Forbidden("only its author can change this lab")
	}
	return l, err
}

// Input is a lab as the editor sends it, always whole
type Input struct {
	Slug             string `json:"slug"`
	Title            string `json:"title"`
	Summary          string `json:"summary"`
	Description      string `json:"description"`
	Category         string `json:"category"`
	ImageID          int64  `json:"image_id"`
	Difficulty       string `json:"difficulty"`
	EstimatedMinutes int    `json:"estimated_minutes"`
	Visibility       string `json:"visibility"`
	Steps            []Step `json:"steps"`
}

const maxSteps = 30

var slugFormat = regexp.MustCompile(`^[a-z0-9-]{3,60}$`)

func (in *Input) check() error {
	in.Title = strings.TrimSpace(in.Title)
	switch {
	case !slugFormat.MatchString(in.Slug):
		return apperr.BadRequest("the slug must have 3 to 60 lowercase letters, digits or -")
	case in.Title == "" || len(in.Title) > 120:
		return apperr.BadRequest("the title must have between 1 and 120 characters")
	case len(in.Summary) > 300:
		return apperr.BadRequest("the summary is too long")
	case !slices.Contains([]string{"beginner", "intermediate", "advanced"}, in.Difficulty):
		return apperr.BadRequest("the difficulty is beginner, intermediate or advanced")
	case !slices.Contains([]string{"public", "unlisted", "private"}, in.Visibility):
		return apperr.BadRequest("the visibility is public, unlisted or private")
	case in.EstimatedMinutes < 1 || in.EstimatedMinutes > 600:
		return apperr.BadRequest("the estimated minutes must be between 1 and 600")
	case len(in.Steps) > maxSteps:
		return apperr.BadRequest(fmt.Sprintf("at most %d steps", maxSteps))
	}
	seen := map[int64]bool{}
	for i := range in.Steps {
		st := &in.Steps[i]
		if st.Title = strings.TrimSpace(st.Title); st.Title == "" {
			return apperr.BadRequest(fmt.Sprintf("step %d has no title", i+1))
		}
		if st.ID != 0 && seen[st.ID] {
			return apperr.BadRequest(fmt.Sprintf("step %d is there twice", i+1))
		}
		seen[st.ID] = true
		// a bad spec would only show up as an error for the student
		if _, err := checks.ParseSpec(st.CheckSpec); err != nil {
			return apperr.BadRequest(fmt.Sprintf("step %d: %v", i+1, err))
		}
	}
	return nil
}

func (s *Service) create(ctx context.Context, a policy.Actor, in Input) (Lab, error) {
	return s.save(ctx, a, Lab{}, in)
}

func (s *Service) update(ctx context.Context, a policy.Actor, id int64, in Input) (Lab, error) {
	old, err := s.editable(ctx, a, id)
	if err != nil {
		return old, err
	}
	if old.Status == "published" && len(in.Steps) == 0 {
		return old, errNoSteps
	}
	return s.save(ctx, a, old, in)
}

var errNoSteps = apperr.Conflict("a published lab needs at least one step")

func (s *Service) save(ctx context.Context, a policy.Actor, old Lab, in Input) (Lab, error) {
	if err := in.check(); err != nil {
		return old, err
	}
	// a lab can stay on an image that was deprecated since
	if in.ImageID != old.ImageID {
		if ok, err := s.repo.imageReady(ctx, in.ImageID); err != nil {
			return old, err
		} else if !ok {
			return old, apperr.BadRequest("this image does not exist or is not ready")
		}
	}
	id, err := s.repo.save(ctx, old.ID, a.ID, in)
	if apperr.Violates(err, "labs_slug_key") {
		err = apperr.Conflict("there is already a lab with this slug")
	}
	if err != nil {
		return old, err
	}
	return s.get(ctx, a, id)
}

func (s *Service) setStatus(ctx context.Context, a policy.Actor, id int64, status string) (Lab, error) {
	l, err := s.editable(ctx, a, id)
	if err != nil {
		return l, err
	}
	if status == "published" && len(l.Steps) == 0 {
		return l, errNoSteps
	}
	if status == "archived" && l.Status == "draft" {
		return l, apperr.Conflict("a draft can be deleted, not archived")
	}
	if err := s.repo.setStatus(ctx, id, status); err != nil {
		return l, err
	}
	return s.get(ctx, a, id)
}

func (s *Service) delete(ctx context.Context, a policy.Actor, id int64) error {
	l, err := s.editable(ctx, a, id)
	if err != nil {
		return err
	}
	if l.Status != "draft" {
		return apperr.Conflict("only drafts can be deleted, archive it instead")
	}
	err = s.repo.delete(ctx, id)
	if apperr.Violates(err, "sessions_lab_id_fkey") {
		err = apperr.Conflict("you already tried this draft in a session, it has to stay")
	}
	return err
}

// First are the first n labs of the catalog in one of its sorts, for the landing page
func (s *Service) First(ctx context.Context, sort string, n int) ([]Card, error) {
	page, err := s.catalog(ctx, url.Values{"sort": {sort}, "limit": {strconv.Itoa(n)}})
	return page.Items, err
}

// Categories are all of them, with how many labs each has
func (s *Service) Categories(ctx context.Context) ([]Category, error) { return s.repo.categories(ctx) }
