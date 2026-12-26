package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/policy"
	"github.com/ursus161/shellcamp/internal/testdb"
)

type world struct {
	*testing.T
	db *gorm.DB
	s  *Service
	r  *gin.Engine
}

func setup(t *testing.T) world {
	db := testdb.New(t)
	s := newService(db, bcrypt.MinCost)
	h := NewHandler(s)
	r := gin.New()
	g := r.Group("", h.Middleware)
	h.Register(g)
	g.GET("/member", policy.Member, func(c *gin.Context) { c.JSON(200, policy.From(c)) })
	g.GET("/admin", policy.Admin, func(c *gin.Context) { c.Status(200) })
	return world{t, db, s, r}
}

type reply struct {
	AccessToken string `json:"access_token"`
	User        User
	cookie      string
}

func (w world) call(code int, method, path, body, access, cookieValue string) (out reply) {
	w.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if access != "" {
		req.Header.Set("Authorization", "Bearer "+access)
	}
	if cookieValue != "" {
		req.AddCookie(&http.Cookie{Name: cookie, Value: cookieValue})
	}
	res := httptest.NewRecorder()
	w.r.ServeHTTP(res, req)
	if res.Code != code {
		w.Fatalf("%s %s %s: %d %s, want %d", method, path, body, res.Code, res.Body, code)
	}
	json.Unmarshal(res.Body.Bytes(), &out)
	for _, c := range res.Result().Cookies() {
		if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
			w.Errorf("cookie = %v", c)
		}
		out.cookie = c.Value
	}
	return out
}

const ana = `{"username": "Ana", "email": "Ana@Example.com", "password": "correct horse 1"}`

func TestLogin(t *testing.T) {
	w := setup(t)
	if u := w.call(201, "POST", "/auth/register", ana, "", "").User; u.Username != "ana" || u.Email != "ana@example.com" || u.Role != "member" {
		t.Fatalf("user = %+v", u)
	}
	for body, code := range map[string]int{
		ana: 409,
		`{"username": "ana2", "email": "ANA@example.com", "password": "correct horse 1"}`:               409,
		`{"username": "a b", "email": "b@example.com", "password": "correct horse 1"}`:                  400,
		`{"username": "bob", "email": "bob", "password": "correct horse 1"}`:                            400,
		`{"username": "bob", "email": "b@example.com", "password": "only letters"}`:                     400,
		`{"username": "bob", "email": "b@example.com", "password": "short"}`:                            400,
		`{"username": "bob", "email": "b@example.com", "password": "correct horse 1", "role": "admin"}`: 400,
		`{"username": "bob", "email": "b@example.com", "password": "` + strings.Repeat("x1", 37) + `"}`: 400,
		``:   400,
		`[]`: 400,
	} {
		w.call(code, "POST", "/auth/register", body, "", "")
	}
	w.call(200, "POST", "/auth/login", `{"login": "ANA", "password": "correct horse 1"}`, "", "")
	w.call(200, "POST", "/auth/login", `{"login": "ana@example.COM", "password": "correct horse 1"}`, "", "")
	w.call(401, "POST", "/auth/login", `{"login": "ana", "password": "wrong horse"}`, "", "")
	w.call(401, "POST", "/auth/login", `{"login": "nobody", "password": "correct horse 1"}`, "", "")
	// the admin of the seed has no password
	w.db.Exec("INSERT INTO users (username, email, password_hash) VALUES ('seeded', 's@x', '!')")
	w.call(401, "POST", "/auth/login", `{"login": "seeded", "password": "!"}`, "", "")
}

func TestLimit(t *testing.T) {
	w := setup(t)
	w.call(201, "POST", "/auth/register", ana, "", "")
	good := `{"login": "ana", "password": "correct horse 1"}`
	for range maxLogins + 5 {
		w.call(200, "POST", "/auth/login", good, "", "") // these don't count
	}
	for range maxLogins {
		w.call(401, "POST", "/auth/login", `{"login": "ana", "password": "guess"}`, "", "")
	}
	w.call(429, "POST", "/auth/login", good, "", "")
	w.call(401, "POST", "/auth/login", `{"login": "bob", "password": "guess"}`, "", "")
	w.s.limit.since = time.Now().Add(-2 * limitWindow)
	w.call(200, "POST", "/auth/login", good, "", "")
}

func TestAccess(t *testing.T) {
	w := setup(t)
	a := w.call(201, "POST", "/auth/register", ana, "", "")
	w.call(401, "GET", "/member", "", "", "")
	w.call(401, "GET", "/admin", "", "", "")
	w.call(401, "GET", "/member", "", "garbage", "")
	w.call(200, "GET", "/member", "", a.AccessToken, "")
	w.call(403, "GET", "/admin", "", a.AccessToken, "")
	forged, _ := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.RegisteredClaims{Subject: "1"}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	w.call(401, "GET", "/member", "", forged, "")
	forever, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{Subject: "1"}).SignedString(w.s.key)
	w.call(401, "GET", "/member", "", forever, "")

	// both count from the next request
	w.db.Exec("UPDATE users SET role = 'admin'")
	w.call(200, "GET", "/admin", "", a.AccessToken, "")
	w.db.Exec("UPDATE users SET banned_at = now()")
	w.call(403, "GET", "/member", "", a.AccessToken, "")
	w.call(403, "POST", "/auth/refresh", "", "", a.cookie)
	w.call(403, "POST", "/auth/login", `{"login": "ana", "password": "correct horse 1"}`, "", "")
}

func TestRefresh(t *testing.T) {
	w := setup(t)
	first := w.call(201, "POST", "/auth/register", ana, "", "").cookie
	second := w.call(200, "POST", "/auth/refresh", "", "", first)
	w.call(200, "GET", "/member", "", second.AccessToken, "")
	if second.cookie == first {
		t.Fatal("the token was not rotated")
	}
	w.call(200, "POST", "/auth/refresh", "", "", first) // a retry right after is fine

	// later it means somebody stole it: everyone logs in again
	w.db.Exec("UPDATE refresh_tokens SET revoked_at = now() - interval '1 minute' WHERE revoked_at IS NOT NULL")
	w.call(401, "POST", "/auth/refresh", "", "", first)
	w.call(401, "POST", "/auth/refresh", "", "", second.cookie)

	c := w.call(200, "POST", "/auth/login", `{"login": "ana", "password": "correct horse 1"}`, "", "").cookie
	w.call(204, "POST", "/auth/logout", "", "", c)
	w.call(401, "POST", "/auth/refresh", "", "", c)
	w.call(401, "POST", "/auth/refresh", "", "", "")

	c = w.call(200, "POST", "/auth/login", `{"login": "ana", "password": "correct horse 1"}`, "", "").cookie
	w.db.Exec("UPDATE refresh_tokens SET expires_at = now()")
	w.call(401, "POST", "/auth/refresh", "", "", c)
}
