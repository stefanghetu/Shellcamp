// Package lab is the lab catalog.
package lab

import (
	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/apperr"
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
}
