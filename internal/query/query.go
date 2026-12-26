// Package query is sorting and keyset pagination, the same for every list.
package query

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
)

const (
	defaultLimit = 20
	maxLimit     = 50
)

// Sort is one way to order a list. Key and Type go straight into the SQL, so they
// are always constants in our code, a request only picks a sort by its name.
type Sort struct {
	Key  string // e.g. l.published_at, must not be null
	Type string // e.g. timestamptz
	Desc bool
}

// List is what the client asked for: ?limit=20&sort=newest&cursor=...
type List struct {
	limit int
	name  string
	sort  Sort
	after *cursor
}

// cursor is the last row of a page. The client gets it as an opaque token and sends it back.
type cursor struct {
	Sort string `json:"s"`
	Key  string `json:"k"`
	ID   int64  `json:"i"`
}

var errBadCursor = apperr.BadRequest("bad cursor")

// Parse reads the list params, def is the sort used when there is none in the url.
func Parse(v url.Values, sorts map[string]Sort, def string) (List, error) {
	l := List{limit: defaultLimit, name: def}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxLimit {
			return l, apperr.BadRequest("limit must be between 1 and 50")
		}
		l.limit = n
	}
	if s := v.Get("sort"); s != "" {
		l.name = s
	}
	var ok bool
	if l.sort, ok = sorts[l.name]; !ok {
		return l, apperr.BadRequest("unknown sort")
	}
	if s := v.Get("cursor"); s != "" {
		raw, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil || json.Unmarshal(raw, &l.after) != nil || l.after == nil || l.after.Sort != l.name {
			return l, errBadCursor
		}
	}
	return l, nil
}

type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"` // null on the last page
}

type row[T any] struct {
	Item      T `gorm:"embedded"`
	CursorKey string
	CursorID  int64
}

// Fetch loads a page of db, which already has its table, joins and filters.
// The id breaks ties, so no row is skipped or shown twice.
func Fetch[T any](db *gorm.DB, l List, id, columns string) (Page[T], error) {
	cmp, dir := ">", "ASC"
	if l.sort.Desc {
		cmp, dir = "<", "DESC"
	}
	if l.after != nil {
		db = db.Where("("+l.sort.Key+", "+id+") "+cmp+" (CAST(? AS "+l.sort.Type+"), ?)", l.after.Key, l.after.ID)
	}
	var rows []row[T]
	err := db.Select(columns + ", CAST(" + l.sort.Key + " AS text) AS cursor_key, " + id + " AS cursor_id").
		Order(l.sort.Key + " " + dir + ", " + id + " " + dir).
		Limit(l.limit + 1). // the extra row tells if there is a next page
		Scan(&rows).Error
	if err != nil {
		// class 22 is bad data, here it can only be a cursor that somebody edited
		if pg := new(pgconn.PgError); l.after != nil && errors.As(err, &pg) && strings.HasPrefix(pg.Code, "22") {
			err = errBadCursor
		}
		return Page[T]{}, err
	}
	p := Page[T]{Items: make([]T, 0, len(rows))} // [] in the json, not null
	if len(rows) > l.limit {
		rows = rows[:l.limit]
		last := rows[l.limit-1]
		raw, _ := json.Marshal(cursor{l.name, last.CursorKey, last.CursorID})
		next := base64.RawURLEncoding.EncodeToString(raw)
		p.NextCursor = &next
	}
	for _, r := range rows {
		p.Items = append(p.Items, r.Item)
	}
	return p, nil
}

// % and _ are wildcards for ILIKE, escape them so the search takes them literally
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Contains is the ILIKE pattern for "has s in it"
func Contains(s string) string { return "%" + likeEscaper.Replace(s) + "%" }
