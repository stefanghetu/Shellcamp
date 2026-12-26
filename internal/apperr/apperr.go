// Package apperr is how handlers answer.
package apperr

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// Error is shown to the client, any other error is a 500
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func New(status int, message string) error { return &Error{status, message} }

func BadRequest(message string) error { return New(http.StatusBadRequest, message) }
func Forbidden(message string) error  { return New(http.StatusForbidden, message) }
func NotFound(what string) error      { return New(http.StatusNotFound, what+" not found") }
func Conflict(message string) error   { return New(http.StatusConflict, message) }

// Found turns gorm's missing row into a 404
func Found(err error, what string) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return NotFound(what)
	}
	return err
}

// Violates tells if err comes from this constraint
func Violates(err error, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.ConstraintName == constraint
}

// InUse tells if err is a row that others still point to
func InUse(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}

// Answer sends body, or err if there is one
func Answer(c *gin.Context, code int, body any, err error) {
	if err == nil {
		c.JSON(code, body)
		return
	}
	var e *Error
	if !errors.As(err, &e) {
		log.Printf("%s %s: %v", c.Request.Method, c.FullPath(), err)
		e = &Error{http.StatusInternalServerError, "something went wrong"}
		if pg := new(pgconn.PgError); errors.As(err, &pg) && pg.Code == "22021" { // postgres text can't have a \x00
			e = &Error{http.StatusBadRequest, "there is a character that is not text"}
		} else if down := new(pgconn.ConnectError); errors.As(err, &down) {
			c.Header("Retry-After", "30")
			e = &Error{http.StatusServiceUnavailable, "the database is down, try again later"}
		}
	}
	c.AbortWithStatusJSON(e.Status, gin.H{"error": e.Message})
}

const maxBody = 1 << 20

// Bind reads the json body into v, unknown fields are errors
func Bind(c *gin.Context, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		var big *http.MaxBytesError
		var typ *json.UnmarshalTypeError
		switch {
		case errors.As(err, &big):
			return New(http.StatusRequestEntityTooLarge, "the body is too large")
		case errors.As(err, &typ):
			return BadRequest(typ.Field + " has the wrong type")
		case errors.Is(err, io.EOF):
			return BadRequest("the body is empty")
		}
		return BadRequest("the body is not valid json for this route")
	}
	return nil
}

// Do is a route that answers with what f returns
func Do(code int, f func(*gin.Context) (any, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		out, err := f(c)
		Answer(c, code, out, err)
	}
}

// Body is Do with a json body
func Body[In any](code int, f func(*gin.Context, In) (any, error)) gin.HandlerFunc {
	return Do(code, func(c *gin.Context) (any, error) {
		var in In
		if err := Bind(c, &in); err != nil {
			return nil, err
		}
		return f(c, in)
	})
}

// ID reads a numeric path param, or 0, which no row has
func ID(c *gin.Context, name string) int64 {
	id, _ := strconv.ParseInt(c.Param(name), 10, 64)
	return id
}
