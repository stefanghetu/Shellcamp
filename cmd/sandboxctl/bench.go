package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

// bench measures start, check and teardown latency against a running daemon.
// It goes through the public API only, so it works with any driver.
func bench(ctx context.Context, c pb.SandboxServiceClient, n, cycles, nChecks int, image string) error {
	prefix := fmt.Sprintf("bench-%d-", os.Getpid())
	var mu sync.Mutex
	var created, prompt []time.Duration
	var live []string
	var errs []error
	var wg sync.WaitGroup
	t0 := time.Now()
	for i := range n {
		wg.Go(func() {
			cr, pr, err := start(ctx, c, fmt.Sprint(prefix, i), image)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			created, prompt = append(created, cr), append(prompt, pr)
			live = append(live, fmt.Sprint(prefix, i))
		})
	}
	wg.Wait()
	fmt.Printf("%d concurrent starts in %v; Create is serialized in the daemon, so create RPC grows linearly with the queue\n",
		n, time.Since(t0).Round(time.Millisecond))
	fmt.Printf("%-22s %5s %9s %9s %9s %9s %6s\n", "", "n", "p50", "p95", "p99", "max", "errors")
	row("create RPC", created, 0)
	row("create-to-prompt", prompt, len(errs))

	if nChecks > 0 && len(live) > 0 {
		var lat []time.Duration
		failed := 0
		req := &pb.CheckRequest{Checks: []*pb.Check{{Kind: &pb.Check_FileExists{FileExists: &pb.FileExists{Path: "/etc/passwd"}}}}}
		for i := range nChecks {
			req.SessionId = live[i%len(live)] // all sessions stay up, as on a busy host
			t := time.Now()
			res, err := c.Check(ctx, req)
			if err != nil || !res.Results[0].Passed {
				failed++
				continue
			}
			lat = append(lat, time.Since(t))
		}
		row("check file_exists", lat, failed)
	}

	var destroyed []time.Duration
	failed := 0
	for i := range n {
		t := time.Now()
		if _, err := c.Destroy(ctx, &pb.DestroyRequest{SessionId: fmt.Sprint(prefix, i)}); err != nil {
			failed++
			continue
		}
		destroyed = append(destroyed, time.Since(t))
	}
	row("destroy", destroyed, failed)
	for _, err := range errs[:min(len(errs), 3)] {
		fmt.Println("  start error:", err)
	}

	if cycles > 0 {
		var toPrompt, total []time.Duration
		failed := 0
		for i := range cycles {
			id := fmt.Sprint(prefix, "c", i)
			t := time.Now()
			_, pr, err := start(ctx, c, id, image)
			if _, derr := c.Destroy(ctx, &pb.DestroyRequest{SessionId: id}); err == nil {
				err = derr
			}
			if err != nil {
				failed++
				continue
			}
			toPrompt, total = append(toPrompt, pr), append(total, time.Since(t))
		}
		fmt.Printf("%d sequential create/attach/destroy cycles\n", cycles)
		row("cycle create-to-prompt", toPrompt, 0)
		row("cycle total", total, failed)
	}

	ls, err := c.List(ctx, &pb.ListRequest{})
	if err != nil {
		return err
	}
	left := slices.DeleteFunc(ls.SessionIds, func(id string) bool { return !strings.HasPrefix(id, prefix) })
	fmt.Printf("sessions left by this run: %d %v\n", len(left), left)
	fmt.Println("host side (native): findmnt -l | grep -c shellcamp; ls /sys/fs/cgroup/shellcamp-sandboxes; pgrep -c shellcamp-init")
	fmt.Println("host side (docker): docker ps -aq --filter label=shellcamp.session | wc -l")
	return nil
}

// start creates a session and returns how long Create took and how long until
// the first output byte (the prompt), both measured from the Create call.
func start(ctx context.Context, c pb.SandboxServiceClient, id, image string) (created, prompt time.Duration, err error) {
	t := time.Now()
	_, err = c.Create(ctx, &pb.CreateRequest{
		SessionId: id,
		Image:     image,
		Limits:    &pb.Limits{MemoryMb: 64, CpuMillis: 250, Pids: 64},
		Deadline:  timestamppb.New(time.Now().Add(10 * time.Minute)), // the daemon reaps it if bench dies
	})
	if err != nil {
		return 0, 0, err
	}
	created = time.Since(t)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := c.Attach(ctx)
	if err != nil {
		return 0, 0, err
	}
	start := &pb.AttachStart{SessionId: id, Mode: pb.AttachMode_ATTACH_MODE_RO, Cols: 80, Rows: 24}
	if err := st.Send(&pb.AttachRequest{Msg: &pb.AttachRequest_Start{Start: start}}); err != nil {
		return 0, 0, err
	}
	for {
		m, err := st.Recv()
		if err != nil {
			return 0, 0, err
		}
		if len(m.GetData()) > 0 {
			return created, time.Since(t), nil
		}
		if end := m.GetEnd(); end != nil {
			return 0, 0, fmt.Errorf("%s ended before a prompt: %v", id, end.Reason)
		}
	}
}

func row(name string, d []time.Duration, errs int) {
	slices.Sort(d)
	ms := func(p float64) string { return fmt.Sprintf("%.1fms", float64(percentile(d, p))/1e6) }
	fmt.Printf("%-22s %5d %9s %9s %9s %9s %6d\n", name, len(d), ms(50), ms(95), ms(99), ms(100), errs)
}

// percentile is nearest-rank over sorted d; 0 for no samples.
func percentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	i := int(math.Ceil(p/100*float64(len(d)))) - 1
	return d[max(0, min(i, len(d)-1))]
}
