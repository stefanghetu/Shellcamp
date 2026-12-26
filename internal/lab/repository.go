package lab

import (
	"context"
	"time"

	"gorm.io/gorm"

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
	PublishedAt      *time.Time `json:"published_at"`
	CategorySlug     string     `json:"category_slug"`
	CategoryName     string     `json:"category_name"`
}

const cardColumns = `l.id, l.slug, l.title, l.summary, l.difficulty, l.estimated_minutes, l.status, l.published_at,
	c.slug AS category_slug, c.name AS category_name`

// sorts of the catalog, each one has its index
var sorts = map[string]query.Sort{
	"newest":   {Key: "l.published_at", Type: "timestamptz", Desc: true},
	"oldest":   {Key: "l.published_at", Type: "timestamptz"},
	"title":    {Key: "lower(l.title)", Type: "text"},
	"shortest": {Key: "l.estimated_minutes", Type: "int"},
}

type filter struct{ category, difficulty, search string }

func (r repo) labs(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("labs l").Joins("JOIN categories c ON c.id = l.category_id")
}

func (r repo) catalog(ctx context.Context, f filter, l query.List) (query.Page[Card], error) {
	db := r.labs(ctx).Where("l.status = 'published'")
	if f.category != "" {
		db = db.Where("c.slug = ?", f.category)
	}
	if f.difficulty != "" {
		db = db.Where("l.difficulty = ?", f.difficulty)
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
	err := r.db.WithContext(ctx).Table("categories c").Joins("LEFT JOIN labs l ON l.category_id = c.id AND l.status = 'published'").
		Select("c.slug, c.name, count(l.id) AS labs").Group("c.id").Order("c.sort_order, c.name").Scan(&out).Error
	return out, err
}
