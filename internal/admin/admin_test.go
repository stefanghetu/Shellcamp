package admin

import (
	"testing"

	"github.com/ursus161/shellcamp/internal/query"
	"github.com/ursus161/shellcamp/internal/testdb"
	"github.com/ursus161/shellcamp/internal/testhttp"
)

func TestAdmin(t *testing.T) {
	const ana, root = 1, 2
	db := testdb.New(t)
	if err := db.Exec(`
		INSERT INTO users (username, email, password_hash, role) VALUES ('ana', 'a@x', '!', 'member'), ('root', 'r@x', '!', 'admin');
		INSERT INTO categories (slug, name) VALUES ('basics', 'Basics');
		INSERT INTO images (slug, version, rootfs_path, base_image_id) VALUES ('alpine', '1', '/', NULL), ('tools', '1', '/', 1);
		INSERT INTO labs (slug, title, category_id, image_id, author_id, status, published_at) VALUES
			('one', 'One', 1, 2, 1, 'published', now()), ('two', 'Two', 1, 1, 1, 'draft', NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	c := testhttp.New(t, root, NewHandler(NewService(db)).Register)
	c.Call(401, 0, "GET", "/admin/users", "")
	c.Call(403, ana, "GET", "/admin/users", "")

	var users query.Page[User]
	c.Call(200, root, "GET", "/admin/users?q=AN", "", &users)
	if len(users.Items) != 1 || users.Items[0].Username != "ana" {
		t.Fatalf("users = %+v", users)
	}
	c.Call(409, root, "PATCH", "/admin/users/2", `{"role": "member"}`)
	c.Call(404, root, "PATCH", "/admin/users/9", `{"banned": true}`)
	c.Call(400, root, "PATCH", "/admin/users/1", `{"role": "god"}`)
	c.Call(204, root, "PATCH", "/admin/users/1", `{"banned": true}`)
	c.Call(200, root, "GET", "/admin/users?q=ana", "", &users)
	if len(users.Items) != 1 || users.Items[0].BannedAt == nil {
		t.Fatalf("banned = %+v", users)
	}
	c.Call(204, root, "PATCH", "/admin/users/1", `{"banned": false, "role": "admin"}`)

	var labs query.Page[Lab]
	c.Call(404, root, "PATCH", "/admin/labs/2", `{"status": "published"}`)
	c.Call(204, root, "PATCH", "/admin/labs/1", `{"status": "archived"}`)
	c.Call(200, root, "GET", "/admin/labs?q=one", "", &labs)
	if len(labs.Items) != 1 || labs.Items[0].Slug != "one" {
		t.Fatalf("labs = %+v", labs)
	}

	c.Call(201, root, "POST", "/admin/categories", `{"slug": "net", "name": "Networking"}`)
	c.Call(409, root, "POST", "/admin/categories", `{"slug": "net", "name": "Networking"}`)
	c.Call(400, root, "POST", "/admin/categories", `{"slug": "Net", "name": "Networking"}`)

	var images struct{ Items []Image }
	c.Call(204, root, "PATCH", "/admin/images/2", `{"status": "deprecated"}`)
	c.Call(200, root, "GET", "/admin/images", "", &images)
	if i := images.Items; len(i) != 2 || *i[1].Base != "alpine:1" || i[1].Status != "deprecated" || i[1].Labs != 1 {
		t.Fatalf("images = %+v", i)
	}

	// only what worked is in the log
	var log query.Page[AuditEntry]
	c.Call(200, root, "GET", "/admin/audit", "", &log)
	want := []string{"image.update", "category.create", "lab.update", "user.update", "user.update"}
	if len(log.Items) != len(want) {
		t.Fatalf("log = %+v", log)
	}
	for i, e := range log.Items {
		if e.Action != want[i] || *e.Actor != "root" {
			t.Errorf("log %d = %+v, want %s", i, e, want[i])
		}
	}
	if m := string(log.Items[4].Metadata); m != `{"banned": true}` && m != `{"banned":true}` {
		t.Errorf("metadata = %s", m)
	}
}
