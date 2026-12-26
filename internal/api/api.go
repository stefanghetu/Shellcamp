// Package api assembles the HTTP server: host check, pages and API routes.
package api

import (
	"cmp"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"

	"github.com/gin-gonic/gin"
)

// Handler serves the given hosts only, with the pages and /api/v1 routes. who finds the caller of a route.
func Handler(hosts []string, pages map[string][]byte, who gin.HandlerFunc, register ...func(*gin.RouterGroup)) http.Handler {
	r := gin.Default()
	r.SetTrustedProxies([]string{"127.0.0.1", "::1"}) // or anyone could make up an X-Forwarded-For
	// blocks DNS rebinding, where a foreign page's Origin matches its Host.
	r.Use(func(c *gin.Context) {
		u := url.URL{Host: c.Request.Host} // Hostname drops the port and the [] of IPv6
		if !slices.Contains(hosts, u.Hostname()) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "bad host"})
		}
	})
	for path, file := range pages {
		r.GET(path, func(c *gin.Context) {
			c.Data(http.StatusOK, cmp.Or(mime.TypeByExtension(filepath.Ext(path)), "text/html; charset=utf-8"), file)
		})
	}
	v1 := r.Group("/api/v1", who)
	for _, f := range register {
		f(v1)
	}
	return r
}
