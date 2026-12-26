package lab

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/query"
	"github.com/ursus161/shellcamp/internal/testdb"
)

func TestCatalog(t *testing.T) {
	db := testdb.New(t)
	// b and c have the same date and length, only the id tells them apart
	if err := db.Exec(`
		INSERT INTO categories (slug, name) VALUES ('basics', 'Basics'), ('net', 'Networking');
		INSERT INTO images (slug, version, rootfs_path) VALUES ('alpine', '1', '/');
		INSERT INTO labs (slug, title, summary, category_id, image_id, difficulty, estimated_minutes, status, published_at) VALUES
			('aaa', 'Processes', 'All about ps', 1, 1, 'beginner', 30, 'published', '2026-01-01'),
			('bbb', 'Signals', 'Kill things', 1, 1, 'advanced', 10, 'published', '2026-01-02'),
			('ccc', 'pipes 100%', '', 2, 1, 'beginner', 10, 'published', '2026-01-02'),
			('ddd', 'Draft', '', 1, 1, 'beginner', 5, 'draft', NULL);
		UPDATE labs SET starts_count = 7 WHERE slug = 'aaa'`).Error; err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	NewHandler(NewService(db)).Register(r.Group(""))
	get := func(q url.Values, code int) (p query.Page[Card]) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/labs?"+q.Encode(), nil))
		if w.Code != code {
			t.Fatalf("%v: %d %s", q, w.Code, w.Body)
		}
		json.Unmarshal(w.Body.Bytes(), &p)
		return p
	}

	for q, want := range map[string]string{
		"":                                  "ccc bbb aaa",
		"sort=oldest":                       "aaa bbb ccc",
		"sort=title":                        "ccc aaa bbb",
		"sort=shortest":                     "bbb ccc aaa",
		"sort=longest":                      "aaa ccc bbb",
		"sort=popular":                      "aaa ccc bbb",
		"minutes=10":                        "ccc bbb",
		"category=basics":                   "bbb aaa",
		"category=nope":                     "",
		"difficulty=beginner":               "ccc aaa",
		"q=ps":                              "aaa", // in the summary
		"q=igna":                            "bbb",
		"q=proceses":                        "aaa", // typo
		"q=0%25":                            "ccc", // % is not a wildcard
		"q=_":                               "",
		"q=kill&category=basics&sort=title": "bbb",
	} {
		v, _ := url.ParseQuery(q)
		v.Set("limit", "1") // a page at a time, to go through the cursors too
		var got []string
		for {
			p := get(v, 200)
			for _, l := range p.Items {
				got = append(got, l.Slug)
			}
			if p.NextCursor == nil {
				break
			}
			v.Set("cursor", *p.NextCursor)
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%q: got %q, want %q", q, s, want)
		}
	}

	next := *get(url.Values{"limit": {"1"}}, 200).NextCursor
	edited := base64.RawURLEncoding.EncodeToString([]byte(`{"s":"newest","k":"x","i":1}`))
	for _, q := range []url.Values{
		{"limit": {"0"}}, {"minutes": {"x"}}, {"limit": {"51"}}, {"sort": {"id; DROP TABLE labs"}}, {"cursor": {"!"}}, {"cursor": {"bnVsbA"}},
		{"cursor": {edited}}, {"cursor": {next}, "sort": {"title"}}, {"q": {"\x00"}}, {"q": {"\xff"}},
	} {
		get(q, 400)
	}
}
