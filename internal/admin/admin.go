// Package admin manages users, labs, categories and images. Every change ends up in the audit log.
package admin

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
	"github.com/ursus161/shellcamp/internal/query"
)

type Service struct{ db *gorm.DB }

func NewService(db *gorm.DB) *Service { return &Service{db} }

// entry is one line of the audit log
type entry struct {
	action, targetType, targetID string
	metadata                     map[string]any
}

// change runs f and writes the log in the same transaction, so there is never one without the other
func (s *Service) change(ctx context.Context, a policy.Actor, e entry, f func(tx *gorm.DB) error) error {
	meta, err := json.Marshal(e.metadata)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := f(tx); err != nil {
			return err
		}
		return tx.Exec("INSERT INTO audit_log (actor_id, action, target_type, target_id, metadata) VALUES (?, ?, ?, ?, ?::jsonb)",
			a.ID, e.action, e.targetType, e.targetID, string(meta)).Error
	})
}

// updateOne is a 404 when the row is not there
func updateOne(tx *gorm.DB, table string, id int64, set map[string]any, what string) error {
	res := tx.Table(table).Where("id = ?", id).Updates(set)
	if res.Error == nil && res.RowsAffected == 0 {
		return apperr.NotFound(what)
	}
	return res.Error
}

type User struct {
	ID          int64      `json:"id"`
	Username    string     `json:"username"`
	Email       string     `json:"email"`
	DisplayName string     `json:"display_name"`
	Role        string     `json:"role"`
	BannedAt    *time.Time `json:"banned_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

var userSorts = map[string]query.Sort{"newest": {Key: "u.created_at", Type: "timestamptz", Desc: true}}

func (s *Service) users(ctx context.Context, v url.Values) (query.Page[User], error) {
	l, err := query.Parse(v, userSorts, "newest")
	if err != nil {
		return query.Page[User]{}, err
	}
	db := s.db.WithContext(ctx).Table("users u")
	if q := strings.TrimSpace(v.Get("q")); q != "" {
		db = db.Where("u.username ILIKE ? OR u.email ILIKE ?", query.Contains(q), query.Contains(q))
	}
	return query.Fetch[User](db, l, "u.id", "u.id, u.username, u.email, u.display_name, u.role, u.banned_at, u.created_at")
}

type userChange struct {
	Role   *string `json:"role"`
	Banned *bool   `json:"banned"`
}

func (s *Service) updateUser(ctx context.Context, a policy.Actor, id int64, ch userChange) error {
	if id == a.ID {
		return apperr.Conflict("you can't change your own account here") // there is always an admin left
	}
	set, meta := map[string]any{}, map[string]any{}
	if ch.Role != nil {
		if *ch.Role != "member" && *ch.Role != "admin" {
			return apperr.BadRequest("the role is member or admin")
		}
		set["role"], meta["role"] = *ch.Role, *ch.Role
	}
	if ch.Banned != nil {
		set["banned_at"], meta["banned"] = nil, *ch.Banned
		if *ch.Banned {
			set["banned_at"] = time.Now()
		}
	}
	if len(set) == 0 {
		return apperr.BadRequest("nothing to change")
	}
	set["updated_at"] = time.Now()
	return s.change(ctx, a, entry{"user.update", "user", strconv.FormatInt(id, 10), meta}, func(tx *gorm.DB) error {
		return updateOne(tx, "users", id, set, "user")
	})
}

type Lab struct {
	ID        int64     `json:"id"`
	Slug      string    `json:"slug"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	Author    *string   `json:"author"`
	UpdatedAt time.Time `json:"updated_at"`
}

var labSorts = map[string]query.Sort{"recent": {Key: "l.updated_at", Type: "timestamptz", Desc: true}}

func (s *Service) labs(ctx context.Context, v url.Values) (query.Page[Lab], error) {
	l, err := query.Parse(v, labSorts, "recent")
	if err != nil {
		return query.Page[Lab]{}, err
	}
	db := s.db.WithContext(ctx).Table("labs l").Joins("LEFT JOIN users u ON u.id = l.author_id")
	if q := strings.TrimSpace(v.Get("q")); q != "" {
		db = db.Where("l.title ILIKE ?", query.Contains(q))
	}
	return query.Fetch[Lab](db, l, "l.id", "l.id, l.slug, l.title, l.status, u.username AS author, l.updated_at")
}

// updateLab archives a lab or puts it back, the rest of the editing is on the lab routes
func (s *Service) updateLab(ctx context.Context, a policy.Actor, id int64, status string) error {
	if status != "published" && status != "archived" {
		return apperr.BadRequest("the status is published or archived")
	}
	return s.change(ctx, a, entry{"lab.update", "lab", strconv.FormatInt(id, 10), map[string]any{"status": status}}, func(tx *gorm.DB) error {
		// drafts are not ours to publish
		return updateOne(tx.Where("status <> 'draft'"), "labs", id, map[string]any{"status": status, "updated_at": time.Now()}, "lab")
	})
}

