// shellcampd runs sandboxes for api over a unix socket.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"google.golang.org/grpc"

	"github.com/ursus161/shellcamp/internal/daemon"
	"github.com/ursus161/shellcamp/internal/sandbox/docker"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

func main() {
	socket := flag.String("socket", "/run/shellcamp/shellcampd.sock", "unix socket to listen on")
	driver := flag.String("driver", "docker", "sandbox driver: docker or native")
	maxSessions := flag.Int("max-sessions", 50, "sessions allowed at once")
	flag.Parse()
	if err := run(*socket, *driver, *maxSessions); err != nil {
		log.Fatal(err)
	}
}

func run(socket, driver string, maxSessions int) error {
	if driver != "docker" {
		return errors.New("driver " + driver + " not implemented yet")
	}
	d, err := docker.New()
	if err != nil {
		return err
	}
	srv := daemon.New(d, maxSessions)
	destroyAll := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return srv.DestroyAll(ctx)
	}
	if err := destroyAll(); err != nil { // leftovers of a previous run
		return err
	}

	if err := os.MkdirAll(filepath.Dir(socket), 0o750); err != nil {
		return err
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	old := syscall.Umask(0o117) // socket gets 0660
	lis, err := net.Listen("unix", socket)
	syscall.Umask(old)
	if err != nil {
		return err
	}

	gs := grpc.NewServer()
	pb.RegisterSandboxServiceServer(gs, srv)
	sig, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-sig.Done()
		log.Print("shutting down")
		time.AfterFunc(5*time.Second, gs.Stop) // attach streams never end on their own
		gs.GracefulStop()
	}()
	log.Printf("listening on %s, driver %s", socket, driver)
	if err := gs.Serve(lis); err != nil {
		return err
	}
	return destroyAll() // sandboxes would outlive their deadline timers otherwise
}
