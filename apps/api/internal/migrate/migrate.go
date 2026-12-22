// Package migrate is a small forward-only SQL migration runner. The schema
// relies on triggers, partial unique indexes and enums that ORMs model badly,
// so numbered .sql files are applied in filename order, one transaction each,
// and recorded in schema_migrations (the same table the Node runner used, so
// an existing database continues seamlessly).
package migrate

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// advisoryLockKey serialises concurrent runners (e.g. several containers booting).
const advisoryLockKey int64 = 7_272_7001

func files(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

func ensureTable(ctx context.Context, p *db.Pool) error {
	_, err := p.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		filename TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`)
	return err
}

func applied(ctx context.Context, p *db.Pool) (map[string]bool, error) {
	names, err := db.Strings(ctx, p, `SELECT filename FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m, nil
}

// Up applies every pending migration.
func Up(ctx context.Context, p *db.Pool, fsys fs.FS, log *slog.Logger) error {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockKey); err != nil {
		return err
	}
	defer conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, advisoryLockKey) //nolint:errcheck

	if err := ensureTable(ctx, p); err != nil {
		return err
	}
	done, err := applied(ctx, p)
	if err != nil {
		return err
	}
	list, err := files(fsys, "migrations")
	if err != nil {
		return err
	}
	for _, f := range list {
		if done[f] {
			continue
		}
		sqlText, err := fs.ReadFile(fsys, "migrations/"+f)
		if err != nil {
			return err
		}
		log.Info("applying migration", "file", f)
		if err := p.WithTx(ctx, func(tx db.Querier) error {
			if _, err := tx.Exec(ctx, string(sqlText)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (filename) VALUES ($1)`, f)
			return err
		}); err != nil {
			return fmt.Errorf("migration %s: %w", f, err)
		}
	}
	log.Info("all migrations applied")
	return nil
}

// Status returns "[x] file" / "[ ] file" lines.
func Status(ctx context.Context, p *db.Pool, fsys fs.FS) ([]string, error) {
	if err := ensureTable(ctx, p); err != nil {
		return nil, err
	}
	done, err := applied(ctx, p)
	if err != nil {
		return nil, err
	}
	list, err := files(fsys, "migrations")
	if err != nil {
		return nil, err
	}
	out := make([]string, len(list))
	for i, f := range list {
		mark := "[ ]"
		if done[f] {
			mark = "[x]"
		}
		out[i] = mark + " " + f
	}
	return out, nil
}

// Seed runs every seed file in ONE transaction on one connection: the question
// seeds rely on session-local pg_temp helpers defined by an earlier file, and a
// failure must roll the whole seed back rather than leave a half-filled bank.
func Seed(ctx context.Context, p *db.Pool, fsys fs.FS, log *slog.Logger) error {
	list, err := files(fsys, "seeds")
	if err != nil {
		return err
	}
	if err := p.WithTx(ctx, func(tx db.Querier) error {
		for _, f := range list {
			sqlText, err := fs.ReadFile(fsys, "seeds/"+f)
			if err != nil {
				return err
			}
			log.Info("running seed file", "file", f)
			if _, err := tx.Exec(ctx, string(sqlText)); err != nil {
				return fmt.Errorf("seed %s: %w", f, err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	log.Info("seeding complete")
	return nil
}
