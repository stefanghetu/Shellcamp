package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/goccy/go-yaml"

	"github.com/ursus161/shellcamp/internal/auth"
	"github.com/ursus161/shellcamp/internal/session"
	"github.com/ursus161/shellcamp/web/docs"
)

// The api docs are written by hand, this keeps them from forgetting a route or keeping one that is gone.
func TestDocs(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]any
	}
	if err := yaml.Unmarshal(docs.Pages["/openapi.yaml"], &spec); err != nil {
		t.Fatal(err)
	}
	var documented, served []string
	for path, ops := range spec.Paths {
		for method := range ops {
			if method != "parameters" {
				documented = append(documented, strings.ToUpper(method)+" "+path)
			}
		}
	}
	param := regexp.MustCompile(`:(\w+)`)
	r := routes(nil, nil, auth.NewHandler(auth.NewService(nil)), session.NewHandler(session.NewService(nil, nil), nil))
	for _, route := range r.(*gin.Engine).Routes() {
		if path, ok := strings.CutPrefix(route.Path, "/api/v1"); ok {
			served = append(served, route.Method+" "+param.ReplaceAllString(path, "{$1}"))
		}
	}
	for _, s := range served {
		if !slices.Contains(documented, s) {
			t.Errorf("%s is not in openapi.yaml", s)
		}
	}
	for _, d := range documented {
		if !slices.Contains(served, d) {
			t.Errorf("%s is in openapi.yaml but not served", d)
		}
	}
}
