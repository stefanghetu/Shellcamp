// Package docs is Swagger UI over the routes of the api.
package docs

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
)

//go:embed docs.html
var page []byte

// Pages maps a path to its file.
var Pages = map[string][]byte{"/docs": page}

const about = "Log in, then send the access token as `Authorization: Bearer <token>`. It lives 15 minutes, `POST /auth/refresh` " +
	"gives another one. Errors are always `{\"error\": \"...\"}`. Lists with `next_cursor` are paged: send it back as `cursor`, " +
	"with `limit` and `sort`. `GET /labs` also takes `q`, `category`, `difficulty` and `minutes`, the admin lists `q`."

const labBody = `{"slug": "links", "title": "Links", "summary": "", "description": "", "category": "files", "image_id": 1, "difficulty": "beginner",
	"estimated_minutes": 15, "steps": [{"title": "Make a file", "instructions": "", "hint": "", "check_spec": {"checks": [{"fileExists": {"path": "/root/a"}}]}}]}`

const classBody = `{"name": "Operating Systems", "description": "", "join_mode": "request"}`

// examples of the bodies, the other routes take none
var examples = map[string]string{
	"POST /auth/register":                   `{"username": "ana", "email": "ana@example.com", "password": "secret123"}`,
	"POST /auth/login":                      `{"login": "ana", "password": "secret123"}`,
	"PATCH /me":                             `{"email": "ana@example.com", "password": "secret123", "display_name": "Ana", "bio": "", "avatar_url": "", "visibility": "private"}`,
	"PUT /me/password":                      `{"old": "secret123", "new": "secret456"}`,
	"DELETE /me":                            `{"password": "secret123"}`,
	"POST /labs":                            labBody,
	"PUT /labs/:id":                         labBody,
	"POST /classrooms":                      classBody,
	"PUT /classrooms/:id":                   classBody,
	"POST /classrooms/join":                 `{"code": "ABCD2345"}`,
	"PATCH /classrooms/:id/members/:userId": `{"accept": true, "role": "student"}`,
	"PUT /classrooms/:id/labs/:labId":       `{"due_at": "2030-01-01T00:00:00Z"}`,
	"PATCH /admin/users/:id":                `{"role": "member", "banned": false, "email": "ana@example.com", "display_name": "Ana"}`,
	"PATCH /admin/labs/:id":                 `{"status": "archived"}`,
	"PATCH /admin/images/:id":               `{"status": "deprecated"}`,
	"PATCH /admin/categories/:id":           `{"name": "Files and text"}`,
	"POST /admin/categories":                `{"slug": "files", "name": "Files"}`,
}

var param = regexp.MustCompile(`:(\w+)`)

// Spec describes the routes in OpenAPI
func Spec(routes gin.RoutesInfo) gin.H {
	paths := map[string]gin.H{}
	for _, r := range routes {
		path, ok := strings.CutPrefix(r.Path, "/api/v1")
		if !ok {
			continue
		}
		op := gin.H{"tags": []string{strings.Split(path, "/")[1]}, "responses": gin.H{"default": gin.H{"description": "JSON"}}}
		var params []gin.H
		for _, m := range param.FindAllStringSubmatch(path, -1) {
			params = append(params, gin.H{"name": m[1], "in": "path", "required": true, "schema": gin.H{"type": "string"}})
		}
		if params != nil {
			op["parameters"] = params
		}
		if e := examples[r.Method+" "+path]; e != "" {
			op["requestBody"] = gin.H{"content": gin.H{"application/json": gin.H{"example": json.RawMessage(e)}}}
		}
		path = param.ReplaceAllString(path, "{$1}")
		if paths[path] == nil {
			paths[path] = gin.H{}
		}
		paths[path][strings.ToLower(r.Method)] = op
	}
	return gin.H{
		"openapi": "3.1.0", "info": gin.H{"title": "Shellcamp API", "version": "1", "description": about},
		"servers": []gin.H{{"url": "/api/v1"}}, "paths": paths, "security": []gin.H{{"token": []string{}}},
		"components": gin.H{"securitySchemes": gin.H{"token": gin.H{"type": "http", "scheme": "bearer"}}},
	}
}
