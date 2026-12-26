package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

const (
	accessLife  = 15 * time.Minute
	refreshLife = 7 * 24 * time.Hour
	// Cost of the password hashes, about a quarter of a second each
	Cost = 12

	// failed logins and new accounts in a limitWindow. A whole class can share one ip.
	maxLogins    = 10 // of one name from one ip
	maxIPLogins  = 100
	maxRegisters = 60

	// a page closed in the middle of a refresh never gets the new cookie and sends the old one again
	reuseGrace = 10 * time.Second
)

type Service struct {
	repo  repo
	key   []byte
	cost  int
	limit limiter
	// compared against when there is no such user, so both answers take the same time
	dummy []byte
}

// NewService signs access tokens with a random key. After an api restart the old ones
// are not valid anymore, but pages just refresh: the refresh tokens are in the database.
func NewService(db *gorm.DB) *Service { return newService(db, Cost) }

func newService(db *gorm.DB, cost int) *Service {
	dummy, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), cost)
	if err != nil {
		panic(err) // only a bad cost
	}
	return &Service{repo: repo{db}, key: []byte(rand.Text() + rand.Text()), cost: cost, dummy: dummy}
}

var (
	errLogin   = apperr.New(401, "wrong email, username or password")
	errExpired = apperr.New(401, "log in again")
	errBanned  = apperr.Forbidden("this account is banned")
	errTooMany = apperr.New(429, "too many tries, wait 10 minutes")

	usernameFormat = regexp.MustCompile(`^[a-z0-9_]{3,20}$`)
	emailFormat    = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
)

// CheckPassword has a maximum too, bcrypt only looks at 72 bytes
func CheckPassword(p string) error {
	if len(p) < 8 || len(p) > 72 {
		return apperr.BadRequest("the password must have between 8 and 72 characters")
	}
	if !strings.ContainsFunc(p, unicode.IsLetter) || !strings.ContainsFunc(p, unicode.IsDigit) {
		return apperr.BadRequest("the password needs a letter and a digit")
	}
	return nil
}

// CleanEmail is how an email is kept, or an error if it can't be one
func CleanEmail(e string) (string, error) {
	e = strings.ToLower(strings.TrimSpace(e))
	if len(e) > 254 || !emailFormat.MatchString(e) {
		return "", apperr.BadRequest("this is not an email address")
	}
	return e, nil
}

// session is what the browser gets after register, login and refresh
type session struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"` // seconds
	User        User   `json:"user"`
	refresh     string // goes in the cookie, scripts never see it
}

func (s *Service) register(ctx context.Context, ip, username, email, password string) (session, error) {
	u := User{Username: strings.ToLower(strings.TrimSpace(username))}
	if !usernameFormat.MatchString(u.Username) {
		return session{}, apperr.BadRequest("the username must have 3 to 20 letters, digits or _")
	}
	var err error
	if u.Email, err = CleanEmail(email); err != nil {
		return session{}, err
	}
	if err := CheckPassword(password); err != nil {
		return session{}, err
	}
	if !s.limit.take("register "+ip, maxRegisters) {
		return session{}, errTooMany
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cost)
	if err != nil {
		return session{}, err
	}
	u.PasswordHash = string(hash)
	switch err := s.repo.addUser(ctx, &u); {
	case apperr.Violates(err, "users_username_key"):
		return session{}, apperr.Conflict("this username is taken")
	case apperr.Violates(err, "users_email_key"):
		return session{}, apperr.Conflict("there is already an account with this email")
	case err != nil:
		return session{}, err
	}
	return s.open(ctx, u)
}

// login takes the username or the email, a username never has an @
func (s *Service) login(ctx context.Context, ip, name, password string) (session, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if len(name) > 254 {
		return session{}, errLogin // no username or email is this long
	}
	// counted before the password is checked, or many at once would all get through
	byIP, byName := "login "+ip, "login "+ip+" "+name
	if !s.limit.take(byIP, maxIPLogins) || !s.limit.take(byName, maxLogins) {
		return session{}, errTooMany
	}
	cond := "username = ?"
	if strings.Contains(name, "@") {
		cond = "email = ?"
	}
	u, err := s.repo.user(ctx, cond, name)
	hash := []byte(u.PasswordHash)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		hash = s.dummy
	} else if err != nil {
		return session{}, err
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || u.ID == 0 {
		return session{}, errLogin
	}
	s.limit.giveBack(byIP)
	s.limit.giveBack(byName)
	if u.BannedAt != nil {
		return session{}, errBanned
	}
	return s.open(ctx, u)
}

func (s *Service) open(ctx context.Context, u User) (session, error) {
	refresh := rand.Text()
	if err := s.repo.addToken(ctx, token{UserID: u.ID, TokenHash: hashToken(refresh), ExpiresAt: time.Now().Add(refreshLife)}); err != nil {
		return session{}, err
	}
	return s.answer(u, refresh)
}

func (s *Service) refresh(ctx context.Context, old string) (session, error) {
	refresh := rand.Text()
	id, ok, err := s.repo.rotate(ctx, hashToken(old), reuseGrace, token{TokenHash: hashToken(refresh), ExpiresAt: time.Now().Add(refreshLife)})
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && !ok {
		return session{}, errExpired
	}
	if err != nil {
		return session{}, err
	}
	u, err := s.repo.user(ctx, "id = ?", id)
	if err != nil {
		return session{}, err
	}
	if u.BannedAt != nil {
		return session{}, errBanned
	}
	return s.answer(u, refresh)
}

func (s *Service) answer(u User, refresh string) (session, error) {
	access, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   strconv.FormatInt(u.ID, 10),
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(accessLife)),
	}).SignedString(s.key)
	return session{access, int(accessLife.Seconds()), u, refresh}, err
}

// actor reads the access token. The role and the ban come from the database, so
// they apply right away and not when the token expires.
func (s *Service) actor(ctx context.Context, access string) (policy.Actor, error) {
	var claims jwt.RegisteredClaims
	_, err := jwt.ParseWithClaims(access, &claims, func(*jwt.Token) (any, error) { return s.key, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil {
		return policy.Actor{}, errExpired
	}
	id, _ := strconv.ParseInt(claims.Subject, 10, 64)
	u, err := s.repo.user(ctx, "id = ?", id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return policy.Actor{}, errExpired
	}
	if err == nil && u.BannedAt != nil {
		err = errBanned
	}
	if err != nil {
		return policy.Actor{}, err
	}
	return policy.Actor{ID: u.ID, Admin: u.Role == "admin"}, nil
}

// the tokens are random and long, a fast hash is enough
func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}
