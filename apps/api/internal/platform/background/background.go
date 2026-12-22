// Package background runs the "fire-and-forget" side effects (badge checks,
// readiness recompute, AI enrichment) that must never delay or fail the HTTP
// response that triggered them. Unlike a bare `go func()`, work here is
// detached from the request's cancellation, bounded in time and concurrency,
// panic-safe, and awaited on shutdown.
package background

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Runner schedules background work.
type Runner interface {
	Go(ctx context.Context, name string, fn func(ctx context.Context) error)
}

// Pool is the production Runner.
type Pool struct {
	log     *slog.Logger
	timeout time.Duration
	sem     chan struct{}
	wg      sync.WaitGroup
}

// New creates a Pool allowing maxConcurrent tasks at once, each limited to timeout.
func New(log *slog.Logger, timeout time.Duration, maxConcurrent int) *Pool {
	if maxConcurrent < 1 {
		maxConcurrent = 8
	}
	return &Pool{log: log, timeout: timeout, sem: make(chan struct{}, maxConcurrent)}
}

// Go runs fn detached from ctx's cancellation (but keeping its values).
func (p *Pool) Go(ctx context.Context, name string, fn func(ctx context.Context) error) {
	detached := context.WithoutCancel(ctx)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		p.sem <- struct{}{}
		defer func() { <-p.sem }()
		tctx, cancel := context.WithTimeout(detached, p.timeout)
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				p.log.Error("background task panicked", "task", name, "panic", fmt.Sprint(r))
			}
		}()
		if err := fn(tctx); err != nil {
			p.log.Warn("background task failed", "task", name, "err", err)
		}
	}()
}

// Wait blocks until all in-flight tasks finish or ctx expires.
func (p *Pool) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() { p.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Inline runs tasks synchronously; used by tests for determinism.
type Inline struct{ Log *slog.Logger }

func (i Inline) Go(ctx context.Context, name string, fn func(ctx context.Context) error) {
	if err := fn(ctx); err != nil && i.Log != nil {
		i.Log.Warn("background task failed", "task", name, "err", err)
	}
}
