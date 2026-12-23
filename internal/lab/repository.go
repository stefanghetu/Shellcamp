package lab

import (
	"context"

	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/query"
)

var (
	newest = query.Sort{Expr: "l.published_at", Type: "timestamptz", Desc: true}

	sorts = query.Sorts{
		"":              newest,
		"-published_at": newest,
		"published_at":  {Expr: "l.published_at", Type: "timestamptz"},
		"-updated_at":   {Expr: "l.updated_at", Type: "timestamptz", Desc: true},
		"title":         {Expr: "lower(l.title)", Type: "text"},
		"-title":        {Expr: "lower(l.title)", Type: "text", Desc: true},
		"-popular":      {Expr: "l.starts_count", Type: "bigint", Desc: true},
		"minutes":       {Expr: "l.estimated_minutes", Type: "int"},
		"-minutes":      {Expr: "l.estimated_minutes", Type: "int", Desc: true},
	}
)

type repo struct{ db *gorm.DB }

func NewRepository(db *gorm.DB) Repository { return repo{db} }

func (r repo) Catalog(ctx context.Context, f Filter, p query.Page) ([]Card, error) {
	db := r.db.WithContext(ctx).Table("labs l").
		Joins("JOIN categories c ON c.id = l.category_id").
		Select("l.id, l.slug, l.title, l.summary, l.difficulty, l.estimated_minutes, l.starts_count, l.completions_count, l.published_at, " +
			"c.slug AS category_slug, c.name AS category_name, " + p.SortKey()).
		Where("l.status = 'published' AND l.visibility = 'public'")
	if f.Category != "" {
		db = db.Where("c.slug = ?", f.Category)
	}
	if f.Difficulty != "" {
		db = db.Where("l.difficulty = ?", f.Difficulty)
	}
	if f.MaxMinutes > 0 {
		db = db.Where("l.estimated_minutes <= ?", f.MaxMinutes)
	}
	if f.Search != "" {
		// words anywhere in the title or summary, or a part of the title; word_similarity forgives typos
		db = db.Where("(l.search_vec @@ plainto_tsquery('simple', ?) OR l.title ILIKE ? OR ? <% l.title)",
			f.Search, query.Contains(f.Search), f.Search)
	}
	var out []Card
	err := p.Apply(db, "l.id").Scan(&out).Error
	return out, err
}
