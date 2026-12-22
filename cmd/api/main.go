// api serves the browser: REST, the terminal WebSocket and the player page.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/ursus161/shellcamp/internal/api"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
	"github.com/ursus161/shellcamp/web/player"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address; loopback only until auth lands")
	dbURL := flag.String("db", "postgres://shellcamp:shellcamp@localhost:5432/shellcamp?sslmode=disable", "postgres url")
	socket := flag.String("daemon-socket", filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "shellcamp/shellcampd.sock"), "shellcampd unix socket")
	image := flag.String("image", "alpine", "image for every session")
	syslab := flag.Bool("syslab", false, "syslab profile for every session: ptrace, mounts, namespaces, network admin")
	flag.Parse()
	// one pool for the whole api, pgx keeps a few connections open and reuses them
	pool, err := pgxpool.New(context.Background(), *dbURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	// New does not connect yet, ping so a wrong url fails at start and not on the first request
	if err := pool.Ping(context.Background()); err != nil {
		log.Fatalf("connect to postgres: %v", err)
	}
	conn, err := grpc.NewClient("unix:"+*socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	srv := api.New(pb.NewSandboxServiceClient(conn))
	srv.Image = *image
	if *syslab {
		srv.Profile = pb.Profile_PROFILE_SYSLAB
	}
	// adopt before serving: a reconcile with no sessions would destroy every sandbox
	if err := srv.Reconcile(context.Background(), true); err != nil {
		log.Fatalf("adopt daemon sessions: %v", err)
	}
	go func() {
		for range time.Tick(30 * time.Second) {
			if err := srv.Reconcile(context.Background(), false); err != nil {
				log.Printf("reconcile: %v", err)
			}
		}
	}()
	log.Printf("listening on %s, daemon %s", *addr, *socket)
	log.Fatal(http.ListenAndServe(*addr, srv.Handler(player.Index)))
}
