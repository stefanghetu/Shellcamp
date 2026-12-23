// Package api assembles the HTTP server: the host check, the pages and the API routes.
package api

import (
	"net/http"
	"net/url"
	"slices"

	"github.com/gin-gonic/gin"
)

// Handler answers to the given host names only; pages maps a path to its html and
// register puts the routes on /api/v1.
func Handler(hosts []string, pages map[string][]byte, register func(*gin.RouterGroup)) http.Handler {
	r := gin.Default()
	// with DNS rebinding a page on evil.example resolves to this server, and its Origin then matches its Host
	r.Use(func(c *gin.Context) {
		u := url.URL{Host: c.Request.Host} // Hostname drops the port and the [] of IPv6
		if !slices.Contains(hosts, u.Hostname()) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "bad host"})
		}
	})
	for path, html := range pages {
		r.GET(path, func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", html) })
	}
	register(r.Group("/api/v1"))
	return r
}
