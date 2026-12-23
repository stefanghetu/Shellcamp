// Package testdb gives each test its own migrated database.
package testdb

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/db"
)

// New makes an empty database and drops it after the test. It needs
// TEST_DB_URL, a postgres url that may create databases (make db-up has one);
// the test is skipped without it, except in CI.
func New(t testing.TB) *gorm.DB {
	t.Helper()
	base := os.Getenv("TEST_DB_URL")
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DB_URL is not set")
		}
		t.Skip("TEST_DB_URL is not set")
	}
	admin := open(t, base)
	name := "test_" + strings.ToLower(rand.Text())
	exec(t, admin, "CREATE DATABASE "+name)
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool := open(t, u.String())
	t.Cleanup(func() { exec(t, admin, "DROP DATABASE "+name+" WITH (FORCE)") })
	_, self, _, _ := runtime.Caller(0)
	files, err := filepath.Glob(filepath.Join(filepath.Dir(self), "../../migrations/*.up.sql")) // sorted
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations: %v", err)
	}
	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, pool, string(sql))
	}
	g, err := db.Wrap(pool)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func open(t testing.TB, url string) *pgxpool.Pool {
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func exec(t testing.TB, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}
