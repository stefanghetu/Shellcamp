package lab

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
	"github.com/ursus161/shellcamp/internal/query"
)

type repo struct{ db *gorm.DB }

// Card is a lab as the catalog shows it
type Card struct {
	ID               int64      `json:"id"`
	Slug             string     `json:"slug"`
	Title            string     `json:"title"`
	Summary          string     `json:"summary"`
	Difficulty       string     `json:"difficulty"`
	EstimatedMinutes int        `json:"estimated_minutes"`
	Status           string     `json:"status"`
	Visibility       string     `json:"visibility"`
	StartsCount      int        `json:"starts_count"`
	PublishedAt      *time.Time `json:"published_at"`
	CategorySlug     string     `json:"category_slug"`
	CategoryName     string     `json:"category_name"`
}

const cardColumns = `l.id, l.slug, l.title, l.summary, l.difficulty, l.estimated_minutes, l.status, l.visibility, l.starts_count, l.published_at,
	c.slug AS category_slug, c.name AS category_name`

// sorts of the catalog, each one has its index
var sorts = map[string]query.Sort{
	"newest":   {Key: "l.published_at", Type: "timestamptz", Desc: true},
	"oldest":   {Key: "l.published_at", Type: "timestamptz"},
	"title":    {Key: "lower(l.title)", Type: "text"},
	"shortest": {Key: "l.estimated_minutes", Type: "int"},
	"longest":  {Key: "l.estimated_minutes", Type: "int", Desc: true},
	"popular":  {Key: "l.starts_count", Type: "int", Desc: true},
}

var mySorts = map[string]query.Sort{"recent": {Key: "l.updated_at", Type: "timestamptz", Desc: true}}

type filter struct {
	category, difficulty, search string
	minutes                      int // at most, 0 is any
}

func (r repo) labs(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("labs l").Joins("JOIN categories c ON c.id = l.category_id")
}

func (r repo) catalog(ctx context.Context, f filter, l query.List) (query.Page[Card], error) {
	db := r.labs(ctx).Where("l.status = 'published' AND l.visibility = 'public'")
	if f.category != "" {
		db = db.Where("c.slug = ?", f.category)
	}
	if f.difficulty != "" {
		db = db.Where("l.difficulty = ?", f.difficulty)
	}
	if f.minutes != 0 {
		db = db.Where("l.estimated_minutes <= ?", f.minutes)
	}
	if f.search != "" {
		// whole words anywhere, a piece of the title, or a title close enough (typos)
		db = db.Where("(l.search_vec @@ websearch_to_tsquery('simple', ?) OR l.title ILIKE ? OR ? <% l.title)",
			f.search, query.Contains(f.search), f.search)
	}
	return query.Fetch[Card](db, l, "l.id", cardColumns)
}

// Category also counts its published labs
type Category struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
	Labs int64  `json:"labs"`
}

func (r repo) categories(ctx context.Context) ([]Category, error) {
	out := []Category{}
	err := r.db.WithContext(ctx).Table("categories c").Joins("LEFT JOIN labs l ON l.category_id = c.id AND l.status = 'published' AND l.visibility = 'public'").
		Select("c.slug, c.name, count(l.id) AS labs").Group("c.id").Order("c.sort_order, c.name").Scan(&out).Error
	return out, err
}

type Step struct {
	ID           int64           `json:"id"`
	LabID        int64           `json:"-"`
	StepNumber   int             `json:"-"` // the order in the list says it
	Title        string          `json:"title"`
	Instructions string          `json:"instructions"`
	Hint         string          `json:"hint"`
	CheckSpec    json.RawMessage `json:"check_spec,omitempty" gorm:"type:jsonb"` // only the author sees it, it gives the answer away
	Completed    bool            `json:"completed" gorm:"->"`
}

func (Step) TableName() string { return "lab_steps" }

// Lab is the whole lab, for its page and the editor
type Lab struct {
	Card
	Description string  `json:"description"`
	ImageID     int64   `json:"image_id"`
	AuthorID    *int64  `json:"-"`
	Author      *string `json:"author"` // null when the account was deleted
	CanEdit     bool    `json:"can_edit" gorm:"-"`
	Steps       []Step  `json:"steps" gorm:"-"`
}

