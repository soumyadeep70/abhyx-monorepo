// Command migrate applies schema migrations and seed data.
//
//	migrate up       apply pending migrations (default)
//	migrate status   list applied/pending migrations
//	migrate seed     load reference data and the question bank
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	dbfiles "github.com/abhyx/abhyx/apps/api/db"
	"github.com/abhyx/abhyx/apps/api/internal/config"
	"github.com/abhyx/abhyx/apps/api/internal/migrate"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/logging"
)

func main() {
	cmd := "up"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	if err := run(cmd); err != nil {
		fmt.Fprintln(os.Stderr, "migration command failed:", err)
		os.Exit(1)
	}
}

func run(cmd string) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	log := logging.New(config.AppEnv(), "", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, db.Options{URL: url, MaxConns: 4, InsecureSkipTLSVerify: os.Getenv("DATABASE_SSL") == "true"})
	if err != nil {
		return err
	}
	defer pool.Close()

	switch cmd {
	case "up":
		return migrate.Up(ctx, pool, dbfiles.Migrations, log)
	case "status":
		lines, err := migrate.Status(ctx, pool, dbfiles.Migrations)
		for _, l := range lines {
			fmt.Println(l)
		}
		return err
	case "seed":
		return migrate.Seed(ctx, pool, dbfiles.Seeds, log)
	}
	return fmt.Errorf("unknown command %q (use up | status | seed)", cmd)
}
