// seed fills the database: the real labs always, made-up users and classes with -demo.
// Run it from the root of the repo, after the migrations.
package main

import (
	"context"
	"flag"
	"log"
	"net/url"
	"os"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/ursus161/shellcamp/internal/auth"
)

const demoPassword = "shellcamp"

func main() {
	log.SetFlags(0)
	log.SetPrefix("seed: ")
	dbURL := flag.String("db", "postgres://shellcamp:shellcamp@localhost:5432/shellcamp?sslmode=disable", "postgres url")
	demo := flag.Bool("demo", false, "also 200 users, 150 labs and 8 classrooms, for development; needs a local database")
	admin := flag.String("admin-password", "", "password for the user admin, - reads it from $ADMIN_PASSWORD")
	flag.Parse()
	if *admin == "-" {
		*admin = os.Getenv("ADMIN_PASSWORD")
	}
	if err := run(context.Background(), *dbURL, *demo, *admin); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, dbURL string, demo bool, admin string) error {
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	files := []string{"seed/seed.sql", "labs/runtime.sql"}
	if demo {
		// all these accounts have a public password
		if u, err := url.Parse(dbURL); err != nil || u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" {
			log.Fatal("-demo is only for a database on localhost")
		}
		files = append(files, "seed/demo.sql")
	}
	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if _, err := conn.PgConn().Exec(ctx, string(sql)).ReadAll(); err != nil {
			return err
		}
		log.Print(f)
	}
	if demo {
		if err := setPassword(ctx, conn, "email LIKE '%@example.com' AND password_hash = '!'", demoPassword); err != nil {
			return err
		}
		log.Printf("log in as ana_popa, password %s", demoPassword)
	}
	if admin != "" {
		return setPassword(ctx, conn, "username = 'admin'", admin)
	}
	return nil
}

func setPassword(ctx context.Context, conn *pgx.Conn, who, password string) error {
	if err := auth.CheckPassword(password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "UPDATE users SET password_hash = $1 WHERE "+who, string(hash))
	return err
}
