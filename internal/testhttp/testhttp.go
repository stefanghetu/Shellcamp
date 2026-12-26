// Package testhttp calls the routes of one package in tests, as any user and without logging in.
package testhttp

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/policy"
)

type Client struct {
	t *testing.T
	r *gin.Engine
}

// New serves the routes, admin is the id of the only admin
func New(t *testing.T, admin int64, register func(*gin.RouterGroup)) Client {
	r := gin.New()
	register(r.Group("", func(c *gin.Context) {
		id, _ := strconv.ParseInt(c.GetHeader("X-User"), 10, 64)
		policy.Set(c, policy.Actor{ID: id, Admin: id != 0 && id == admin})
	}))
	return Client{t, r}
}

// Call fails the test on another status code. Body can be "", who 0 is a guest.
func (c Client) Call(code int, who int64, method, path, body string, out ...any) {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-User", strconv.FormatInt(who, 10))
	w := httptest.NewRecorder()
	c.r.ServeHTTP(w, req)
	if w.Code != code {
		c.t.Fatalf("user %d %s %s %s: %d %s, want %d", who, method, path, body, w.Code, w.Body, code)
	}
	for _, o := range out {
		if err := json.Unmarshal(w.Body.Bytes(), o); err != nil {
			c.t.Fatalf("%s %s: %v in %s", method, path, err, w.Body)
		}
	}
}
