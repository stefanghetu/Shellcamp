package lab

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ursus161/shellcamp/internal/testdb"
	"github.com/ursus161/shellcamp/internal/testhttp"
)

const spec = `{"checks": [{"fileExists": {"path": "/a"}}]}`

func body(slug, steps string) string {
	return fmt.Sprintf(`{"slug": %q, "title": "T", "summary": "", "description": "D", "category": "basics",
		"image_id": 1, "difficulty": "beginner", "estimated_minutes": 5, "steps": [%s]}`, slug, steps)
}

func step(id int64, title string) string {
	return fmt.Sprintf(`{"id": %d, "title": %q, "check_spec": %s}`, id, title, spec)
}

func TestEditor(t *testing.T) {
	db := testdb.New(t)
	exec := func(sql string) {
		t.Helper()
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users (username, email, password_hash) VALUES ('ana', 'a@x', '!'), ('bob', 'b@x', '!'), ('root', 'r@x', '!');
		INSERT INTO categories (slug, name) VALUES ('basics', 'Basics');
		INSERT INTO images (slug, version, rootfs_path, status) VALUES ('alpine', '1', '/', 'ready'), ('new', '1', '/', 'building')`)
	const guest, ana, bob, root = 0, 1, 2, 3
	c := testhttp.New(t, root, NewHandler(NewService(db)).Register)
	call := func(code int, who int64, method, path, body string) (l Lab) {
		t.Helper()
		if code == 200 || code == 201 {
			c.Call(code, who, method, path, body, &l)
		} else {
			c.Call(code, who, method, path, body)
		}
		return l
	}

	call(401, guest, "POST", "/labs", body("one", ""))
	l := call(201, ana, "POST", "/labs", body("one", step(0, "a")+","+step(0, "b")))
	path := fmt.Sprintf("/labs/%d", l.ID)
	if l.Status != "draft" || !l.CanEdit || *l.Author != "ana" || len(l.Steps) != 2 {
		t.Fatalf("lab = %+v", l)
	}
	for _, b := range []string{
		body("x", ""), body("two", `{"title": "a", "check_spec": {"checks": []}}`), body("two", `{"title": "a"}`), body("two", step(0, " ")),
		strings.Replace(body("two", ""), `"image_id": 1`, `"image_id": 2`, 1), strings.Replace(body("two", ""), "beginner", "easy", 1),
		strings.Replace(body("two", ""), `"D"`, `"\u0000"`, 1),
	} {
		call(400, ana, "POST", "/labs", b)
	}
	call(409, bob, "POST", "/labs", body("one", ""))

	// a draft is only for its author and admins
	for who, code := range map[int64]int{guest: 404, bob: 404, ana: 200, root: 200} {
		call(code, who, "GET", path, "")
	}
	call(404, bob, "PUT", path, body("one", ""))
	if l = call(200, ana, "POST", path+"/publish", ""); l.Status != "pending" || l.PublishedAt != nil {
		t.Fatalf("published without an admin: %+v", l)
	}
	call(404, bob, "GET", path, "")
	call(409, ana, "POST", path+"/archive", "")
	call(409, ana, "PUT", path, body("one", "")) // it needs a step to be approved
	l = call(200, root, "POST", path+"/publish", "")
	if l.PublishedAt == nil {
		t.Fatal("no publish date")
	}
	call(403, bob, "PUT", path, body("one", ""))
	call(403, bob, "POST", path+"/archive", "")
	if got := call(200, bob, "GET", path, ""); got.CanEdit || got.Steps[0].CheckSpec != nil {
		t.Fatalf("bob sees the answers: %+v", got)
	}

	// swap the steps and add one between them, the progress on them stays
	a, b := l.Steps[0].ID, l.Steps[1].ID
	exec(fmt.Sprintf("INSERT INTO step_completions (user_id, step_id) VALUES (1, %d)", a))
	l = call(200, ana, "PUT", path, body("one", step(b, "b")+","+step(0, "c")+","+step(a, "a")))
	if len(l.Steps) != 3 || l.Steps[0].ID != b || l.Steps[1].Title != "c" || l.Steps[2].ID != a || !l.Steps[2].Completed {
		t.Fatalf("steps = %+v", l.Steps)
	}
	call(409, ana, "PUT", path, body("one", ""))
	other := call(201, bob, "POST", "/labs", body("two", step(0, "x")))
	call(400, ana, "PUT", path, body("one", step(other.Steps[0].ID, "stolen")))
	call(400, ana, "PUT", path, body("one", step(a, "a")+","+step(a, "a")))

	call(409, ana, "DELETE", path, "")
	call(200, root, "POST", path+"/archive", "")
	call(404, bob, "GET", path, "")
	call(403, ana, "POST", path+"/publish", "") // an admin archived it
	call(200, ana, "POST", path+"/archive", "")
	call(403, ana, "POST", path+"/publish", "")
	call(200, root, "POST", path+"/publish", "")
	call(200, ana, "POST", path+"/archive", "")
	if back := call(200, ana, "POST", path+"/publish", ""); !back.PublishedAt.Equal(*l.PublishedAt) {
		t.Fatal("the publish date changed")
	}
	call(204, bob, "DELETE", fmt.Sprintf("/labs/%d", other.ID), "")
	call(404, bob, "GET", "/labs/abc", "")
	call(200, ana, "GET", "/me/labs", "")
}
