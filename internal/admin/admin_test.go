package admin

import (
	"strings"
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
	db.Exec("INSERT INTO sessions (id, user_id, lab_id, image_id, state, expires_at) VALUES (gen_random_uuid(), 1, 1, 2, 'running', now() + interval '1 hour')")
	c.Call(204, root, "PATCH", "/admin/users/1", `{"banned": true}`)
	var live int64
	if db.Table("sessions").Where("state = 'running'").Count(&live); live != 0 {
		t.Fatal("a banned user still has a session")
	}
	c.Call(200, root, "GET", "/admin/users?q=ana", "", &users)
	if len(users.Items) != 1 || users.Items[0].BannedAt == nil {
		t.Fatalf("banned = %+v", users)
	}
	c.Call(204, root, "PATCH", "/admin/users/1", `{"banned": false, "role": "admin"}`)
	c.Call(400, root, "PATCH", "/admin/users/1", `{"email": "nope"}`)
	c.Call(400, root, "PATCH", "/admin/users/1", `{"display_name": "`+strings.Repeat("ș", 61)+`"}`)
	c.Call(204, root, "PATCH", "/admin/users/1", `{"email": "Ana@New.com", "display_name": " Ana "}`)
	c.Call(200, root, "GET", "/admin/users?q=ana@new.com", "", &users)
	if len(users.Items) != 1 || users.Items[0].DisplayName != "Ana" {
		t.Fatalf("edited = %+v", users)
	}
	db.Exec("UPDATE users SET email = 'root@x.com' WHERE id = 2")
	c.Call(409, root, "PATCH", "/admin/users/1", `{"email": "root@x.com"}`)

	var labs query.Page[Lab]
	c.Call(404, root, "PATCH", "/admin/labs/2", `{"status": "published"}`) // nobody asked to publish it
	db.Exec("UPDATE labs SET status = 'pending' WHERE id = 2")
	c.Call(404, root, "PATCH", "/admin/labs/2", `{"status": "archived"}`)
	c.Call(204, root, "PATCH", "/admin/labs/2", `{"status": "draft"}`)
	c.Call(404, root, "PATCH", "/admin/labs/1", `{"status": "draft"}`)
	db.Exec("UPDATE labs SET status = 'pending' WHERE id = 2")
	c.Call(200, root, "GET", "/admin/labs?status=pending", "", &labs)
	if len(labs.Items) != 1 || labs.Items[0].Slug != "two" {
		t.Fatalf("pending = %+v", labs)
	}
	c.Call(204, root, "PATCH", "/admin/labs/2", `{"status": "published"}`)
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

	var locked bool
	if db.Raw("SELECT locked FROM labs WHERE id = 1").Scan(&locked); !locked {
		t.Fatal("the author can publish it again")
	}
	c.Call(400, root, "PATCH", "/admin/categories/1", `{"name": " "}`)
	c.Call(404, root, "PATCH", "/admin/categories/9", `{"name": "Basic"}`)
	c.Call(204, root, "PATCH", "/admin/categories/1", `{"name": "Basic"}`)
	db.Exec("INSERT INTO classrooms (owner_id, name, join_code) VALUES (1, 'C', 'CODE'), (1, 'D', 'CODE2')")
	db.Exec("INSERT INTO classroom_members (classroom_id, user_id) VALUES (1, 2)")
	var classes query.Page[Classroom]
	c.Call(200, root, "GET", "/admin/classrooms?q=c", "", &classes)
	if len(classes.Items) != 1 || classes.Items[0].Owner != "ana" || classes.Items[0].Members != 1 {
		t.Fatalf("classes = %+v", classes)
	}
	c.Call(204, root, "DELETE", "/admin/classrooms/2", "")
	c.Call(409, root, "DELETE", "/admin/categories/1", "") // it has labs
	c.Call(409, root, "DELETE", "/admin/images/1", "")
	c.Call(409, root, "DELETE", "/admin/users/1", "") // has a class
	c.Call(409, root, "DELETE", "/admin/users/2", "") // root
	c.Call(404, root, "DELETE", "/admin/labs/9", "")
	c.Call(403, 9, "DELETE", "/admin/labs/1", "")
	c.Call(204, root, "DELETE", "/admin/labs/1", "") // with its old session
	c.Call(204, root, "DELETE", "/admin/categories/2", "")

	// only what worked is in the log
	var log query.Page[AuditEntry]
	c.Call(200, root, "GET", "/admin/audit", "", &log)
	want := []string{"category.delete", "lab.delete", "classroom.delete", "category.update", "image.update", "category.create", "lab.update", "lab.update", "lab.update", "user.update", "user.update", "user.update"}
	if len(log.Items) != len(want) {
		t.Fatalf("log = %+v", log)
	}
	for i, e := range log.Items {
		if e.Action != want[i] || *e.Actor != "root" {
			t.Errorf("log %d = %+v, want %s", i, e, want[i])
		}
	}
	if m := string(log.Items[11].Metadata); m != `{"banned": true}` && m != `{"banned":true}` {
		t.Errorf("metadata = %s", m)
	}
}
