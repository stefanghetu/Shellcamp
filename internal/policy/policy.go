// Package policy says who may do what. Handlers ask here, so the rules stay in one place.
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

// Owns is for things with one owner. Admins can do what the owner can;
// owner is nil when the account was deleted.
func (a Actor) Owns(owner *int64) bool {
	return a.Admin || owner != nil && !a.Guest() && *owner == a.ID
}

// CanOpenLab is the condition for a published lab l that the caller may open. A private one is for its
// author, admins, and the classes that have it. Use it with a.Args().
const CanOpenLab = `(l.visibility <> 'private' OR @admin OR l.author_id = @me OR EXISTS (
	SELECT 1 FROM classroom_labs cl JOIN classrooms k ON k.id = cl.classroom_id
	WHERE cl.lab_id = l.id AND (k.owner_id = @me OR EXISTS (
		SELECT 1 FROM classroom_members m WHERE m.classroom_id = k.id AND m.user_id = @me AND m.status = 'accepted'))))`

// Args are the named arguments of the conditions in this package
func (a Actor) Args() map[string]any { return map[string]any{"me": a.ID, "admin": a.Admin} }

const key = "actor"

func Set(c *gin.Context, a Actor) { c.Set(key, a) }

// From is the caller of this request, set by the auth middleware
func From(c *gin.Context) Actor {
	v, _ := c.Get(key)
	a, _ := v.(Actor)
	return a
}

// Member lets in everyone who is logged in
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
