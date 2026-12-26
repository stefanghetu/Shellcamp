// Package landing has the numbers and the labs on the first page.
package landing

import (
	"context"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/lab"
)

type Landing struct {
	Labs         int64          `json:"labs"`
	Users        int64          `json:"users"`
	StepsDone    int64          `json:"steps_done"`
	LiveSessions int64          `json:"live_sessions"`
	NewestLabs   []lab.Card     `json:"newest_labs" gorm:"-"`
	PopularLabs  []lab.Card     `json:"popular_labs" gorm:"-"`
	Categories   []lab.Category `json:"categories" gorm:"-"`
}

type Handler struct {
	db   *gorm.DB
	labs *lab.Service

	mu    sync.Mutex
	last  Landing
	until time.Time
}

func NewHandler(db *gorm.DB, labs *lab.Service) *Handler { return &Handler{db: db, labs: labs} }

// get counts at most every 30 seconds, it's the page everybody opens
func (h *Handler) get(ctx context.Context) (Landing, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Now().Before(h.until) {
		return h.last, nil
	}
	var l Landing
	err := h.db.WithContext(ctx).Raw(`SELECT
		(SELECT count(*) FROM labs WHERE status = 'published' AND visibility = 'public') AS labs,
		(SELECT count(*) FROM users WHERE banned_at IS NULL) AS users,
		(SELECT count(*) FROM step_completions) AS steps_done,
		(SELECT count(*) FROM sessions WHERE state = 'running') AS live_sessions`).Scan(&l).Error
	if err == nil {
		l.NewestLabs, err = h.labs.First(ctx, "newest", 6)
	}
	if err == nil {
		l.PopularLabs, err = h.labs.First(ctx, "popular", 6)
	}
	if err == nil {
		l.Categories, err = h.labs.Categories(ctx)
	}
	if err == nil {
		h.last, h.until = l, time.Now().Add(30*time.Second)
	}
	return l, err
}

// Register puts the landing route on g, the /api/v1 group
func (h *Handler) Register(g *gin.RouterGroup) {
	g.GET("/landing", func(c *gin.Context) {
		l, err := h.get(c.Request.Context())
		apperr.Answer(c, 200, l, err)
	})
}
