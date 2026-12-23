package lab

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/query"
)

// Card is one lab in a list.
type Card struct {
	ID               int64     `json:"id"`
	Slug             string    `json:"slug"`
	Title            string    `json:"title"`
	Summary          string    `json:"summary"`
	Difficulty       string    `json:"difficulty"`
	EstimatedMinutes int       `json:"estimated_minutes"`
	StartsCount      int64     `json:"starts_count"`
	CompletionsCount int64     `json:"completions_count"`
	PublishedAt      time.Time `json:"published_at"`
	CategorySlug     string    `json:"category_slug"`
	CategoryName     string    `json:"category_name"`
	SortKey          string    `json:"-"`
}

// Filter narrows the catalog, zero fields do not filter.
type Filter struct {
	Search, Category, Difficulty string
	MaxMinutes                   int
}

var difficulties = []string{"beginner", "intermediate", "advanced"}

func parseFilter(q url.Values) (Filter, error) {
	f := Filter{Search: strings.TrimSpace(q.Get("q")), Category: q.Get("category"), Difficulty: q.Get("difficulty")}
	bad := map[string]string{}
	if len(f.Search) > 100 || strings.ContainsRune(f.Search, 0) {
		bad["q"] = "must be at most 100 characters"
	}
	if f.Difficulty != "" && !slices.Contains(difficulties, f.Difficulty) {
		bad["difficulty"] = "must be one of: " + strings.Join(difficulties, " ")
	}
	if s := q.Get("max_minutes"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			bad["max_minutes"] = "must be between 1 and 1000"
		}
		f.MaxMinutes = n
	}
	if len(bad) > 0 {
		return Filter{}, apperr.InvalidFields(bad)
	}
	return f, nil
}

// Repository is what the service needs from the database.
type Repository interface {
	Catalog(ctx context.Context, f Filter, p query.Page) ([]Card, error)
}

type Service struct{ repo Repository }

func NewService(r Repository) *Service { return &Service{r} }

// Catalog is one page of the published public labs.
func (s *Service) Catalog(ctx context.Context, f Filter, p query.Page) ([]Card, *string, error) {
	rows, err := s.repo.Catalog(ctx, f, p)
	if err != nil {
		return nil, nil, err
	}
	rows, next := query.Next(p, rows, func(c Card) (string, int64) { return c.SortKey, c.ID })
	return rows, next, nil
}
