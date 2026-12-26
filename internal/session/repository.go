package session

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ursus161/shellcamp/internal/policy"
)

// States of sessions.state. Live ones are starting and running.
const (
	starting = "starting"
	running  = "running"
	stopped  = "stopped"
	expired  = "expired"
	failed   = "failed"
)

var live = []string{starting, running}

type repo struct{ db *gorm.DB }

// found turns gorm's missing row into a 404.
func found(err error, what string) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return refuse(404, what+" not found")
	}
	return err
}

// lab finds a published lab, or a draft for its author and admins, and its image.
func (r repo) lab(ctx context.Context, a Actor, id int64) (l struct {
	ImageID int64
	Ready   bool
}, err error) {
	err = r.db.WithContext(ctx).Table("labs l").Joins("JOIN images i ON i.id = l.image_id").
		Select("l.image_id, i.status = 'ready' AS ready").
		Where("l.id = ? AND (l.status = 'published' OR l.status = 'draft' AND (? OR l.author_id = ?))", id, a.Admin, a.ID).
		Where(policy.CanOpenLab, policy.Actor(a).Args()).Take(&l).Error
	return l, found(err, "lab")
}

// images are name:version of the image and those below it, nearest first.
func (r repo) images(ctx context.Context, id int64) (out []string, err error) {
	err = r.db.WithContext(ctx).Raw(`WITH RECURSIVE c AS (
		SELECT id, slug, version, base_image_id, 0 AS n FROM images WHERE id = ?
		UNION ALL SELECT i.id, i.slug, i.version, i.base_image_id, n + 1 FROM images i JOIN c ON i.id = c.base_image_id WHERE n < 20 -- a cycle must end
	) SELECT slug || ':' || version FROM c ORDER BY n`, id).Scan(&out).Error
	return out, err
}

// claim inserts s, or changes it to the user's live session.
func (r repo) claim(ctx context.Context, s *Session) (created bool, err error) {
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// the lock makes a double click wait and find the first session, not fail on the unique index
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended('session of user ' || ?::bigint, 0))", s.UserID).Error; err != nil {
			return err
		}
		var cur []Session
		if err := view(tx).Where("s.user_id = ? AND s.state IN ?", s.UserID, live).Scan(&cur).Error; err != nil {
			return err
		}
		if len(cur) > 0 {
			*s = cur[0]
			return nil
		}
		created = true
		if err := tx.Create(s).Error; err != nil {
			return err
		}
		return tx.Exec("UPDATE labs SET starts_count = starts_count + 1 WHERE id = ?", s.LabID).Error
	})
	return created, err
}

func (r repo) activate(ctx context.Context, id string, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Session{}).Where("id = ? AND state = ?", id, starting).
		Updates(map[string]any{"state": running, "sandbox_id": id, "started_at": now, "last_activity_at": now, "expires_at": now.Add(firstLife)})
	return res.RowsAffected == 1, res.Error
}

// end closes matching live sessions and returns their ids.
func (r repo) end(ctx context.Context, state, cond string, arg any) (ids []string, err error) {
	var rows []Session
	err = r.db.WithContext(ctx).Model(&rows).Clauses(clause.Returning{Columns: []clause.Column{{Name: "id"}}}).
		Where("state IN ?", live).Where(cond, arg).Updates(map[string]any{"state": state, "ended_at": time.Now()}).Error
	for _, s := range rows {
		ids = append(ids, s.ID)
	}
	return ids, err
}

// extend adds one extension unless all are used. No column holds the count;
// the time since the start tells it.
func (r repo) extend(ctx context.Context, id string, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Session{}).
		Where("id = ? AND state = ? AND expires_at > ? AND expires_at < started_at + make_interval(secs => ?)",
			id, running, now, (firstLife + maxExtensions*extension).Seconds()).
		Updates(map[string]any{"expires_at": gorm.Expr("expires_at + make_interval(secs => ?)", extension.Seconds()), "last_activity_at": now})
	return res.RowsAffected == 1, res.Error
}

