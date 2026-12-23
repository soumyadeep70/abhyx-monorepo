// Package db wraps pgx with the small surface the rest of the code needs:
// a Querier that works for both the pool and a transaction, a WithTx helper,
// and generic row-scanning helpers so repositories stay declarative.
package db

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Querier is implemented by *pgxpool.Pool and pgx.Tx. Repositories accept it
// so the same method can run standalone or inside a caller's transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Transactor runs fn atomically; it commits on nil and rolls back on error
// or panic.
type Transactor interface {
	WithTx(ctx context.Context, fn func(tx Querier) error) error
}

// DB is what services depend on: ad-hoc queries plus transactions.
type DB interface {
	Querier
	Transactor
}

// Pool is the production DB.
type Pool struct {
	*pgxpool.Pool
}

// Options configure Open.
type Options struct {
	URL                   string
	MaxConns              int
	InsecureSkipTLSVerify bool // DATABASE_SSL=true: encrypt, but don't verify the server cert
	SlowQuery             time.Duration
	Logger                *slog.Logger
}

// Open creates the pool and verifies connectivity (fail fast at boot).
func Open(ctx context.Context, o Options) (*Pool, error) {
	cfg, err := pgxpool.ParseConfig(o.URL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	if o.MaxConns < 0 || int64(o.MaxConns) > math.MaxInt32 {
		return nil, fmt.Errorf("max connections out of int32 range: %d", o.MaxConns)
	}
	cfg.MaxConns = int32(o.MaxConns)
	cfg.MaxConnIdleTime = 30 * time.Second
	cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	if o.InsecureSkipTLSVerify {
		cfg.ConnConfig.TLSConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // parity with the original rejectUnauthorized:false
	}
	if o.Logger != nil && o.SlowQuery > 0 {
		cfg.ConnConfig.Tracer = &slowQueryTracer{log: o.Logger, threshold: o.SlowQuery}
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database unreachable: %w", err)
	}
	return &Pool{Pool: pool}, nil
}

// WithTx implements Transactor.
func (p *Pool) WithTx(ctx context.Context, fn func(tx Querier) error) (err error) {
	tx, err := p.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			panic(r)
		}
	}()
	if err = fn(tx); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return err
	}
	return tx.Commit(ctx)
}

// Select runs a query and scans every row into T by column name (`db` tags).
// It never returns a nil slice so JSON encodes an empty list as [].
func Select[T any](ctx context.Context, q Querier, sql string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[T])
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []T{}
	}
	return out, nil
}

// One scans the first row into *T, or returns (nil, nil) when there is none.
func One[T any](ctx context.Context, q Querier, sql string, args ...any) (*T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	v, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[T])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// Scalar reads a single column of a single row. ok is false when no row matched.
func Scalar[T any](ctx context.Context, q Querier, sql string, args ...any) (v T, ok bool, err error) {
	err = q.QueryRow(ctx, sql, args...).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, err
}

// Strings collects a single text column.
func Strings(ctx context.Context, q Querier, sql string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if out == nil {
		out = []string{}
	}
	return out, err
}

type slowQueryTracer struct {
	log       *slog.Logger
	threshold time.Duration
}

type traceKey struct{}
type traceData struct {
	start time.Time
	sql   string
}

func (t *slowQueryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, traceKey{}, traceData{start: time.Now(), sql: d.SQL})
}

func (t *slowQueryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	td, ok := ctx.Value(traceKey{}).(traceData)
	if !ok {
		return
	}
	if d := time.Since(td.start); d > t.threshold {
		t.log.Warn("slow query", "duration_ms", d.Milliseconds())
		t.log.Debug("slow query SQL\n" + td.sql)
	}
}

// PgError extracts a *pgconn.PgError if err wraps one.
func PgError(err error) (*pgconn.PgError, bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe, true
	}
	return nil, false
}
