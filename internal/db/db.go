// Package db opens PostgreSQL through GORM, for the packages that use it.
package db

import (
	"errors"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Open connects and pings, so a wrong url fails at start and not on the first request.
func Open(url string) (*gorm.DB, error) {
	return open(postgres.Open(url))
}

// Wrap puts GORM on a pool that is already open, so api keeps one set of connections.
func Wrap(pool *pgxpool.Pool) (*gorm.DB, error) {
	return open(postgres.New(postgres.Config{Conn: stdlib.OpenDBFromPool(pool)}))
}

func open(d gorm.Dialector) (*gorm.DB, error) {
	return gorm.Open(d, &gorm.Config{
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