func (r repo) touch(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Model(&Session{}).Where("id = ?", id).Update("last_activity_at", time.Now()).Error
}

func view(db *gorm.DB) *gorm.DB {
	return db.Table("sessions s").Joins("JOIN labs l ON l.id = s.lab_id").Joins("JOIN users u ON u.id = s.user_id").
		Select("s.*, u.username, l.slug AS lab_slug, l.title AS lab_title").Order("s.created_at DESC, s.id DESC")
}

func (r repo) get(ctx context.Context, id string) (s Session, err error) {
	err = view(r.db.WithContext(ctx)).Where("s.id = ?", id).Take(&s).Error
	return s, found(err, "session")
}

func (r repo) live(ctx context.Context, scopes ...func(*gorm.DB) *gorm.DB) ([]Session, error) {
	out := []Session{} // [] in the json, not null
	err := view(r.db.WithContext(ctx)).Where("s.state IN ?", live).Scopes(scopes...).Scan(&out).Error
	return out, err
}

func (r repo) history(ctx context.Context, userID int64, after string, limit int) ([]Session, error) {
	out := []Session{} // [] in the json, not null
	db := view(r.db.WithContext(ctx)).Where("s.user_id = ?", userID)
	if after != "" {
		db = db.Where("(s.created_at, s.id) < (SELECT created_at, id FROM sessions WHERE id = ?)", after)
	}
	err := db.Limit(limit).Scan(&out).Error
	return out, err
}

// taught keeps sessions with a lab and user in the teacher's classroom.
func taught(teacherID int64) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where(`EXISTS (
			SELECT 1 FROM classroom_labs cl
			JOIN classrooms cr ON cr.id = cl.classroom_id
			JOIN classroom_members st ON st.classroom_id = cr.id AND st.user_id = s.user_id AND st.status = 'accepted'
			LEFT JOIN classroom_members t ON t.classroom_id = cr.id AND t.user_id = ? AND t.role = 'teacher' AND t.status = 'accepted'
			WHERE cl.lab_id = s.lab_id AND (cr.owner_id = ? OR t.user_id IS NOT NULL))`, teacherID, teacherID)
	}
}

func (r repo) teaches(ctx context.Context, teacherID int64, sessionID string) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Table("sessions s").Where("s.id = ?", sessionID).Scopes(taught(teacherID)).Count(&n).Error
	return n > 0, err
}

func (r repo) checkSpec(ctx context.Context, labID, stepID int64) ([]byte, error) {
	var st struct{ CheckSpec []byte }
	err := r.db.WithContext(ctx).Table("lab_steps").Where("id = ? AND lab_id = ?", stepID, labID).Take(&st).Error
	return st.CheckSpec, found(err, "step")
}

// steps are those of the session's lab; completed ones may be from an earlier session.
func (r repo) steps(ctx context.Context, s Session) ([]Step, error) {
	out := []Step{} // [] in the json, not null
	err := r.db.WithContext(ctx).Table("lab_steps st").Joins("LEFT JOIN step_completions c ON c.step_id = st.id AND c.user_id = ?", s.UserID).
		Select("st.id, st.title, st.instructions, st.hint, c.id IS NOT NULL AS completed").
		Where("st.lab_id = ?", s.LabID).Order("st.step_number").Scan(&out).Error
	return out, err
}

func (r repo) complete(ctx context.Context, s Session, stepID int64) (labDone bool, err error) {
	db := r.db.WithContext(ctx)
	if err := db.Exec("INSERT INTO step_completions (user_id, step_id, session_id) VALUES (?, ?, ?) ON CONFLICT DO NOTHING",
		s.UserID, stepID, s.ID).Error; err != nil {
		return false, err
	}
	// not in the insert's transaction: of two last steps verified together, the later must see the other
	err = db.Raw(`SELECT NOT EXISTS (SELECT 1 FROM lab_steps st WHERE st.lab_id = ? AND NOT EXISTS (
		SELECT 1 FROM step_completions c WHERE c.step_id = st.id AND c.user_id = ?))`, s.LabID, s.UserID).Scan(&labDone).Error
	return labDone, err
}
