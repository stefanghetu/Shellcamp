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

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/apperr"
	"github.com/ursus161/shellcamp/internal/policy"
)

const (
	accessLife  = 15 * time.Minute
	refreshLife = 30 * 24 * time.Hour
	// a page closed in the middle of a refresh never gets the new cookie and sends the old one again
	reuseGrace = 10 * time.Second
)

type Service struct {
	repo repo
	key  []byte
	cost int
	// compared against when there is no such user, so both answers take the same time
	dummy []byte
}

// NewService signs access tokens with a random key. After an api restart the old ones
// are not valid anymore, but pages just refresh: the refresh tokens are in the database.
func NewService(db *gorm.DB) *Service { return newService(db, bcrypt.DefaultCost) }

func newService(db *gorm.DB, cost int) *Service {
	dummy, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), cost)
	if err != nil {
		panic(err) // only a bad cost
	}
	return &Service{repo{db}, []byte(rand.Text() + rand.Text()), cost, dummy}
}

var (
	errLogin   = apperr.New(401, "wrong email, username or password")
	errExpired = apperr.New(401, "log in again")
	errBanned  = apperr.Forbidden("this account is banned")

	usernameFormat = regexp.MustCompile(`^[a-z0-9_]{3,20}$`)
	emailFormat    = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
)

// CheckPassword has a maximum too, bcrypt only looks at 72 bytes
func CheckPassword(p string) error {
	if len(p) < 8 || len(p) > 72 {
		return apperr.BadRequest("the password must have between 8 and 72 characters")
	}
	return nil
}

// session is what the browser gets after register, login and refresh
type session struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"` // seconds
	User        User   `json:"user"`
	refresh     string // goes in the cookie, scripts never see it
}

func (s *Service) register(ctx context.Context, username, email, password string) (session, error) {
	u := User{Username: strings.ToLower(strings.TrimSpace(username)), Email: strings.ToLower(strings.TrimSpace(email))}
	if !usernameFormat.MatchString(u.Username) {
		return session{}, apperr.BadRequest("the username must have 3 to 20 letters, digits or _")
	}
	if len(u.Email) > 254 || !emailFormat.MatchString(u.Email) {
		return session{}, apperr.BadRequest("this is not an email address")
	}
	if err := CheckPassword(password); err != nil {
		return session{}, err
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
func (s *Service) login(ctx context.Context, name, password string) (session, error) {
	name = strings.ToLower(strings.TrimSpace(name))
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
