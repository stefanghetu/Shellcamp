// Package lab is the lab catalog, the page of a lab and its editor.
package lab

import (
	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

type Handler struct{ s *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

// Register puts the lab routes on g, the /api/v1 group
func (h *Handler) Register(g *gin.RouterGroup) {
	g.GET("/labs", func(c *gin.Context) {
		page, err := h.s.catalog(c.Request.Context(), c.Request.URL.Query())
		apperr.Answer(c, 200, page, err)
	})
	g.GET("/categories", func(c *gin.Context) {
		out, err := h.s.repo.categories(c.Request.Context())
		apperr.Answer(c, 200, gin.H{"items": out}, err)
	})
	g.GET("/labs/:id", func(c *gin.Context) {
		l, err := h.s.get(c.Request.Context(), policy.From(c), apperr.ID(c, "id"))
		apperr.Answer(c, 200, l, err)
	})

	m := g.Group("", policy.Member)
	m.GET("/images", func(c *gin.Context) {
		out, err := h.s.repo.images(c.Request.Context())
		apperr.Answer(c, 200, gin.H{"items": out}, err)
	})
	m.GET("/me/labs", func(c *gin.Context) {
		page, err := h.s.mine(c.Request.Context(), policy.From(c), c.Request.URL.Query())
		apperr.Answer(c, 200, page, err)
	})
	m.POST("/labs", apperr.Body(201, func(c *gin.Context, in Input) (any, error) {
		return h.s.create(c.Request.Context(), policy.From(c), in)
	}))
	m.PUT("/labs/:id", apperr.Body(200, func(c *gin.Context, in Input) (any, error) {
		return h.s.update(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), in)
	}))
	m.DELETE("/labs/:id", func(c *gin.Context) {
		apperr.Answer(c, 204, nil, h.s.delete(c.Request.Context(), policy.From(c), apperr.ID(c, "id")))
	})
	for path, status := range map[string]string{"publish": "published", "archive": "archived"} {
		m.POST("/labs/:id/"+path, func(c *gin.Context) {
			l, err := h.s.setStatus(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), status)
			apperr.Answer(c, 200, l, err)
		})
	}
}
