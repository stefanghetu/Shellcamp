// Package user is the account of the caller and the profiles.
package user

import (
	"context"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/auth"
	"github.com/ursus161/shellcamp/internal/policy"
)

// Profile of a private account has only the names, for others
type Profile struct {
	ID          int64      `json:"-"`
	Username    string     `json:"username"`
	DisplayName string     `json:"display_name"`
	Visibility  string     `json:"visibility"`
	Bio         string     `json:"bio"`
	AvatarURL   *string    `json:"avatar_url"`
	Role        string     `json:"role"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
	Progress    []Progress `json:"progress" gorm:"-"` // labs with at least one step done
}

type Progress struct {
	LabID     int64     `json:"lab_id"`
	Title     string    `json:"title"`
	Done      int       `json:"done"`
	Steps     int       `json:"steps"`
	LastStep  time.Time `json:"last_step_at"`
	Completed bool      `json:"completed"`
}

type Me struct {
	Profile
	ID    int64  `json:"id"`
	Email string `json:"email"`
}

type repo struct{ db *gorm.DB }

func (r repo) find(ctx context.Context, cond string, arg any) (m struct {
	Profile
	Email string
}, err error) {
	err = r.db.WithContext(ctx).Table("users").Where(cond, arg).Take(&m).Error
	return m, apperr.Found(err, "user")
}

// teaches tells if the user is an accepted student in a class of the teacher
func (r repo) teaches(ctx context.Context, teacherID, userID int64) (ok bool, err error) {
	err = r.db.WithContext(ctx).Raw(`SELECT EXISTS (
		SELECT 1 FROM classrooms c
		JOIN classroom_members s ON s.classroom_id = c.id AND s.user_id = ? AND s.role = 'student' AND s.status = 'accepted'
		LEFT JOIN classroom_members t ON t.classroom_id = c.id AND t.user_id = ? AND t.role = 'teacher' AND t.status = 'accepted'
		WHERE c.owner_id = ? OR t.user_id IS NOT NULL)`, userID, teacherID, teacherID).Scan(&ok).Error
	return ok, err
}

func (r repo) progress(ctx context.Context, userID int64) ([]Progress, error) {
	out := []Progress{}
	err := r.db.WithContext(ctx).Raw(`
		SELECT l.id AS lab_id, l.title, count(d.id) AS done, count(*) AS steps,
			max(d.completed_at) AS last_step, count(d.id) = count(*) AS completed
		FROM labs l
		JOIN lab_steps s ON s.lab_id = l.id
		LEFT JOIN step_completions d ON d.step_id = s.id AND d.user_id = ?
		WHERE l.status NOT IN ('draft', 'pending') AND l.id IN (
			SELECT s.lab_id FROM step_completions d JOIN lab_steps s ON s.id = d.step_id WHERE d.user_id = ?)
		GROUP BY l.id ORDER BY last_step DESC`, userID, userID).Scan(&out).Error
	return out, err
}

type Service struct{ repo repo }

func NewService(db *gorm.DB) *Service { return &Service{repo{db}} }

func (s *Service) profile(ctx context.Context, a policy.Actor, username string) (Profile, error) {
	m, err := s.repo.find(ctx, "username = ? AND banned_at IS NULL", strings.ToLower(username))
	if err != nil {
		return Profile{}, err
	}
	if m.Visibility == "private" && !a.Owns(&m.ID) {
		if ok, err := s.repo.teaches(ctx, a.ID, m.ID); !ok || err != nil {
			return Profile{Username: m.Username, DisplayName: m.DisplayName, Visibility: m.Visibility, Progress: []Progress{}}, err
		}
	}
	m.Progress, err = s.repo.progress(ctx, m.ID)
	return m.Profile, err
}

func (s *Service) me(ctx context.Context, a policy.Actor) (Me, error) {
	m, err := s.repo.find(ctx, "id = ?", a.ID)
	if err == nil {
		m.Progress, err = s.repo.progress(ctx, a.ID)
	}
	return Me{m.Profile, a.ID, m.Email}, err
}

// Changes are nil when not sent
type Changes struct {
	Email       *string `json:"email"`
	Password    string  `json:"password"` // the current one, to change the email
	DisplayName *string `json:"display_name"`
	Bio         *string `json:"bio"`
	AvatarURL   *string `json:"avatar_url"` // "" removes it
	Visibility  *string `json:"visibility"`
}

func (s *Service) update(ctx context.Context, a policy.Actor, ch Changes) (Me, error) {
	set := map[string]any{"updated_at": time.Now()}
	if v := ch.Email; v != nil {
		email, err := auth.CleanEmail(*v)
		if err != nil {
			return Me{}, err
		}
		old, err := s.repo.find(ctx, "id = ?", a.ID)
		if err == nil && email != old.Email {
			err = s.confirm(ctx, a, ch.Password)
		}
		if err != nil {
			return Me{}, err
		}
		set["email"] = email
	}
	if v := ch.DisplayName; v != nil {
		if utf8.RuneCountInString(*v) > 60 {
			return Me{}, apperr.BadRequest("the display name is too long")
		}
		set["display_name"] = strings.TrimSpace(*v)
	}
	if v := ch.Bio; v != nil {
		if utf8.RuneCountInString(*v) > 1000 {
			return Me{}, apperr.BadRequest("the bio is too long")
		}
		set["bio"] = *v
	}
	if v := ch.AvatarURL; v != nil {
		if u, err := url.Parse(*v); *v != "" && (err != nil || u.Scheme != "https" || u.Host == "" || len(*v) > 500) {
			return Me{}, apperr.BadRequest("the avatar must be an https link")
		}
		set["avatar_url"] = gorm.Expr("nullif(?, '')", *v)
	}
	if v := ch.Visibility; v != nil {
		if *v != "public" && *v != "private" {
			return Me{}, apperr.BadRequest("the visibility is public or private")
		}
		set["visibility"] = *v
	}
	err := s.repo.db.WithContext(ctx).Table("users").Where("id = ?", a.ID).Updates(set).Error
	if apperr.Violates(err, "users_email_key") {
		err = apperr.Conflict("there is already an account with this email")
	}
	if err != nil {
		return Me{}, err
	}
	return s.me(ctx, a)
}

// confirm asks for the password again
func (s *Service) confirm(ctx context.Context, a policy.Actor, password string) error {
	var hash string
	if err := s.repo.db.WithContext(ctx).Table("users").Select("password_hash").Where("id = ?", a.ID).Take(&hash).Error; err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return apperr.Forbidden("the current password is wrong")
	}
	return nil
}

// delete keeps their labs. An open sandbox is stopped by the next reconciliation.
func (s *Service) delete(ctx context.Context, a policy.Actor, password string) error {
	if a.Admin {
		return apperr.Conflict("an admin can't be deleted, ask another admin to make you a member first")
	}
	if err := s.confirm(ctx, a, password); err != nil {
		return err
	}
	err := s.repo.db.WithContext(ctx).Exec("DELETE FROM users WHERE id = ?", a.ID).Error
	if apperr.Violates(err, "classrooms_owner_id_fkey") {
		err = apperr.Conflict("delete your classes first")
	}
	return err
}

// password also logs out all devices
func (s *Service) password(ctx context.Context, a policy.Actor, old, next string) error {
	if err := auth.CheckPassword(next); err != nil {
		return err
	}
	if err := s.confirm(ctx, a, old); err != nil {
		return err
	}
	db := s.repo.db.WithContext(ctx)
	b, err := bcrypt.GenerateFromPassword([]byte(next), auth.Cost)
	if err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Table("users").Where("id = ?", a.ID).Updates(map[string]any{"password_hash": string(b), "updated_at": time.Now()}).Error; err != nil {
			return err
		}
		return tx.Exec("DELETE FROM refresh_tokens WHERE user_id = ?", a.ID).Error
	})
}

type Handler struct{ s *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

// Register adds the routes to g
func (h *Handler) Register(g *gin.RouterGroup) {
	g.GET("/users/:username", apperr.Do(200, func(c *gin.Context) (any, error) {
		return h.s.profile(c.Request.Context(), policy.From(c), c.Param("username"))
	}))
	m := g.Group("/me", policy.Member)
	m.GET("", apperr.Do(200, func(c *gin.Context) (any, error) {
		return h.s.me(c.Request.Context(), policy.From(c))
	}))
	m.PATCH("", apperr.Body(200, func(c *gin.Context, ch Changes) (any, error) {
		return h.s.update(c.Request.Context(), policy.From(c), ch)
	}))
	m.DELETE("", apperr.Body(204, func(c *gin.Context, in struct{ Password string }) (any, error) {
		return nil, h.s.delete(c.Request.Context(), policy.From(c), in.Password)
	}))
	m.PUT("/password", apperr.Body(204, func(c *gin.Context, in struct{ Old, New string }) (any, error) {
		return nil, h.s.password(c.Request.Context(), policy.From(c), in.Old, in.New)
	}))
}
