// Package scheduler runs the periodic jobs (nightly readiness recompute and
// the leaderboard refresh) with robfig/cron.
package scheduler

import (
	"context"
	"log/slog"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/readiness"
	"github.com/robfig/cron/v3"
)

type userLister interface {
	UserIDsForNightlyJob(ctx context.Context) ([]string, error)
}

type recomputer interface {
	RecomputeAll(ctx context.Context, userID string, reason readiness.Reason) error
}

type refresher interface {
	Refresh(ctx context.Context) error
}

// Scheduler owns the cron instance.
type Scheduler struct {
	c      *cron.Cron
	log    *slog.Logger
	users  userLister
	recomp recomputer
	board  refresher
}

func New(log *slog.Logger, users userLister, recomp recomputer, board refresher) *Scheduler {
	// SkipIfStillRunning: a slow nightly run must not overlap with the next tick.
	c := cron.New(cron.WithChain(cron.Recover(cron.DefaultLogger), cron.SkipIfStillRunning(cron.DefaultLogger)))
	return &Scheduler{c: c, log: log, users: users, recomp: recomp, board: board}
}

// Start registers the jobs and begins ticking. nightlySpec is a 5-field cron expression.
func (s *Scheduler) Start(nightlySpec string) error {
	if _, err := s.c.AddFunc(nightlySpec, func() { s.RunNightly(context.Background()) }); err != nil {
		return err
	}
	if _, err := s.c.AddFunc("*/15 * * * *", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := s.board.Refresh(ctx); err != nil {
			s.log.Error("leaderboard refresh failed", "err", err)
		}
	}); err != nil {
		return err
	}
	s.c.Start()
	s.log.Info("scheduler started", "nightly", nightlySpec, "leaderboard", "every 15 minutes")
	return nil
}

// Stop halts new ticks and waits for running jobs (bounded by ctx).
func (s *Scheduler) Stop(ctx context.Context) {
	select {
	case <-s.c.Stop().Done():
	case <-ctx.Done():
	}
}

// RunNightly recomputes readiness for every student with a target company, one
// at a time to keep DB/AI load bounded; a failure for one user is logged and skipped.
func (s *Scheduler) RunNightly(ctx context.Context) {
	ids, err := s.users.UserIDsForNightlyJob(ctx)
	if err != nil {
		s.log.Error("nightly readiness: could not list users", "err", err)
		return
	}
	s.log.Info("nightly readiness recompute starting", "count", len(ids))
	failed := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			s.log.Warn("nightly readiness interrupted", "done_before_stop", len(ids)-failed)
			return
		}
		if err := s.recomp.RecomputeAll(ctx, id, readiness.NightlyJob); err != nil {
			failed++
			s.log.Error("nightly readiness failed for user", "user_id", id, "err", err)
		}
	}
	s.log.Info("nightly readiness recompute complete", "users", len(ids), "failed", failed)
}
