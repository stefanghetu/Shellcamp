package lab

import (
	"context"
	"net/url"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/query"
)

type Service struct{ repo repo }

func NewService(db *gorm.DB) *Service { return &Service{repo{db}} }

func (s *Service) catalog(ctx context.Context, v url.Values) (query.Page[Card], error) {
	l, err := query.Parse(v, sorts, "newest")
	if err != nil {
		return query.Page[Card]{}, err
	}
	f := filter{v.Get("category"), v.Get("difficulty"), strings.TrimSpace(v.Get("q"))}
	if len(f.search) > 100 || !utf8.ValidString(f.search) || strings.ContainsRune(f.search, 0) {
		return query.Page[Card]{}, apperr.BadRequest("the search is too long or not text")
	}
	return s.repo.catalog(ctx, f, l)
}
