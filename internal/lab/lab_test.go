package lab

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ursus161/shellcamp/internal/testdb"
)

func TestCatalog(t *testing.T) {
	db := testdb.New(t)
	if err := db.Exec(`
		INSERT INTO categories (slug, name) VALUES ('basics', 'Basics'), ('net', 'Net');
		INSERT INTO images (slug, version, runtime_ref) VALUES ('alpine', '1', 'alpine');
		INSERT INTO labs (slug, title, summary, category_id, image_id, difficulty, estimated_minutes, starts_count, status, visibility, published_at)
		SELECT v.slug, v.title, v.summary, (SELECT id FROM categories WHERE slug = v.cat), (SELECT id FROM images), v.diff, v.mins, v.starts, v.status, v.vis,
		       CASE WHEN v.status = 'published' THEN timestamptz '2026-12-01' + v.day * interval '1 day' END
		FROM (VALUES
			('aaa', 'Zombie processes', 'reap your children',   'basics', 'beginner', 10, 5, 'published', 'public',   1),
			('bbb', 'file permissions', 'chmod and friends',    'basics', 'advanced', 30, 5, 'published', 'public',   1),
			('ccc', 'Ports 100%',       'listen on a socket',   'net',    'beginner', 20, 9, 'published', 'public',   2),
			('ddd', 'Hidden draft',     '',                     'net',    'beginner', 20, 0, 'draft',     'public',   3),
			('eee', 'Secret',           '',                     'net',    'beginner', 20, 0, 'published', 'private',  4),
			('fff', 'By link',          '',                     'net',    'beginner', 20, 0, 'published', 'unlisted', 5)
		) v(slug, title, summary, cat, diff, mins, starts, status, vis, day)`).Error; err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	NewHandler(NewService(NewRepository(db))).Register(r.Group("/"))

	// walks every page one lab at a time, so each order also proves its cursor
	walk := func(q url.Values) (slugs []string) {
		q.Set("limit", "1")
		for {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/labs?"+q.Encode(), nil))
			var got struct {
				Data []Card
				Meta struct {
					NextCursor string `json:"next_cursor"`
					HasMore    bool   `json:"has_more"`
				}
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.Data == nil {
				t.Fatalf("%v: %d %s", q, w.Code, w.Body)
			}
			for _, l := range got.Data {
				slugs = append(slugs, l.Slug)
			}
			if !got.Meta.HasMore || len(slugs) > 10 {
				return slugs
			}
			q.Set("cursor", got.Meta.NextCursor)
		}
	}
	for q, want := range map[string][]string{
		"":                                    {"ccc", "bbb", "aaa"},
		"sort=published_at":                   {"aaa", "bbb", "ccc"},
		"sort=title":                          {"bbb", "ccc", "aaa"},
		"sort=-title":                         {"aaa", "ccc", "bbb"},
		"sort=-popular":                       {"ccc", "bbb", "aaa"},
		"sort=minutes":                        {"aaa", "ccc", "bbb"},
		"sort=-updated_at":                    {"ccc", "bbb", "aaa"},
		"category=basics":                     {"bbb", "aaa"},
		"category=basics&difficulty=beginner": {"aaa"},
		"category=nope":                       nil,
		"max_minutes=20":                      {"ccc", "aaa"},
		"q=chmod":                             {"bbb"}, // summary word
		"q=zomb":                              {"aaa"}, // part of the title
		"q=permisions":                        {"bbb"}, // typo
		"q=%25":                               {"ccc"}, // a literal %
		"q=secret":                            nil,
	} {
		v, _ := url.ParseQuery(q)
		if got := walk(v); !slices.Equal(got, want) {
			t.Errorf("%q = %v, want %v", q, got, want)
		}
	}
	for _, q := range []string{"difficulty=hard", "max_minutes=x", "sort=password", "cursor=x", "limit=99"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/labs?"+q, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%q = %d %s", q, w.Code, w.Body)
		}
	}
}
