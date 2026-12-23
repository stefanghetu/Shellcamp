// Package db opens PostgreSQL through GORM, for the packages that use it.
package db

import (
	"errors"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Open connects and pings, so a wrong url fails at start and not on the first request.
func Open(url string) (*gorm.DB, error) {
	return gorm.Open(postgres.Open(url), &gorm.Config{
		Logger: logger.New(log.New(os.Stderr, "", log.LstdFlags), logger.Config{
			SlowThreshold:             200 * time.Millisecond,
			LogLevel:                  logger.Warn,
			IgnoreRecordNotFoundError: true,
			ParameterizedQueries:      true, // emails and hashes stay out of the log
		}),
		NowFunc: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }, // what timestamptz keeps
	})
}

// Violates reports whether err broke the named UNIQUE, CHECK or foreign key constraint.
func Violates(err error, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.ConstraintName == constraint
}
