package session

import (
	"context"
	"errors"
	"log"
	"slices"
	"time"

	pb "github.com/ursus161/shellcamp/proto/shellcamp"
)

const (
	touchEvery  = time.Minute
	idleAfter   = 15*time.Minute + touchEvery    // last_activity_at can lag this much; nobody is cut off early
	createLimit = createTimeout + 30*time.Second // a row still starting after this was left by a crash
)

// Run reconciles at once and then every 30 s, forever.
func (s *Service) Run() {
	for ; ; time.Sleep(30 * time.Second) {
		if err := s.reconcile(context.Background()); err != nil {
			log.Printf("reconcile: %v", err)
		}
	}
}

// list asks the daemon for its sandboxes and closes the rows of ended shells.
func (s *Service) list(ctx context.Context) (*pb.ListResponse, error) {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := s.daemon.List(lctx, &pb.ListRequest{})
	for id, why := range resp.GetEnded() {
		s.gone(ctx, id, why)
	}
	return resp, err
}

// reconcile closes sessions out of time, destroys sandboxes without a live row
// and fails live rows without a sandbox.
func (s *Service) reconcile(ctx context.Context) error {
	s.reasons.Clear()
	s.verified.Clear()
	now := time.Now()
	if err := s.expire(ctx); err != nil {
		return err
	}
	if now.Sub(s.born) > idleAfter { // nobody could type while api was down
		if err := s.endAll(ctx, stopped, "idle", "last_activity_at <= ?", now.Add(-idleAfter)); err != nil {
			return err
		}
	}

	// read the daemon first: a row is always older than its sandbox, so a
	// listed sandbox with no live row is surely an orphan.
	resp, err := s.list(ctx)
	if err != nil {
		return err
	}
	rows, err := s.repo.live(ctx)
	if err != nil {
		return err
	}
	alive, misses := map[string]bool{}, map[string]int{}
	var errs []error
	for _, r := range rows {
		alive[r.ID] = true
		listed := slices.Contains(resp.SessionIds, r.ID)
		crashed := r.State == starting && r.CreatedAt.Before(s.born)
		switch {
		case !crashed && now.Sub(r.CreatedAt) < createLimit: // may still be on its way
		case listed && r.State == starting:
			errs = append(errs, s.launch(ctx, r)) // finish the start that lost its api
		case !listed:
			// one miss is tolerated: a blip must not cost a live sandbox
			if misses[r.ID] = s.misses[r.ID] + 1; misses[r.ID] >= 2 || crashed {
				errs = append(errs, s.end(ctx, r.ID, failed, "lost"))
			}
		}
	}
	s.misses = misses
	for _, id := range resp.SessionIds {
		if !alive[id] {
			s.destroy(ctx, id)
		}
	}
	return errors.Join(errs...)
}
