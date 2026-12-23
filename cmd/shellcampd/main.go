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
	"github.com/ursus161/shellcamp/internal/sandbox"
	"github.com/ursus161/shellcamp/internal/sandbox/docker"
	"github.com/ursus161/shellcamp/internal/sandbox/native"
	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

func main() {
	socket := flag.String("socket", "/run/shellcamp/shellcampd.sock", "unix socket to listen on")
	driver := flag.String("driver", "docker", "sandbox driver: docker or native")
	maxSessions := flag.Int("max-sessions", 50, "sessions allowed at once")
	maxStarting := flag.Int("max-starting", 8, "sandbox starts allowed in flight at once")
	images := flag.String("images", "/var/lib/shellcamp/images", "native: one unpacked rootfs per subdirectory")
	cgroup := flag.String("cgroup", "/sys/fs/cgroup", "native: cgroup v2 directory for the sandboxes, the unit's own under systemd")
	// shortcut: one network for every sandbox, choose it per lab once labs carry it.
	network := flag.String("docker-network", "none", `docker: "none" or "bridge" (internet through NAT; also reaches the host and LAN)`)
	flag.Parse()
	if err := run(*socket, *driver, *images, *cgroup, *network, *maxSessions, *maxStarting); err != nil {
		log.Fatal(err)
	}
}

func run(socket, driver, images, cgroup, network string, maxSessions, maxStarting int) error {
	d, err := newDriver(driver, images, cgroup, network)
	if err != nil {
		return err
	}
	srv := daemon.New(d, maxSessions, maxStarting)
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
	srv.Close()         // a create still in the driver would make a sandbox DestroyAll misses
	return destroyAll() // sandboxes would outlive their deadline timers otherwise
}

func newDriver(driver, images, cgroup, network string) (sandbox.Driver, error) {
	switch driver {
	case "docker":
		return docker.New(network)
	case "native":
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		// not under the socket dir: sandboxes must traverse the state dir, never the socket's
		return native.New(images, "/run/shellcamp-sandboxes", filepath.Join(filepath.Dir(exe), "shellcamp-init"), cgroup)
	}
	return nil, errors.New("unknown driver " + driver)
}
