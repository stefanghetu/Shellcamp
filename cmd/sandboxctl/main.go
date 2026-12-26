// sandboxctl drives shellcampd by hand, for development.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

const usage = `usage: sandboxctl [-socket path] <command>
  create <id> [-image alpine] [-mem 256] [-cpu 1000] [-pids 256] [-ttl 1h] [-syslab]
  attach <id> [-ro]      Ctrl-] detaches
  check <id> '<json>'   e.g. '{"checks":[{"portListening":{"port":80}}]}'
  stats <id>
  ls
  rm <id>
  bench [-n 30] [-cycles 0]
  image build [-force] [-db url] <dir>...   e.g. images/ubuntu-base, as root and with docker
  image verify [slug:version]...            all of them without a name`

const detachKey = 0x1d // Ctrl-]

func main() {
	socket := flag.String("socket", "/run/shellcamp/shellcampd.sock", "shellcampd unix socket")
	flag.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	flag.Parse()
	log.SetFlags(0)
	log.SetPrefix("sandboxctl: ")
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if flag.Arg(0) == "image" {
		if err := images(flag.Args()[1:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	conn, err := grpc.NewClient("unix:"+*socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	if err := run(pb.NewSandboxServiceClient(conn), flag.Arg(0), flag.Args()[1:]); err != nil {
		log.Fatal(err)
	}
}

// show prints a response, or passes the error on.
func show[T proto.Message](m T, err error) error {
	if err == nil {
		fmt.Println(protojson.Format(m))
	}
	return err
}

func run(c pb.SandboxServiceClient, cmd string, args []string) error {
	ctx := context.Background()
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	if cmd == "ls" {
		return show(c.List(ctx, &pb.ListRequest{}))
	}
	if cmd == "bench" {
		n := fs.Int("n", 30, "concurrent starts")
		cycles := fs.Int("cycles", 0, "sequential create/attach/destroy cycles")
		fs.Parse(args)
		return bench(ctx, c, *n, *cycles)
	}
	image := fs.String("image", "alpine", "create: image")
	mem := fs.Uint("mem", 256, "create: memory in MB")
	cpu := fs.Uint("cpu", 1000, "create: CPU millis, 1000 = one CPU")
	pids := fs.Uint("pids", 256, "create: max processes")
	ttl := fs.Duration("ttl", time.Hour, "create: time until the daemon destroys it")
	syslab := fs.Bool("syslab", false, "create: allow unshare, mount and ptrace")
	ro := fs.Bool("ro", false, "attach: watch only")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New(cmd + ": missing session id\n" + usage)
	}
	id := args[0]
	fs.Parse(args[1:])

	switch cmd {
	case "create":
		req := &pb.CreateRequest{
			SessionId: id,
			Image:     *image,
			Limits:    &pb.Limits{MemoryMb: uint32(*mem), CpuMillis: uint32(*cpu), Pids: uint32(*pids)},
			Deadline:  timestamppb.New(time.Now().Add(*ttl)),
		}
		if *syslab {
			req.Profile = pb.Profile_PROFILE_SYSLAB
		}
		return show(c.Create(ctx, req))
	case "attach":
		return attach(ctx, c, id, *ro)
	case "check":
		req := &pb.CheckRequest{}
		if err := protojson.Unmarshal([]byte(fs.Arg(0)), req); err != nil {
			return err
		}
		req.SessionId = id
		return show(c.Check(ctx, req))
	case "rm":
		return show(c.Destroy(ctx, &pb.DestroyRequest{SessionId: id}))
	case "stats":
		st, err := c.Stats(ctx, &pb.StatsRequest{SessionId: id})
		for err == nil {
			var m *pb.StatsResponse
			if m, err = st.Recv(); err == nil {
				show(m, nil)
			}
		}
		if err == io.EOF {
			return nil
		}
		return err
	}
	return errors.New("unknown command " + cmd + "\n" + usage)
}

func attach(ctx context.Context, c pb.SandboxServiceClient, id string, ro bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := c.Attach(ctx)
	if err != nil {
		return err
	}
	var sendMu sync.Mutex // a gRPC stream allows one sender at a time
	send := func(m *pb.AttachRequest) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return st.Send(m)
	}

	fd := int(os.Stdin.Fd())
	tty := term.IsTerminal(fd)
	start := &pb.AttachStart{SessionId: id, Mode: pb.AttachMode_ATTACH_MODE_RW}
	if ro {
		start.Mode = pb.AttachMode_ATTACH_MODE_RO
	}
	if tty {
		if w, h, err := term.GetSize(fd); err == nil {
			start.Cols, start.Rows = uint32(w), uint32(h)
		}
		old, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}
		defer term.Restore(fd, old)

		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		defer signal.Stop(winch)
		go func() {
			for range winch {
				if w, h, err := term.GetSize(fd); err == nil {
					send(&pb.AttachRequest{Msg: &pb.AttachRequest_Resize{Resize: &pb.Resize{Cols: uint32(w), Rows: uint32(h)}}})
				}
			}
		}()
	}
	if err := send(&pb.AttachRequest{Msg: &pb.AttachRequest_Start{Start: start}}); err != nil {
		return err
	}

	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			p := buf[:n]
			if i := bytes.IndexByte(p, detachKey); tty && i >= 0 {
				send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: p[:i]}})
				cancel()
				return
			}
			if n > 0 && send(&pb.AttachRequest{Msg: &pb.AttachRequest_Data{Data: p}}) != nil {
				return
			}
			if err != nil {
				sendMu.Lock()
				st.CloseSend() // piped stdin ran out, keep reading output until end
				sendMu.Unlock()
				return
			}
		}
	}()

	for {
		m, err := st.Recv()
		if err != nil {
			if ctx.Err() != nil {
				fmt.Fprint(os.Stderr, "\r\ndetached\r\n")
				return nil
			}
			return err
		}
		if end := m.GetEnd(); end != nil {
			fmt.Fprintf(os.Stderr, "\r\n%s\r\n", protojson.Format(end)) // \r: the tty may be raw
			return nil
		}
		os.Stdout.Write(m.GetData())
	}
}
