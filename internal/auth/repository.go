package auth

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type User struct {
	ID           int64      `json:"id"`
	Username     string     `json:"username"`
	Email        string     `json:"email"`
	DisplayName  string     `json:"display_name"`
	Role         string     `json:"role" gorm:"default:member"`
	PasswordHash string     `json:"-"`
	BannedAt     *time.Time `json:"-"`
}

type token struct {
	ID        int64
	UserID    int64
	TokenHash string
	ExpiresAt time.Time
	RevokedAt *time.Time
}

func (token) TableName() string { return "refresh_tokens" }

type repo struct{ db *gorm.DB }

func (r repo) user(ctx context.Context, cond string, arg any) (u User, err error) {
	err = r.db.WithContext(ctx).Where(cond, arg).Take(&u).Error
	return u, err
}

func (r repo) addUser(ctx context.Context, u *User) error {
	return r.db.WithContext(ctx).Create(u).Error
}

func (r repo) addToken(ctx context.Context, t token) error {
	db := r.db.WithContext(ctx)
	// a good moment to clean up, nobody else does it
	if err := db.Where("user_id = ? AND expires_at < now()", t.UserID).Delete(&token{}).Error; err != nil {
		return err
	}
	return db.Create(&t).Error
}

// rotate swaps the token for a new one. If it was already used before grace ago somebody
// has a copy, so all the tokens of that user go away and ok is false.
func (r repo) rotate(ctx context.Context, old string, grace time.Duration, next token) (userID int64, ok bool, err error) {
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var t token
		// the lock makes two refreshes with the same token go one after the other
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("token_hash = ? AND expires_at > now()", old).Take(&t).Error
		if err != nil {
			return err
		}
		if t.RevokedAt != nil && time.Since(*t.RevokedAt) > grace {
			return tx.Where("user_id = ?", t.UserID).Delete(&token{}).Error
		}
		if t.RevokedAt == nil {
			if err := tx.Model(&t).Update("revoked_at", time.Now()).Error; err != nil {
				return err
			}
		}
		userID, ok, next.UserID = t.UserID, true, t.UserID
		return tx.Create(&next).Error
	})
	return userID, ok, err
}

func (r repo) dropToken(ctx context.Context, hash string) error {
	return r.db.WithContext(ctx).Where("token_hash = ?", hash).Delete(&token{}).Error
}
