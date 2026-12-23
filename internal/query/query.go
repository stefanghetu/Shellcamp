// Package query pages, sorts and searches lists. Sorts come from a fixed
// allowlist per list, so nothing from the URL reaches the SQL as code.
package query

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
)

const (
	defaultLimit = 20
	maxLimit     = 50
)

// Sort is one allowed order: an SQL expression, its type and the direction.
// The id breaks ties in the same direction, so (expr, id) is one row comparison.
type Sort struct {
	Expr, Type string // e.g. "l.published_at", "timestamptz"
	Desc       bool
}

// Sorts maps the sort= value to its order. The key "" names the default.
type Sorts map[string]Sort

// Page is a validated page request.
type Page struct {
	Limit int
	sort  Sort
	name  string
	after *cursor
}

// cursor is the position after the last row. The client treats it as opaque.
type cursor struct {
	Sort string `json:"s"`
	Key  string `json:"k"`
	ID   int64  `json:"i"`
}

// ParsePage reads limit, sort and cursor.
func ParsePage(q url.Values, sorts Sorts) (Page, error) {
	limit, err := parseLimit(q)
	if err != nil {
		return Page{}, err
	}
	p := Page{Limit: limit, name: q.Get("sort")}
	var ok bool
	if p.sort, ok = sorts[p.name]; !ok {
		return Page{}, apperr.InvalidFields(map[string]string{"sort": "is not a known order"})
	}
	if s := q.Get("cursor"); s != "" {
		raw, err := base64.RawURLEncoding.DecodeString(s)
		p.after = &cursor{}
		// a cursor only makes sense under the order it was made for
		if err != nil || json.Unmarshal(raw, p.after) != nil || p.after.Sort != p.name || !validKey(p.sort.Type, p.after.Key) {
			return Page{}, apperr.InvalidFields(map[string]string{"cursor": "is not valid"})
		}
	}
	return p, nil
}

func parseLimit(q url.Values) (int, error) {
	s := q.Get("limit")
	if s == "" {
		return defaultLimit, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > maxLimit {
		return 0, apperr.InvalidFields(map[string]string{"limit": "must be between 1 and " + strconv.Itoa(maxLimit)})
	}
	return n, nil
}

// Apply orders db and seeks past the cursor. idCol is the unique tie breaker.
// The query must also select SortKey. One extra row tells whether there is a next page.
func (p Page) Apply(db *gorm.DB, idCol string) *gorm.DB {
	dir, op := "ASC", ">"
	if p.sort.Desc {
		dir, op = "DESC", "<"
	}
	if p.after != nil {
		db = db.Where("("+p.sort.Expr+", "+idCol+") "+op+" (CAST(? AS "+p.sort.Type+"), ?)", p.after.Key, p.after.ID)
	}
	return db.Order(p.sort.Expr + " " + dir + ", " + idCol + " " + dir).Limit(p.Limit + 1)
}

// SortKey is the select expression of the sort value, as text: exact, whatever the type.
func (p Page) SortKey() string { return "CAST(" + p.sort.Expr + " AS text) AS sort_key" }

// Next cuts the extra row off and makes the cursor of the next page, nil on the last one.
func Next[T any](p Page, rows []T, key func(T) (sortKey string, id int64)) ([]T, *string) {
	if len(rows) <= p.Limit {
		return rows, nil
	}
	rows = rows[:p.Limit]
	k, id := key(rows[p.Limit-1])
	raw, _ := json.Marshal(cursor{Sort: p.name, Key: k, ID: id})
	s := base64.RawURLEncoding.EncodeToString(raw)
	return rows, &s
}

// ParseOffset reads limit and offset, for the admin tables.
func ParseOffset(q url.Values) (limit, offset int, err error) {
	if limit, err = parseLimit(q); err != nil {
		return 0, 0, err
	}
	if s := q.Get("offset"); s != "" {
		if offset, err = strconv.Atoi(s); err != nil || offset < 0 || offset > 1_000_000 {
			return 0, 0, apperr.InvalidFields(map[string]string{"offset": "must be a positive number"})
		}
	}
	return limit, offset, nil
}

// % and _ are wildcards for ILIKE, escape them so the search matches them literally
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Contains is the ILIKE pattern that matches s anywhere.
func Contains(s string) string { return "%" + likeEscaper.Replace(s) + "%" }

// validKey rejects a hand-made cursor before postgres fails to cast it, which would be a 500.
func validKey(typ, key string) bool {
	switch typ {
	case "bigint", "int":
		_, err := strconv.ParseInt(key, 10, 64)
		return err == nil
	case "timestamptz":
		_, err := time.Parse("2006-01-02 15:04:05.999999Z07", key)
		if err != nil {
			_, err = time.Parse("2006-01-02 15:04:05.999999Z07:00", key)
		}
		return err == nil
	}
	return !strings.ContainsRune(key, 0) // text cannot hold NUL
}
