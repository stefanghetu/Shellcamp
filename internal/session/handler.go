package session

import (
	"errors"
	"log"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
)

type Handler struct {
	s   *Service
	who func(*gin.Context) Actor
}

// NewHandler takes the function that says who the caller of a request is, a zero Actor for nobody.
func NewHandler(s *Service, who func(*gin.Context) Actor) *Handler { return &Handler{s, who} }

// Register puts the session routes on g, which is the /api/v1 group.
func (h *Handler) Register(g *gin.RouterGroup) {
	g.GET("/sessions/:id/terminal", h.terminal) // the ticket says who it is
	m := g.Group("", func(c *gin.Context) {
		if h.who(c).ID == 0 {
			answer(c, 0, nil, refuse(401, "log in first"))
		}
	})
	m.POST("/labs/:id/sessions", h.start)
	m.GET("/me/sessions", h.mine)
	m.GET("/sessions", func(c *gin.Context) {
		rows, err := h.s.watchable(c.Request.Context(), h.who(c))
		answer(c, 200, gin.H{"sessions": append([]Session{}, rows...), "admin": h.who(c).Admin}, err)
	})
	m.GET("/sessions/:id", func(c *gin.Context) {
		sess, err := h.s.get(c.Request.Context(), h.who(c), c.Param("id"))
		answer(c, 200, sess, err)
	})
	m.DELETE("/sessions/:id", func(c *gin.Context) {
		answer(c, 204, nil, h.s.stop(c.Request.Context(), h.who(c), c.Param("id")))
	})
	m.POST("/sessions/:id/extend", func(c *gin.Context) {
		sess, err := h.s.extend(c.Request.Context(), h.who(c), c.Param("id"))
		answer(c, 200, sess, err)
	})
	m.POST("/sessions/:id/steps/:stepId/verify", func(c *gin.Context) {
		stepID, _ := strconv.ParseInt(c.Param("stepId"), 10, 64) // 0 is a 404
		v, err := h.s.verify(c.Request.Context(), h.who(c), c.Param("id"), stepID)
		answer(c, 200, v, err)
	})
	m.POST("/sessions/:id/ticket", func(c *gin.Context) {
		key, mode, err := h.s.ticket(c.Request.Context(), h.who(c), c.Param("id"))
		answer(c, 200, gin.H{"ticket": key, "mode": mode}, err)
	})
}

// answer sends body, or err when there is one, and then stops the handler chain.
func answer(c *gin.Context, code int, body any, err error) {
	if err == nil {
		c.JSON(code, body) // gin leaves a 204 without one
		return
	}
	var e *Error
	if !errors.As(err, &e) {
		log.Printf("%s %s: %v", c.Request.Method, c.FullPath(), err)
		e = &Error{Status: 500, Message: "something went wrong"}
		if down := new(pgconn.ConnectError); errors.As(err, &down) {
			e = &Error{Status: 503, Message: "the database is down, try again later"}
		}
	}
	if e.Status == 503 {
		c.Header("Retry-After", "30")
	}
	out := gin.H{"error": e.Message}
	if e.SessionID != "" {
		out["session_id"] = e.SessionID
	}
	c.AbortWithStatusJSON(e.Status, out)
}

func (h *Handler) start(c *gin.Context) {
	labID, _ := strconv.ParseInt(c.Param("id"), 10, 64) // 0 is a 404
	sess, created, err := h.s.start(c.Request.Context(), h.who(c), labID)
	code := 200
	if created {
		code = 201
		c.Header("Location", "/api/v1/sessions/"+sess.ID)
	}
	answer(c, code, sess, err)
}

// mine pages through the caller's sessions, newest first, so a live one is always the first.
func (h *Handler) mine(c *gin.Context) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "20"))
	if err != nil || limit < 1 || limit > 50 {
		answer(c, 0, nil, refuse(400, "limit must be between 1 and 50"))
		return
	}
	after := c.Query("cursor") // the last session of the page before
	if after != "" && !uuid.MatchString(after) {
		answer(c, 0, nil, refuse(400, "bad cursor"))
		return
	}
	rows, err := h.s.repo.history(c.Request.Context(), h.who(c).ID, after, limit+1) // one extra tells whether there is a next page
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		next = &rows[limit-1].ID
	}
	if rows == nil {
		rows = []Session{} // [] instead of null in the json
	}
	answer(c, 200, gin.H{"sessions": rows, "next_cursor": next}, err)
}
