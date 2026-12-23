// Package web is what every HTTP handler shares: the caller, the answers and
// the errors. Lists answer {"data", "meta"}, errors {"error": {code, message, fields}}.
package web

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

const actorKey = "actor"

// SetActor is called by the auth middleware once the token checks out.
func SetActor(c *gin.Context, a policy.Actor) { c.Set(actorKey, a) }

// Actor returns the caller, a guest when nobody logged in.
func Actor(c *gin.Context) policy.Actor {
	if a, ok := c.Get(actorKey); ok {
		return a.(policy.Actor)
	}
	return policy.Actor{Role: policy.RoleGuest}
}

// RequireMember lets through anyone logged in.
func RequireMember(c *gin.Context) {
	if Actor(c).Guest() {
		Fail(c, apperr.Unauthorized("log in first"))
	}
}

// RequireAdmin lets through admins only.
func RequireAdmin(c *gin.Context) {
	if RequireMember(c); !c.IsAborted() && !Actor(c).Admin() {
		Fail(c, apperr.Forbidden("admins only"))
	}
}

// Fail answers with err and stops the handler chain.
func Fail(c *gin.Context, err error) {
	var e *apperr.Error
	if !errors.As(err, &e) {
		log.Printf("%s %s: %v", c.Request.Method, c.FullPath(), err)
		e = &apperr.Error{Status: http.StatusInternalServerError, Code: "internal", Message: "something went wrong"}
	}
	if e.Status == http.StatusServiceUnavailable {
		c.Header("Retry-After", "30")
	}
	body := gin.H{"code": e.Code, "message": e.Message}
	if len(e.Fields) > 0 {
		body["fields"] = e.Fields
	}
	c.AbortWithStatusJSON(e.Status, gin.H{"error": body})
}

type Meta struct {
	Limit      int     `json:"limit"`
	NextCursor *string `json:"next_cursor,omitempty"` // cursor lists, absent on the last page
	HasMore    bool    `json:"has_more"`
	Offset     *int    `json:"offset,omitempty"` // offset lists
	Total      *int64  `json:"total,omitempty"`
}

// List answers 200 with one page. An empty page is [], not null.
func List[T any](c *gin.Context, items []T, meta Meta) {
	if items == nil {
		items = []T{}
	}
	c.JSON(http.StatusOK, gin.H{"data": items, "meta": meta})
}

// Created answers 201 with the Location of the new resource.
func Created(c *gin.Context, location string, body any) {
	c.Header("Location", location)
	c.JSON(http.StatusCreated, body)
}

// ID reads a positive integer path parameter; a bad one is a 404, there is no such resource.
func ID(c *gin.Context, name string) (int64, error) {
	id, err := strconv.ParseInt(c.Param(name), 10, 64)
	if err != nil || id < 1 {
		return 0, apperr.NotFound("resource")
	}
	return id, nil
}

const maxBody = 1 << 20

// Bind reads the JSON body into dst and checks its `binding` tags. Unknown
// fields are errors, so a typo does not pass silently.
func Bind(c *gin.Context, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var te *json.UnmarshalTypeError
		switch {
		case errors.As(err, &te) && te.Field != "":
			return apperr.InvalidFields(map[string]string{te.Field: "must be a " + te.Type.String()})
		case errors.Is(err, io.EOF):
			return apperr.Invalid("the body is empty")
		}
		return apperr.Invalid("the body is not valid JSON: " + strings.TrimPrefix(err.Error(), "json: "))
	}
	if dec.More() {
		return apperr.Invalid("the body has more than one JSON value")
	}
	return Validate(dst)
}

// Validate checks the `binding` tags of a struct and names every bad field.
func Validate(v any) error {
	err := binding.Validator.ValidateStruct(v)
	var ve validator.ValidationErrors
	if !errors.As(err, &ve) {
		return err
	}
	fields := make(map[string]string, len(ve))
	for _, f := range ve {
		_, name, _ := strings.Cut(f.Namespace(), ".") // drop the struct name
		fields[name] = message(f)
	}
	return apperr.InvalidFields(fields)
}

func message(f validator.FieldError) string {
	unit := ""
	if f.Kind() == reflect.String {
		unit = " characters"
	}
	switch f.Tag() {
	case "required":
		return "is required"
	case "min", "gte":
		return "must be at least " + f.Param() + unit
	case "max", "lte":
		return "must be at most " + f.Param() + unit
	case "email":
		return "must be an email address"
	case "oneof":
		return "must be one of: " + f.Param()
	}
	return "is not valid"
}

func init() {
	// name fields as the client sent them
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		v.RegisterTagNameFunc(func(f reflect.StructField) string {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				return ""
			}
			return name
		})
	}
}
