package classroom

import (
	"fmt"
	"testing"

	"github.com/ursus161/shellcamp/internal/testdb"
	"github.com/ursus161/shellcamp/internal/testhttp"
)

func TestClassroom(t *testing.T) {
	const tess, carl, ann, bob, root = 1, 2, 3, 4, 5
	db := testdb.New(t)
	if err := db.Exec(`
		INSERT INTO users (username, email, password_hash) VALUES
			('tess', 't@x', '!'), ('carl', 'c@x', '!'), ('ann', 'a@x', '!'), ('bob', 'b@x', '!'), ('root', 'r@x', '!');
		INSERT INTO categories (slug, name) VALUES ('basics', 'Basics');
		INSERT INTO images (slug, version, rootfs_path) VALUES ('alpine', '1', '/');
		INSERT INTO labs (slug, title, category_id, image_id, status, published_at) VALUES
			('one', 'One', 1, 1, 'published', now()), ('two', 'Two', 1, 1, 'draft', NULL);
		INSERT INTO lab_steps (lab_id, step_number, title) VALUES (1, 1, 'a'), (1, 2, 'b');
		INSERT INTO step_completions (user_id, step_id) VALUES (3, 1), (3, 2), (4, 1)`).Error; err != nil {
		t.Fatal(err)
	}
	c := testhttp.New(t, root, NewHandler(NewService(db)).Register)
	member := func(id int) string { return fmt.Sprintf("/classrooms/1/members/%d", id) }

	c.Call(401, 0, "POST", "/classrooms", `{"name": "OS", "join_mode": "open"}`)
	c.Call(400, tess, "POST", "/classrooms", `{"name": " ", "join_mode": "open"}`)
	var room Classroom
	c.Call(201, tess, "POST", "/classrooms", `{"name": "OS", "join_mode": "open"}`, &room)
	if room.Role != "owner" || len(room.JoinCode) != 8 {
		t.Fatalf("room = %+v", room)
	}
	join := fmt.Sprintf(`{"code": %q}`, room.JoinCode)

	// open: in with the code, and only students' view after
	c.Call(404, ann, "GET", "/classrooms/1", "")
	c.Call(404, ann, "POST", "/classrooms/join", `{"code": "NOPE"}`)
	var seen Classroom
	c.Call(200, ann, "POST", "/classrooms/join", join, &seen)
	if seen.Role != "student" || seen.JoinCode != "" || seen.Members != nil {
		t.Fatalf("ann sees %+v", seen)
	}
	c.Call(200, carl, "POST", "/classrooms/join", join)
	c.Call(204, tess, "PATCH", member(carl), `{"role": "teacher"}`)
	c.Call(400, tess, "PATCH", member(carl), `{"role": "owner"}`)
	c.Call(400, tess, "PATCH", member(carl), `{}`)
	c.Call(403, carl, "PATCH", member(ann), `{"role": "teacher"}`)

	// request: wait for a teacher
	c.Call(403, carl, "PUT", "/classrooms/1", `{"name": "OS", "join_mode": "request"}`)
	c.Call(200, tess, "PUT", "/classrooms/1", `{"name": "OS 2", "join_mode": "request"}`)
	c.Call(200, bob, "POST", "/classrooms/join", join, &seen)
	if seen.Role != "pending" || seen.Labs != nil {
		t.Fatalf("bob sees %+v", seen)
	}
	c.Call(403, bob, "PATCH", member(bob), `{"accept": true}`)
	c.Call(403, ann, "PATCH", member(bob), `{"accept": true}`)
	c.Call(404, carl, "PATCH", member(99), `{"accept": true}`)

	c.Call(403, ann, "PUT", "/classrooms/1/labs/1", `{}`)
	c.Call(404, carl, "PUT", "/classrooms/1/labs/2", `{}`) // a draft
	db.Exec("UPDATE labs SET visibility = 'private' WHERE id = 1")
	c.Call(404, carl, "PUT", "/classrooms/1/labs/1", `{}`) // private and not his
	db.Exec("UPDATE labs SET author_id = 2 WHERE id = 1")
	c.Call(204, carl, "PUT", "/classrooms/1/labs/1", `{}`)
	c.Call(204, carl, "PUT", "/classrooms/1/labs/1", `{"due_at": "2130-01-01T00:00:00Z"}`)
	c.Call(400, carl, "PUT", "/classrooms/1/labs/1", `{"due_at": "2001-01-01T00:00:00Z"}`)

	var scores struct{ Items []Score }
	c.Call(403, ann, "GET", "/classrooms/1/scores", "")
	c.Call(200, carl, "GET", "/classrooms/1/scores", "", &scores)
	if len(scores.Items) != 1 || scores.Items[0].Done != 2 { // bob waits
		t.Fatalf("scores = %+v", scores)
	}
	c.Call(204, carl, "PATCH", member(bob), `{"accept": true}`)
	c.Call(200, tess, "GET", "/classrooms/1/scores", "", &scores)
	c.Call(200, bob, "GET", "/classrooms/1", "", &seen)
	if l := seen.Labs; len(scores.Items) != 2 || len(l) != 1 || l[0].Done != 1 || l[0].Steps != 2 || l[0].FinishedN != 1 || l[0].DueAt == nil {
		t.Fatalf("scores = %+v, labs = %+v", scores, seen.Labs)
	}

	c.Call(403, ann, "DELETE", member(bob), "")
	c.Call(204, ann, "DELETE", member(ann), "") // leaves
	c.Call(404, ann, "GET", "/classrooms/1", "")
	c.Call(204, carl, "DELETE", member(bob), "")
	c.Call(200, tess, "GET", "/classrooms/1", "", &room)
	if len(room.Members) != 1 || room.Name != "OS 2" {
		t.Fatalf("room = %+v", room)
	}

	c.Call(200, carl, "POST", "/classrooms/1/code", "")
	c.Call(404, bob, "POST", "/classrooms/join", join) // the old code
	c.Call(204, carl, "DELETE", "/classrooms/1/labs/1", "")
	c.Call(403, carl, "DELETE", "/classrooms/1", "")
	c.Call(200, root, "GET", "/classrooms/1", "")
	c.Call(204, tess, "DELETE", "/classrooms/1", "")
	c.Call(404, tess, "GET", "/classrooms/1", "")
}
