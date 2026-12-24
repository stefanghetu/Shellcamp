package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestHost(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := Handler([]string{"localhost", "::1", "shellcamp.example"}, map[string][]byte{"/play": nil}, func(*gin.RouterGroup) {})
	for host, want := range map[string]int{
		"localhost:8080":    http.StatusOK,
		"[::1]:8080":        http.StatusOK,
		"[::1]":             http.StatusOK,
		"shellcamp.example": http.StatusOK,
		"evil.example":      http.StatusForbidden,
		"evil.example:80":   http.StatusForbidden,
		"localhost.evil.x":  http.StatusForbidden,
		"":                  http.StatusForbidden,
	} {
		req := httptest.NewRequest(http.MethodGet, "/play", nil)
		req.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("Host %q: %d, want %d", host, w.Code, want)
		}
	}
}
