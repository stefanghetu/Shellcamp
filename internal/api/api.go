// Package api assembles the HTTP server: the host check, the player page and the API routes.
package api

import (
	"net/http"
	"net/url"
	"slices"

	"github.com/gin-gonic/gin"
)

// Handler answers to the given host names only; register puts the routes on /api/v1.
func Handler(hosts []string, index []byte, register func(*gin.RouterGroup)) http.Handler {
	r := gin.Default()
	// with DNS rebinding a page on evil.example resolves to this server, and its Origin then matches its Host
	r.Use(func(c *gin.Context) {
		u := url.URL{Host: c.Request.Host} // Hostname drops the port and the [] of IPv6
		if !slices.Contains(hosts, u.Hostname()) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "bad host"})
		}
	})
	r.GET("/play", func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", index) })
	register(r.Group("/api/v1"))
	return r
}
