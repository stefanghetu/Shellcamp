package landing

import (
	"testing"

	"github.com/ursus161/shellcamp/internal/lab"
	"github.com/ursus161/shellcamp/internal/testdb"
	"github.com/ursus161/shellcamp/internal/testhttp"
)

func TestLanding(t *testing.T) {
	db := testdb.New(t)
	if err := db.Exec(`
		INSERT INTO users (username, email, password_hash) VALUES ('ana', 'a@x', '!');
		INSERT INTO categories (slug, name) VALUES ('basics', 'Basics');
		INSERT INTO images (slug, version, rootfs_path) VALUES ('alpine', '1', '/');
		INSERT INTO labs (slug, title, category_id, image_id, status, published_at) VALUES
			('one', 'One', 1, 1, 'published', now()), ('two', 'Two', 1, 1, 'draft', NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	var l Landing
	testhttp.New(t, 0, NewHandler(db, lab.NewService(db)).Register).Call(200, 0, "GET", "/landing", "", &l)
	if l.Labs != 1 || l.Users != 1 || len(l.NewestLabs) != 1 || l.NewestLabs[0].Slug != "one" || len(l.PopularLabs) != 1 || len(l.Categories) != 1 {
		t.Fatalf("landing = %+v", l)
	}
}
