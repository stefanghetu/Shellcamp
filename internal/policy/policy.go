// Package policy says who the caller is and what they may do. Services take
// an Actor and never see Gin.
package policy

const (
	RoleGuest  = "guest" // not logged in, never stored
	RoleMember = "member"
	RoleAdmin  = "admin"
)

// Actor is the caller of a request. The zero value is a guest.
type Actor struct {
	ID   int64
	Role string
}

func (a Actor) Guest() bool { return a.ID == 0 }
func (a Actor) Admin() bool { return a.Role == RoleAdmin }

// Owns reports whether a may change something that ownerID made: its owner or an admin.
func (a Actor) Owns(ownerID *int64) bool {
	return a.Admin() || !a.Guest() && ownerID != nil && *ownerID == a.ID
}
