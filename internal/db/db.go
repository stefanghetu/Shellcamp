// Package db is GORM on PostgreSQL, for the packages that use it.
package db

import (
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Wrap puts GORM on a pool, so api keeps one set of connections. It pings.
func Wrap(pool *pgxpool.Pool) (*gorm.DB, error) {
	return gorm.Open(postgres.New(postgres.Config{Conn: stdlib.OpenDBFromPool(pool)}), &gorm.Config{
		Logger: logger.New(log.New(os.Stderr, "", log.LstdFlags), logger.Config{
			SlowThreshold:             200 * time.Millisecond,
			LogLevel:                  logger.Warn,
			IgnoreRecordNotFoundError: true,
			ParameterizedQueries:      true, // emails and hashes stay out of the log
		}),
		NowFunc: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }, // what timestamptz keeps
	})
}
