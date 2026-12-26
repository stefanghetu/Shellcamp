// Package policy says who may do what.
package policy

import (
	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/apperr"
)

// Actor is the caller. The zero value is a guest.
type Actor struct {
	ID    int64
	Admin bool
}

func (a Actor) Guest() bool { return a.ID == 0 }

// Owns is true for the owner and admins. owner is nil when the account was deleted.
func (a Actor) Owns(owner *int64) bool {
	return a.Admin || owner != nil && !a.Guest() && *owner == a.ID
}

const key = "actor"

func Set(c *gin.Context, a Actor) { c.Set(key, a) }

// From is the caller of this request
func From(c *gin.Context) Actor {
	v, _ := c.Get(key)
	a, _ := v.(Actor)
	return a
}

// Member lets in who is logged in
func Member(c *gin.Context) {
	if From(c).Guest() {
		apperr.Answer(c, 0, nil, apperr.New(401, "log in first"))
	}
}

// Admin lets in admins only
func Admin(c *gin.Context) {
	if Member(c); !c.IsAborted() && !From(c).Admin {
		apperr.Answer(c, 0, nil, apperr.Forbidden("admins only"))
	}
}
