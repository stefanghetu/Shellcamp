// api serves the browser: REST, the terminal WebSocket and the player page.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/ursus161/shellcamp/internal/api"
	"github.com/ursus161/shellcamp/internal/db"
	"github.com/ursus161/shellcamp/internal/session"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
	"github.com/ursus161/shellcamp/web/player"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address; loopback only until auth lands")
	dbURL := flag.String("db", "postgres://shellcamp:shellcamp@localhost:5432/shellcamp?sslmode=disable", "postgres url")
	socket := flag.String("daemon-socket", filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "shellcamp/shellcampd.sock"), "shellcampd unix socket")
	hosts := flag.String("host", "localhost,127.0.0.1,::1", "names this server is reached by; other Host headers are refused")
	image := flag.String("image", "", "image for every session instead of the lab's, for development")
	syslab := flag.Bool("syslab", false, "syslab profile for every session: ptrace, mounts, namespaces, network admin")
	devUser := flag.String("dev-user", "", "until auth lands: every request is this user, needs a loopback -addr; without it the session routes answer 401")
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
	// shortcut: everyone is -dev-user, or nobody without it; read the actor from the auth middleware in who once it lands.
	var dev session.Actor
	if *devUser != "" {
		if a, err := netip.ParseAddrPort(*addr); err != nil || !a.Addr().IsLoopback() {
			log.Fatal("-dev-user logs everyone in, it needs a loopback ip as -addr")
		}
		if err := pool.QueryRow(context.Background(), "SELECT id, role = 'admin' FROM users WHERE username = $1", *devUser).Scan(&dev.ID, &dev.Admin); err != nil {
			log.Fatalf("-dev-user %s: %v", *devUser, err)
		}
	}
	who := func(*gin.Context) session.Actor { return dev }
	gdb, err := db.Wrap(pool)
	if err != nil {
		log.Fatal(err)
	}
	sessions := session.NewService(gdb, pb.NewSandboxServiceClient(conn))
	sessions.Image = *image
	if *syslab {
		sessions.Profile = pb.Profile_PROFILE_SYSLAB
	}
	go sessions.Run()
	handler := api.Handler(strings.Split(*hosts, ","), player.Index, session.NewHandler(sessions, who).Register)
	log.Printf("listening on %s, daemon %s", *addr, *socket)
	log.Fatal(http.ListenAndServe(*addr, handler))
}
