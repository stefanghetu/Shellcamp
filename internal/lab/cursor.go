package lab

import (
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// the cursor is the last lab of a page, the next page starts right after it
// the frontend gets it as an opaque token and just sends it back
type cursor struct {
	at time.Time
	id int64
}

var errBadCursor = errors.New("bad cursor")

func (c cursor) encode() string {
	raw := c.at.UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(c.id, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(s string) (cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return cursor{}, errBadCursor
	}
	at, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return cursor{}, errBadCursor
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return cursor{}, errBadCursor
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return cursor{}, errBadCursor
	}
	return cursor{at: t, id: n}, nil
}

// % and _ are wildcards for ILIKE, escape them so the search matches them literally
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeLike(s string) string {
	return likeEscaper.Replace(s)
}
