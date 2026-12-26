package user

import (
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/ursus161/shellcamp/internal/testdb"
	"github.com/ursus161/shellcamp/internal/testhttp"
)

func TestProfile(t *testing.T) {
	const guest, ana, bob, root = 0, 1, 2, 3
	db := testdb.New(t)
	hash, _ := bcrypt.GenerateFromPassword([]byte("old password"), bcrypt.MinCost)
	if err := db.Exec(`
		INSERT INTO users (username, email, password_hash) VALUES ('ana', 'a@x', '` + string(hash) + `'), ('bob', 'b@x', '!'), ('root', 'r@x.com', '!');
		INSERT INTO categories (slug, name) VALUES ('basics', 'Basics');
		INSERT INTO images (slug, version, rootfs_path) VALUES ('alpine', '1', '/');
		INSERT INTO labs (slug, title, category_id, image_id, status, published_at) VALUES
			('one', 'One', 1, 1, 'published', now()), ('two', 'Two', 1, 1, 'published', now()), ('new', 'New', 1, 1, 'published', now());
		INSERT INTO lab_steps (lab_id, step_number, title) VALUES (1, 1, 'a'), (1, 2, 'b'), (2, 1, 'c'), (3, 1, 'd');
		INSERT INTO step_completions (user_id, step_id, completed_at) VALUES (1, 1, '2026-01-01'), (1, 3, '2026-01-02'), (2, 2, now());
		INSERT INTO refresh_tokens (user_id, token_hash, expires_at) VALUES (1, 'x', now() + interval '1 day')`).Error; err != nil {
		t.Fatal(err)
	}
	c := testhttp.New(t, root, NewHandler(NewService(db)).Register)

	var me Me
	c.Call(401, guest, "GET", "/me", "")
	c.Call(200, ana, "GET", "/me", "", &me)
	if p := me.Progress; me.Email != "a@x" || me.ID != ana || len(p) != 2 || !p[0].Completed || p[1].Done != 1 || p[1].Steps != 2 || p[1].Completed {
		t.Fatalf("me = %+v", me)
	}
	for _, b := range []string{`{"visibility": "x"}`, `{"avatar_url": "javascript:alert(1)"}`, `{"avatar_url": "http://x/a"}`, `{"role": "admin"}`} {
		c.Call(400, ana, "PATCH", "/me", b)
	}
	c.Call(200, ana, "PATCH", "/me", `{"bio": "hi", "avatar_url": "https://x/a.png", "visibility": "private"}`)
	c.Call(200, ana, "PATCH", "/me", `{"display_name": "Ana", "avatar_url": ""}`, &me)
	if me.Bio != "hi" || me.AvatarURL != nil {
		t.Fatalf("me = %+v", me)
	}

	c.Call(409, ana, "PATCH", "/me", `{"email": "R@x.com", "password": "old password"}`)
	c.Call(400, ana, "PATCH", "/me", `{"email": "nope"}`)
	c.Call(403, ana, "PATCH", "/me", `{"email": "Ana@New.com"}`)
	c.Call(200, ana, "PATCH", "/me", `{"email": "Ana@New.com", "password": "old password"}`, &me)
	c.Call(200, ana, "PATCH", "/me", `{"email": "ana@new.com"}`) // the same one
	c.Call(200, ana, "PATCH", "/me", `{"display_name": "`+strings.Repeat("ș", 60)+`"}`)
	c.Call(400, ana, "PATCH", "/me", `{"display_name": "`+strings.Repeat("ș", 61)+`"}`)
	c.Call(200, ana, "PATCH", "/me", `{"display_name": "Ana"}`)
	if me.Email != "ana@new.com" {
		t.Fatalf("email = %s", me.Email)
	}

	for who, bio := range map[int64]string{guest: "", bob: "", ana: "hi", root: "hi"} {
		var p map[string]any
		c.Call(200, who, "GET", "/users/Ana", "", &p)
		if p["bio"] != bio || p["display_name"] != "Ana" || (len(p["progress"].([]any)) == 0) != (bio == "") {
			t.Errorf("user %d sees %v", who, p)
		}
		if p["email"] != nil {
			t.Error("the email is on the profile")
		}
	}
	// ana is private: a teacher sees all of it, from the accepted request until ana leaves
	bio := func(who int64, want string) {
		t.Helper()
		var p Profile
		if c.Call(200, who, "GET", "/users/ana", "", &p); p.Bio != want {
			t.Errorf("user %d sees %+v, want bio %q", who, p, want)
		}
	}
	db.Exec(`INSERT INTO users (username, email, password_hash) VALUES ('carl', 'c@x', '!'), ('dan', 'd@x', '!')`)
	db.Exec(`INSERT INTO classrooms (owner_id, name, join_code) VALUES (2, 'B', 'B'), (4, 'C', 'C')`)
	db.Exec(`INSERT INTO classroom_members (classroom_id, user_id, role, status) VALUES
		(1, 1, 'student', 'pending'), (1, 4, 'teacher', 'accepted'), (1, 5, 'student', 'accepted')`)
	bio(bob, "")
	db.Exec("UPDATE classroom_members SET status = 'accepted' WHERE user_id = 1")
	bio(bob, "hi")
	bio(4, "hi") // the second teacher
	bio(5, "")   // a classmate
	bio(guest, "")
	db.Exec("DELETE FROM classroom_members WHERE user_id = 1")
	bio(bob, "")
	bio(4, "")
	db.Exec("DELETE FROM classrooms")
	db.Exec("UPDATE users SET banned_at = now() WHERE id = 2")
	c.Call(404, guest, "GET", "/users/bob", "")

	c.Call(403, ana, "PUT", "/me/password", `{"old": "wrong password", "new": "new password 1"}`)
	c.Call(400, ana, "PUT", "/me/password", `{"old": "old password", "new": "short"}`)
	c.Call(204, ana, "PUT", "/me/password", `{"old": "old password", "new": "new password 1"}`)
	c.Call(403, ana, "PUT", "/me/password", `{"old": "old password", "new": "new password 1"}`)
	c.Call(400, ana, "PUT", "/me/password", `{"old": "new password 1", "new": "only letters"}`)
	var tokens int64
	if db.Table("refresh_tokens").Count(&tokens); tokens != 0 {
		t.Error("the other devices are still logged in")
	}

	c.Call(409, root, "DELETE", "/me", `{"password": "x"}`)
	c.Call(403, ana, "DELETE", "/me", `{"password": "old password"}`)
	db.Exec("INSERT INTO classrooms (owner_id, name, join_code) VALUES (1, 'C', 'CODE')")
	c.Call(409, ana, "DELETE", "/me", `{"password": "new password 1"}`)
	db.Exec("DELETE FROM classrooms")
	c.Call(204, ana, "DELETE", "/me", `{"password": "new password 1"}`)
	c.Call(404, guest, "GET", "/users/ana", "")
}
