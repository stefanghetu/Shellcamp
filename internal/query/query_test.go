package query

import (
	"net/url"
	"testing"
)

var sorts = Sorts{
	"":      {Expr: "at", Type: "timestamptz", Desc: true},
	"title": {Expr: "lower(title)", Type: "text"},
	"count": {Expr: "n", Type: "bigint"},
}

type row struct {
	key string
	id  int64
}

func TestCursor(t *testing.T) {
	for name, key := range map[string]string{"": "2026-12-14 17:42:00.123456+00", "title": `ăî "x"`, "count": "42"} {
		p, err := ParsePage(url.Values{"sort": {name}, "limit": {"1"}}, sorts)
		if err != nil {
			t.Fatal(err)
		}
		rows, next := Next(p, []row{{key, 7}, {"later", 8}}, func(r row) (string, int64) { return r.key, r.id })
		if len(rows) != 1 || next == nil {
			t.Fatalf("%q: rows %v, next %v", name, rows, next)
		}
		p, err = ParsePage(url.Values{"sort": {name}, "cursor": {*next}}, sorts)
		if err != nil || p.after.Key != key || p.after.ID != 7 {
			t.Fatalf("%q: after %+v, %v", name, p.after, err)
		}
		other := "title"
		if name == other {
			other = "count"
		}
		if _, err := ParsePage(url.Values{"sort": {other}, "cursor": {*next}}, sorts); err == nil {
			t.Errorf("cursor of %q accepted under %q", name, other)
		}
	}
	if rows, next := Next(Page{Limit: 2}, []row{{"a", 1}, {"b", 2}}, func(r row) (string, int64) { return r.key, r.id }); len(rows) != 2 || next != nil {
		t.Errorf("full last page: rows %v, next %v", rows, next)
	}
}

func TestParsePageRejects(t *testing.T) {
	for _, q := range []string{
		"limit=0", "limit=51", "limit=x", "sort=password_hash", "cursor=!!!", "cursor=bm8",
		"cursor=eyJzIjoiIiwiayI6Inllc3RlcmRheSIsImkiOjF9", // k: "yesterday"
	} {
		v, _ := url.ParseQuery(q)
		if _, err := ParsePage(v, sorts); err == nil {
			t.Errorf("%s accepted", q)
		}
	}
}

func TestContains(t *testing.T) {
	if got := Contains(`100%_a\b`); got != `%100\%\_a\\b%` {
		t.Fatalf("got %q", got)
	}
}