func (r repo) lab(ctx context.Context, id, userID int64) (l Lab, err error) {
	err = r.labs(ctx).Joins("LEFT JOIN users u ON u.id = l.author_id").
		Select(cardColumns+", l.description, l.image_id, l.author_id, u.username AS author").Where("l.id = ?", id).Take(&l).Error
	if err != nil {
		return l, apperr.Found(err, "lab")
	}
	l.Steps = []Step{}
	err = r.db.WithContext(ctx).Table("lab_steps s").Joins("LEFT JOIN step_completions d ON d.step_id = s.id AND d.user_id = ?", userID).
		Select("s.*, d.id IS NOT NULL AS completed").Where("s.lab_id = ?", id).Order("s.step_number").Scan(&l.Steps).Error
	return l, err
}

// canOpen is about private labs, the status is checked by the caller
func (r repo) canOpen(ctx context.Context, a policy.Actor, id int64) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Table("labs l").Where("l.id = ?", id).Where(policy.CanOpenLab, a.Args()).Count(&n).Error
	return n == 1, err
}

func (r repo) mine(ctx context.Context, userID int64, l query.List) (query.Page[Card], error) {
	return query.Fetch[Card](r.labs(ctx).Where("l.author_id = ?", userID), l, "l.id", cardColumns)
}

// save writes the lab, and its steps in the order they come. id 0 is a new lab.
func (r repo) save(ctx context.Context, id, authorID int64, in Input) (int64, error) {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var category int64
		if err := tx.Table("categories").Select("id").Where("slug = ?", in.Category).Take(&category).Error; err != nil {
			return apperr.Found(err, "category")
		}
		cols := map[string]any{
			"slug": in.Slug, "title": in.Title, "summary": in.Summary, "description": in.Description, "category_id": category,
			"image_id": in.ImageID, "difficulty": in.Difficulty, "estimated_minutes": in.EstimatedMinutes, "visibility": in.Visibility, "updated_at": time.Now(),
		}
		if id == 0 {
			err := tx.Raw(`INSERT INTO labs (slug, title, category_id, image_id, author_id) VALUES (?, ?, ?, ?, ?) RETURNING id`,
				in.Slug, in.Title, category, in.ImageID, authorID).Scan(&id).Error
			if err != nil {
				return err
			}
		}
		if err := tx.Table("labs").Where("id = ?", id).Updates(cols).Error; err != nil {
			return err
		}
		return saveSteps(tx, id, in.Steps)
	})
	return id, err
}

// saveSteps updates the steps that have an id, so the progress of the students stays
func saveSteps(tx *gorm.DB, labID int64, steps []Step) error {
	keep := []int64{0} // an empty NOT IN is always false
	for _, s := range steps {
		if s.ID != 0 {
			keep = append(keep, s.ID)
		}
	}
	if err := tx.Where("lab_id = ? AND id NOT IN ?", labID, keep).Delete(&Step{}).Error; err != nil {
		return err
	}
	for i, s := range steps {
		s.LabID, s.StepNumber = labID, i+1
		if s.ID == 0 {
			if err := tx.Create(&s).Error; err != nil {
				return err
			}
			continue
		}
		res := tx.Model(&Step{}).Where("id = ? AND lab_id = ?", s.ID, labID).Updates(map[string]any{
			"step_number": s.StepNumber, "title": s.Title, "instructions": s.Instructions, "hint": s.Hint, "check_spec": string(s.CheckSpec), "updated_at": time.Now(),
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return apperr.BadRequest("a step is not from this lab")
		}
	}
	return nil
}

func (r repo) setStatus(ctx context.Context, id int64, status string) error {
	cols := map[string]any{"status": status, "updated_at": time.Now()}
	if status == "published" {
		cols["published_at"] = gorm.Expr("coalesce(published_at, now())") // back from the archive it keeps its place
	}
	return r.db.WithContext(ctx).Table("labs").Where("id = ?", id).Updates(cols).Error
}

func (r repo) delete(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Exec("DELETE FROM labs WHERE id = ?", id).Error
}

// Image is one a lab can use
type Image struct {
	ID          int64  `json:"id"`
	Slug        string `json:"slug"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

func (r repo) images(ctx context.Context) ([]Image, error) {
	out := []Image{}
	err := r.db.WithContext(ctx).Table("images").Where("status = 'ready'").Order("slug, version DESC").Scan(&out).Error
	return out, err
}

func (r repo) imageReady(ctx context.Context, id int64) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Table("images").Where("id = ? AND status = 'ready'", id).Count(&n).Error
	return n > 0, err
}
