// Package lab is the lab catalog: handler -> service -> repository.
package lab

import (
	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/query"
	"github.com/ursus161/shellcamp/internal/web"
)

type Handler struct{ s *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

// Register puts the lab routes on g, which is the /api/v1 group.
func (h *Handler) Register(g *gin.RouterGroup) {
	g.GET("/labs", h.list)
}

func (h *Handler) list(c *gin.Context) {
	q := c.Request.URL.Query()
	page, err := query.ParsePage(q, sorts)
	if err != nil {
		web.Fail(c, err)
		return
	}
	f, err := parseFilter(q)
	if err != nil {
		web.Fail(c, err)
		return
	}
	labs, next, err := h.s.Catalog(c.Request.Context(), f, page)
	if err != nil {
		web.Fail(c, err)
		return
	}
	web.List(c, labs, web.Meta{Limit: page.Limit, NextCursor: next, HasMore: next != nil})
}