var slugFormat = regexp.MustCompile(`^[a-z0-9-]{2,40}$`)

func (s *Service) addCategory(ctx context.Context, a policy.Actor, slug, name string) error {
	if name = strings.TrimSpace(name); name == "" || !slugFormat.MatchString(slug) {
		return apperr.BadRequest("a category needs a name, and a slug of 2 to 40 lowercase letters, digits or -")
	}
	err := s.change(ctx, a, entry{"category.create", "category", slug, map[string]any{"name": name}}, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO categories (slug, name, sort_order) SELECT ?, ?, coalesce(max(sort_order), 0) + 1 FROM categories", slug, name).Error
	})
	if apperr.Violates(err, "categories_slug_key") {
		return apperr.Conflict("there is already a category with this slug")
	}
	return err
}

type Image struct {
	ID          int64   `json:"id"`
	Slug        string  `json:"slug"`
	Version     string  `json:"version"`
	Description string  `json:"description"`
	Base        *string `json:"base"`
	Status      string  `json:"status"`
	Digest      *string `json:"digest"`
	SizeBytes   *int64  `json:"size_bytes"`
	Labs        int64   `json:"labs"`
}

func (s *Service) images(ctx context.Context) ([]Image, error) {
	out := []Image{}
	err := s.db.WithContext(ctx).Table("images i").Joins("LEFT JOIN images b ON b.id = i.base_image_id").
		Select(`i.*, b.slug || ':' || b.version AS base, (SELECT count(*) FROM labs l WHERE l.image_id = i.id) AS labs`).
		Order("i.slug, i.version DESC").Scan(&out).Error
	return out, err
}

func (s *Service) updateImage(ctx context.Context, a policy.Actor, id int64, status string) error {
	if status != "ready" && status != "deprecated" {
		return apperr.BadRequest("the status is ready or deprecated")
	}
	return s.change(ctx, a, entry{"image.update", "image", strconv.FormatInt(id, 10), map[string]any{"status": status}}, func(tx *gorm.DB) error {
		return updateOne(tx, "images", id, map[string]any{"status": status, "updated_at": time.Now()}, "image")
	})
}

type AuditEntry struct {
	ID         int64           `json:"id"`
	Actor      *string         `json:"actor"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Metadata   json.RawMessage `json:"metadata"`
	CreatedAt  time.Time       `json:"created_at"`
}

var auditSorts = map[string]query.Sort{"newest": {Key: "a.created_at", Type: "timestamptz", Desc: true}}

func (s *Service) audit(ctx context.Context, v url.Values) (query.Page[AuditEntry], error) {
	l, err := query.Parse(v, auditSorts, "newest")
	if err != nil {
		return query.Page[AuditEntry]{}, err
	}
	db := s.db.WithContext(ctx).Table("audit_log a").Joins("LEFT JOIN users u ON u.id = a.actor_id")
	return query.Fetch[AuditEntry](db, l, "a.id", "a.id, u.username AS actor, a.action, a.target_type, a.target_id, a.metadata, a.created_at")
}

type Handler struct{ s *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

// Register puts the admin routes on g, the /api/v1 group
func (h *Handler) Register(g *gin.RouterGroup) {
	m := g.Group("/admin", policy.Admin)
	m.GET("/users", func(c *gin.Context) {
		out, err := h.s.users(c.Request.Context(), c.Request.URL.Query())
		apperr.Answer(c, 200, out, err)
	})
	m.PATCH("/users/:id", apperr.Body(204, func(c *gin.Context, in userChange) (any, error) {
		return nil, h.s.updateUser(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), in)
	}))
	m.GET("/labs", func(c *gin.Context) {
		out, err := h.s.labs(c.Request.Context(), c.Request.URL.Query())
		apperr.Answer(c, 200, out, err)
	})
	m.PATCH("/labs/:id", status(h.s.updateLab))
	m.POST("/categories", apperr.Body(201, func(c *gin.Context, in struct{ Slug, Name string }) (any, error) {
		return gin.H{"slug": in.Slug}, h.s.addCategory(c.Request.Context(), policy.From(c), in.Slug, in.Name)
	}))
	m.GET("/images", func(c *gin.Context) {
		out, err := h.s.images(c.Request.Context())
		apperr.Answer(c, 200, gin.H{"items": out}, err)
	})
	m.PATCH("/images/:id", status(h.s.updateImage))
	m.GET("/audit", func(c *gin.Context) {
		out, err := h.s.audit(c.Request.Context(), c.Request.URL.Query())
		apperr.Answer(c, 200, out, err)
	})
}

// status is the handler of the two routes that only change a status
func status(f func(context.Context, policy.Actor, int64, string) error) gin.HandlerFunc {
	return apperr.Body(204, func(c *gin.Context, in struct{ Status string }) (any, error) {
		return nil, f(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), in.Status)
	})
}
