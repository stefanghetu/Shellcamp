package lab

import (
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/policy"
)

// Visible is the one rule for who may open a lab, a scope on a query that
// names the labs table l. Published public and unlisted labs are for everyone;
// drafts and private ones for the author and admins; a published private lab
// also for the accepted members and the owner of a classroom that lists it.
func Visible(a policy.Actor) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if a.Admin() {
			return db
		}
		const open = "l.status = 'published' AND l.visibility IN ('public', 'unlisted')"
		if a.Guest() {
			return db.Where(open)
		}
		return db.Where("(("+open+") OR l.author_id = ? OR l.status = 'published' AND EXISTS ("+
			"SELECT 1 FROM classroom_labs cl JOIN classrooms cr ON cr.id = cl.classroom_id "+
			"LEFT JOIN classroom_members m ON m.classroom_id = cr.id AND m.user_id = ? AND m.status = 'accepted' "+
			"WHERE cl.lab_id = l.id AND (cr.owner_id = ? OR m.user_id IS NOT NULL)))", a.ID, a.ID, a.ID)
	}
}
