// Package auth is register, login and the tokens: a short JWT, and a refresh token in a cookie.
package auth

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

const cookie = "shellcamp_refresh"

type Handler struct {
	s *Service
	// Dev is who requests without a token are, for development
	Dev policy.Actor
}

func NewHandler(s *Service) *Handler { return &Handler{s: s} }

// Middleware finds the actor. No token is a guest, a bad one is refused.
func (h *Handler) Middleware(c *gin.Context) {
	access, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if !ok {
		policy.Set(c, h.Dev)
		return
	}
	a, err := h.s.actor(c.Request.Context(), access)
	if err != nil {
		apperr.Answer(c, 0, nil, err)
		return
	}
	policy.Set(c, a)
}

// Register adds the routes to g
func (h *Handler) Register(g *gin.RouterGroup) {
	g.POST("/auth/register", apperr.Body(201, func(c *gin.Context, in struct{ Username, Email, Password string }) (any, error) {
		sess, err := h.s.register(c.Request.Context(), c.ClientIP(), in.Username, in.Email, in.Password)
		return withCookie(c, sess, err)
	}))
	// login is the username or the email
	g.POST("/auth/login", apperr.Body(200, func(c *gin.Context, in struct{ Login, Password string }) (any, error) {
		sess, err := h.s.login(c.Request.Context(), c.ClientIP(), in.Login, in.Password)
		return withCookie(c, sess, err)
	}))
	g.POST("/auth/refresh", func(c *gin.Context) {
		old, err := c.Cookie(cookie)
		if err != nil {
			apperr.Answer(c, 0, nil, errExpired)
			return
		}
		sess, err := h.s.refresh(c.Request.Context(), old)
		withCookie(c, sess, err)
		apperr.Answer(c, 200, sess, err)
	})
	g.POST("/auth/logout", func(c *gin.Context) {
		if old, err := c.Cookie(cookie); err == nil {
			if err := h.s.repo.dropToken(c.Request.Context(), hashToken(old)); err != nil {
				apperr.Answer(c, 0, nil, err)
				return
			}
		}
		setCookie(c, "", -1)
		c.Status(http.StatusNoContent)
	})
}

// withCookie sets the cookie of a new session
func withCookie(c *gin.Context, s session, err error) (session, error) {
	if err == nil {
		setCookie(c, s.refresh, int(refreshLife/time.Second))
	}
	return s, err
}

// SameSite=Strict keeps other sites from using it
func setCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: cookie, Value: value, MaxAge: maxAge, Path: "/api/v1/auth",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		// plain http is only for localhost
		Secure: c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https",
	})
}
