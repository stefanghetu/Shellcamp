// api serves the browser: REST, the terminal WebSocket and the player page.
package main

import (
	"context"
	"flag"
	"log"
	"maps"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"gorm.io/gorm"

	"github.com/ursus161/shellcamp/internal/admin"
	"github.com/ursus161/shellcamp/internal/api"
	"github.com/ursus161/shellcamp/internal/auth"
	"github.com/ursus161/shellcamp/internal/classroom"
	"github.com/ursus161/shellcamp/internal/db"
	"github.com/ursus161/shellcamp/internal/lab"
	"github.com/ursus161/shellcamp/internal/landing"
	"github.com/ursus161/shellcamp/internal/policy"
	"github.com/ursus161/shellcamp/internal/session"
	"github.com/ursus161/shellcamp/internal/user"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
	"github.com/ursus161/shellcamp/web/docs"
	"github.com/ursus161/shellcamp/web/player"
	"github.com/ursus161/shellcamp/web/site"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address; put a proxy with https in front of anything but loopback")
	dbURL := flag.String("db", "postgres://shellcamp:shellcamp@localhost:5432/shellcamp?sslmode=disable", "postgres url")
	socket := flag.String("daemon-socket", filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "shellcamp/shellcampd.sock"), "shellcampd unix socket")
	hosts := flag.String("host", "localhost,127.0.0.1,::1", "names this server is reached by; other Host headers are refused")
	image := flag.String("image", "", "image for every session instead of the lab's, for development")
	syslab := flag.Bool("syslab", false, "syslab profile for every session: ptrace, mounts, namespaces, network admin")
	devUser := flag.String("dev-user", "", "for development: requests without a token are this user, needs a loopback -addr")
	flag.Parse()
	// one pool for the whole api; pgx reuses a few open connections
	pool, err := pgxpool.New(context.Background(), *dbURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	// New does not connect; Wrap pings, so a wrong url fails at start
	gdb, err := db.Wrap(pool)
	if err != nil {
		log.Fatalf("connect to postgres: %v", err)
	}
	conn, err := grpc.NewClient("unix:"+*socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	users := auth.NewHandler(auth.NewService(gdb))
	if *devUser != "" {
		if a, err := netip.ParseAddrPort(*addr); err != nil || !a.Addr().IsLoopback() {
			log.Fatal("-dev-user logs everyone in, it needs a loopback ip as -addr")
		}
		if err := pool.QueryRow(context.Background(), "SELECT id, role = 'admin' FROM users WHERE username = $1", *devUser).Scan(&users.Dev.ID, &users.Dev.Admin); err != nil {
			log.Fatalf("-dev-user %s: %v", *devUser, err)
		}
	}
	who := func(c *gin.Context) session.Actor { return session.Actor(policy.From(c)) }
	sessions := session.NewService(gdb, pb.NewSandboxServiceClient(conn))
	sessions.Image = *image
	if *syslab {
		sessions.Profile = pb.Profile_PROFILE_SYSLAB
	}
	go sessions.Run()
	handler := routes(strings.Split(*hosts, ","), gdb, users, session.NewHandler(sessions, who))
	log.Printf("listening on %s, daemon %s", *addr, *socket)
	log.Fatal(http.ListenAndServe(*addr, handler))
}

// routes puts everything the api serves together
func routes(hosts []string, gdb *gorm.DB, users *auth.Handler, sessions *session.Handler) http.Handler {
	labs := lab.NewService(gdb)
	pages := maps.Clone(player.Pages)
	maps.Copy(pages, site.Pages)
	maps.Copy(pages, docs.Pages)
	r := api.Handler(hosts, pages, users.Middleware,
		users.Register,
		sessions.Register,
		lab.NewHandler(labs).Register,
		landing.NewHandler(gdb, labs).Register,
		user.NewHandler(user.NewService(gdb)).Register,
		classroom.NewHandler(classroom.NewService(gdb)).Register,
		admin.NewHandler(admin.NewService(gdb)).Register)
	spec := docs.Spec(r.Routes())
	r.GET("/openapi.json", func(c *gin.Context) { c.JSON(http.StatusOK, spec) })
	return r
}
