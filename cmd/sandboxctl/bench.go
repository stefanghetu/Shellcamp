package main

import (
	"cmp"
	"context"
	"errors"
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

// bench measures start, check and teardown latency through the public API, so it works with any driver.
func bench(ctx context.Context, c pb.SandboxServiceClient, n, cycles int) error {
	prefix := fmt.Sprintf("bench-%d-", os.Getpid())
	var mu sync.Mutex
	var created, prompt []time.Duration
	var live []string
	var errs []error
	var wg sync.WaitGroup
	t0 := time.Now()
	for i := range n {
		wg.Go(func() {
			id := fmt.Sprint(prefix, i)
			cr, pr, err := start(ctx, c, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			created, prompt, live = append(created, cr), append(prompt, pr), append(live, id)
		})
	}
	wg.Wait()
	fmt.Printf("%d concurrent starts in %v\n", n, time.Since(t0).Round(time.Millisecond))
	fmt.Printf("%-22s %5s %9s %9s %9s %9s %6s\n", "", "n", "p50", "p95", "p99", "max", "errors")
	row("create RPC", created, 0)
	row("create-to-prompt", prompt, len(errs))
	for _, err := range errs[:min(len(errs), 3)] {
		fmt.Println("  start error:", err)
	}

	if len(live) > 0 {
		req := &pb.CheckRequest{Checks: []*pb.Check{{Kind: &pb.Check_FileExists{FileExists: &pb.FileExists{Path: "/etc/passwd"}}}}}
		timed("check file_exists", 200, func(i int) error {
			req.SessionId = live[i%len(live)] // all sessions stay up, as on a busy host
			res, err := c.Check(ctx, req)
			if err == nil && !res.Results[0].Passed {
				err = errors.New("check failed")
			}
			return err
		})
	}
	timed("destroy", n, func(i int) error {
		_, err := c.Destroy(ctx, &pb.DestroyRequest{SessionId: fmt.Sprint(prefix, i)})
		return err
	})

	if cycles > 0 {
		var toPrompt []time.Duration
		timed("cycle total", cycles, func(i int) error {
			id := fmt.Sprint(prefix, "c", i)
			_, pr, err := start(ctx, c, id)
			_, derr := c.Destroy(ctx, &pb.DestroyRequest{SessionId: id})
			if err = cmp.Or(err, derr); err == nil {
				toPrompt = append(toPrompt, pr)
			}
			return err
		})
		row("cycle create-to-prompt", toPrompt, 0)
	}

	ls, err := c.List(ctx, &pb.ListRequest{})
	if err != nil {
		return err
	}
	left := slices.DeleteFunc(ls.SessionIds, func(id string) bool { return !strings.HasPrefix(id, prefix) })
	fmt.Printf("sessions left by this run: %d %v\n", len(left), left)
	return nil
}

// start creates a session and returns how long Create took and how long until
// the first output byte (the prompt), both measured from the Create call.
func start(ctx context.Context, c pb.SandboxServiceClient, id string) (created, prompt time.Duration, err error) {
	t := time.Now()
	_, err = c.Create(ctx, &pb.CreateRequest{
		SessionId: id,
		Image:     "alpine",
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

// timed runs f k times, one after another, and prints the latency row of the runs that succeeded.
func timed(name string, k int, f func(i int) error) {
	var d []time.Duration
	failed := 0
	for i := range k {
		t := time.Now()
		if err := f(i); err != nil {
			failed++
			continue
		}
		d = append(d, time.Since(t))
	}
	row(name, d, failed)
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
