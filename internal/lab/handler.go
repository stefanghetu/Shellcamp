// Package lab is the lab catalog, the page of a lab and its editor.
package lab

import (
	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

type Handler struct{ s *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

// Register adds the routes to g
func (h *Handler) Register(g *gin.RouterGroup) {
	g.GET("/labs", apperr.Do(200, func(c *gin.Context) (any, error) {
		return h.s.catalog(c.Request.Context(), c.Request.URL.Query())
	}))
	g.GET("/categories", apperr.Do(200, func(c *gin.Context) (any, error) {
		out, err := h.s.repo.categories(c.Request.Context())
		return gin.H{"items": out}, err
	}))
	g.GET("/labs/:id", apperr.Do(200, func(c *gin.Context) (any, error) {
		return h.s.get(c.Request.Context(), policy.From(c), apperr.ID(c, "id"))
	}))

	m := g.Group("", policy.Member)
	m.GET("/images", apperr.Do(200, func(c *gin.Context) (any, error) {
		out, err := h.s.repo.images(c.Request.Context())
		return gin.H{"items": out}, err
	}))
	m.GET("/me/labs", apperr.Do(200, func(c *gin.Context) (any, error) {
		return h.s.mine(c.Request.Context(), policy.From(c), c.Request.URL.Query())
	}))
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
		m.POST("/labs/:id/"+path, apperr.Do(200, func(c *gin.Context) (any, error) {
			return h.s.setStatus(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), status)
		}))
	}
}
