// Package classroom is teachers, their students and the labs they get.
package classroom

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

type Handler struct{ s *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

// Register puts the classroom routes on g, the /api/v1 group
func (h *Handler) Register(g *gin.RouterGroup) {
	m := g.Group("", policy.Member)
	m.GET("/me/classrooms", func(c *gin.Context) {
		out, err := h.s.mine(c.Request.Context(), policy.From(c))
		apperr.Answer(c, 200, gin.H{"items": out}, err)
	})
	m.POST("/classrooms", apperr.Body(201, func(c *gin.Context, in Input) (any, error) {
		return h.s.create(c.Request.Context(), policy.From(c), in)
	}))
	m.POST("/classrooms/join", apperr.Body(200, func(c *gin.Context, in struct{ Code string }) (any, error) {
		return h.s.join(c.Request.Context(), policy.From(c), in.Code)
	}))

	m = m.Group("/classrooms/:id")
	m.GET("", func(c *gin.Context) {
		out, err := h.s.get(c.Request.Context(), policy.From(c), apperr.ID(c, "id"))
		apperr.Answer(c, 200, out, err)
	})
	m.PUT("", apperr.Body(200, func(c *gin.Context, in Input) (any, error) {
		return h.s.update(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), in)
	}))
	m.DELETE("", func(c *gin.Context) {
		apperr.Answer(c, 204, nil, h.s.delete(c.Request.Context(), policy.From(c), apperr.ID(c, "id")))
	})
	m.POST("/code", func(c *gin.Context) {
		out, err := h.s.rotateCode(c.Request.Context(), policy.From(c), apperr.ID(c, "id"))
		apperr.Answer(c, 200, out, err)
	})
	m.GET("/scores", func(c *gin.Context) {
		out, err := h.s.scores(c.Request.Context(), policy.From(c), apperr.ID(c, "id"))
		apperr.Answer(c, 200, gin.H{"items": out}, err)
	})
	m.PATCH("/members/:userId", apperr.Body(204, func(c *gin.Context, in MemberChange) (any, error) {
		return nil, h.s.changeMember(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), apperr.ID(c, "userId"), in)
	}))
	m.DELETE("/members/:userId", func(c *gin.Context) {
		apperr.Answer(c, 204, nil, h.s.removeMember(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), apperr.ID(c, "userId")))
	})
	m.PUT("/labs/:labId", apperr.Body(204, func(c *gin.Context, in struct {
		DueAt *time.Time `json:"due_at"`
	}) (any, error) {
		return nil, h.s.assign(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), apperr.ID(c, "labId"), in.DueAt)
	}))
	m.DELETE("/labs/:labId", func(c *gin.Context) {
		apperr.Answer(c, 204, nil, h.s.unassign(c.Request.Context(), policy.From(c), apperr.ID(c, "id"), apperr.ID(c, "labId")))
	})
}
