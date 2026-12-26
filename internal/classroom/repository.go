package classroom

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

type repo struct{ db *gorm.DB }

// Classroom as the caller sees it. Role is owner, teacher, student, or pending while waiting to be accepted.
type Classroom struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	OwnerID     int64     `json:"-"`
	Owner       string    `json:"owner"`
	Role        string    `json:"role"`
	JoinMode    string    `json:"join_mode"`
	JoinCode    string    `json:"join_code,omitempty"` // for teachers
	Students    int       `json:"students"`
	CreatedAt   time.Time `json:"created_at"`
	Labs        []Lab     `json:"labs,omitempty" gorm:"-"`
	Members     []Member  `json:"members,omitempty" gorm:"-"` // for teachers
}

// Lab given to a classroom, with the caller's progress
type Lab struct {
	LabID     int64      `json:"lab_id"`
	Title     string     `json:"title"`
	Status    string     `json:"status"`
	Steps     int        `json:"steps"`
	Done      int        `json:"done"`
	DueAt     *time.Time `json:"due_at"`
	FinishedN int        `json:"finished"` // students who completed it
}

type Member struct {
	UserID      int64     `json:"user_id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	Role        string    `json:"role"`
	Status      string    `json:"status"`
	JoinedAt    time.Time `json:"joined_at"`
}

// view joins what the caller is in each classroom
func (r repo) view(ctx context.Context, userID int64) *gorm.DB {
	return r.db.WithContext(ctx).Table("classrooms c").Joins("JOIN users o ON o.id = c.owner_id").
		Joins("LEFT JOIN classroom_members me ON me.classroom_id = c.id AND me.user_id = ?", userID).
		Select(`c.*, o.username AS owner,
			CASE WHEN c.owner_id = ? THEN 'owner' WHEN me.status = 'pending' THEN 'pending' ELSE coalesce(me.role, '') END AS role,
			(SELECT count(*) FROM classroom_members m WHERE m.classroom_id = c.id AND m.role = 'student' AND m.status = 'accepted') AS students`, userID)
}

func (r repo) mine(ctx context.Context, userID int64) ([]Classroom, error) {
	out := []Classroom{}
	err := r.view(ctx, userID).Where("c.owner_id = ? OR me.user_id IS NOT NULL", userID).Order("c.created_at DESC, c.id DESC").Scan(&out).Error
	return out, err
}

func (r repo) find(ctx context.Context, userID int64, cond string, arg any) (c Classroom, err error) {
	err = r.view(ctx, userID).Where(cond, arg).Take(&c).Error
	return c, apperr.Found(err, "classroom")
}

func (r repo) create(ctx context.Context, ownerID int64, in Input, code string) (id int64, err error) {
	err = r.db.WithContext(ctx).Raw("INSERT INTO classrooms (owner_id, name, description, join_mode, join_code) VALUES (?, ?, ?, ?, ?) RETURNING id",
		ownerID, in.Name, in.Description, in.JoinMode, code).Scan(&id).Error
	return id, err
}

func (r repo) update(ctx context.Context, id int64, set map[string]any) error {
	set["updated_at"] = time.Now()
	return r.db.WithContext(ctx).Table("classrooms").Where("id = ?", id).Updates(set).Error
}

func (r repo) delete(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Exec("DELETE FROM classrooms WHERE id = ?", id).Error
}

func (r repo) labs(ctx context.Context, id, userID int64) ([]Lab, error) {
	out := []Lab{}
	err := r.db.WithContext(ctx).Raw(`
		SELECT cl.lab_id, l.title, l.status, cl.due_at, n.steps,
			(SELECT count(*) FROM step_completions d JOIN lab_steps s ON s.id = d.step_id WHERE s.lab_id = l.id AND d.user_id = ?) AS done,
			(SELECT count(*) FROM classroom_members m WHERE m.classroom_id = cl.classroom_id AND m.role = 'student' AND m.status = 'accepted'
				AND n.steps > 0 AND n.steps = (SELECT count(*) FROM step_completions d JOIN lab_steps s ON s.id = d.step_id
					WHERE s.lab_id = l.id AND d.user_id = m.user_id)) AS finished_n
		FROM classroom_labs cl
		JOIN labs l ON l.id = cl.lab_id
		CROSS JOIN LATERAL (SELECT count(*) AS steps FROM lab_steps s WHERE s.lab_id = l.id) n
		WHERE cl.classroom_id = ? ORDER BY cl.due_at NULLS LAST, cl.assigned_at, cl.lab_id`, userID, id).Scan(&out).Error
	return out, err
}

// members, those who wait to be accepted first
func (r repo) members(ctx context.Context, id int64) ([]Member, error) {
	out := []Member{}
	err := r.db.WithContext(ctx).Table("classroom_members m").Joins("JOIN users u ON u.id = m.user_id").
		Select("m.user_id, u.username, u.display_name, m.role, m.status, m.joined_at").
		Where("m.classroom_id = ?", id).Order("m.status = 'accepted', m.role DESC, u.username").Scan(&out).Error
	return out, err
}

// join does nothing for someone who is already in, or waits
func (r repo) join(ctx context.Context, id, userID int64, status string) error {
	return r.db.WithContext(ctx).Table("classroom_members").Clauses(clause.OnConflict{DoNothing: true}).
		Create(map[string]any{"classroom_id": id, "user_id": userID, "status": status}).Error
}

func (r repo) updateMember(ctx context.Context, id, userID int64, set map[string]any) error {
	res := r.db.WithContext(ctx).Table("classroom_members").Where("classroom_id = ? AND user_id = ?", id, userID).Updates(set)
	if res.Error == nil && res.RowsAffected == 0 {
		return apperr.NotFound("member")
	}
	return res.Error
}

func (r repo) removeMember(ctx context.Context, id, userID int64) error {
	res := r.db.WithContext(ctx).Exec("DELETE FROM classroom_members WHERE classroom_id = ? AND user_id = ?", id, userID)
	if res.Error == nil && res.RowsAffected == 0 {
		return apperr.NotFound("member")
	}
	return res.Error
}

// assign gives a published lab, or moves its due date. A private one is given by its author,
// or anybody in a class with it could pass it on.
func (r repo) assign(ctx context.Context, a policy.Actor, id, labID int64, due *time.Time) error {
	res := r.db.WithContext(ctx).Exec(`INSERT INTO classroom_labs (classroom_id, lab_id, due_at)
		SELECT ?, l.id, ? FROM labs l WHERE l.id = ? AND l.status = 'published'
			AND (l.visibility <> 'private' OR ? OR l.author_id = ? OR EXISTS (
				SELECT 1 FROM classroom_labs cl WHERE cl.classroom_id = ? AND cl.lab_id = l.id))
		ON CONFLICT (classroom_id, lab_id) DO UPDATE SET due_at = excluded.due_at`, id, due, labID, a.Admin, a.ID, id)
	if res.Error == nil && res.RowsAffected == 0 {
		return apperr.NotFound("lab")
	}
	return res.Error
}

func (r repo) unassign(ctx context.Context, id, labID int64) error {
	return r.db.WithContext(ctx).Exec("DELETE FROM classroom_labs WHERE classroom_id = ? AND lab_id = ?", id, labID).Error
}

// Score is how many steps of a lab a student has done
type Score struct {
	UserID int64 `json:"user_id"`
	LabID  int64 `json:"lab_id"`
	Done   int   `json:"done"`
}

// scores leave out the zeros, the page has the students and the labs already
func (r repo) scores(ctx context.Context, id int64) ([]Score, error) {
	out := []Score{}
	err := r.db.WithContext(ctx).Raw(`
		SELECT m.user_id, cl.lab_id, count(*) AS done
		FROM classroom_labs cl
		JOIN lab_steps s ON s.lab_id = cl.lab_id
		JOIN step_completions d ON d.step_id = s.id
		JOIN classroom_members m ON m.classroom_id = cl.classroom_id AND m.user_id = d.user_id AND m.role = 'student' AND m.status = 'accepted'
		WHERE cl.classroom_id = ? GROUP BY m.user_id, cl.lab_id ORDER BY m.user_id, cl.lab_id`, id).Scan(&out).Error
	return out, err
}
