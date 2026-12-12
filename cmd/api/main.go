// api serves the browser: REST, the terminal WebSocket and the player page.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/ursus161/shellcamp/internal/api"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
	"github.com/ursus161/shellcamp/web/player"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address; loopback only until auth lands")
	socket := flag.String("daemon-socket", filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "shellcamp/shellcampd.sock"), "shellcampd unix socket")
	flag.Parse()
	conn, err := grpc.NewClient("unix:"+*socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	srv := api.New(pb.NewSandboxServiceClient(conn))
	// before serving and reconciling: a reconcile with no sessions would destroy every sandbox
	if err := srv.Adopt(context.Background()); err != nil {
		log.Fatalf("adopt daemon sessions: %v", err)
	}
	go srv.Reconcile(context.Background())
	log.Printf("listening on %s, daemon %s", *addr, *socket)
	log.Fatal(http.ListenAndServe(*addr, srv.Handler(player.Index)))
}
