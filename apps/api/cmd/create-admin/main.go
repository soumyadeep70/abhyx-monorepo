// Command create-admin creates (or promotes) an admin account.
//
//	create-admin <email> <password> [full name]
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/config"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/logging"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "Usage: create-admin <email> <password> [full name]")
		os.Exit(1)
	}
	name := "Admin"
	if len(os.Args) > 3 {
		name = os.Args[3]
	}
	if err := run(os.Args[1], os.Args[2], name); err != nil {
		fmt.Fprintln(os.Stderr, "create-admin failed:", err)
		os.Exit(1)
	}
}

func run(email, password, name string) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	cost := 11
	if v, err := strconv.Atoi(os.Getenv("BCRYPT_SALT_ROUNDS")); err == nil {
		cost = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, db.Options{URL: url, MaxConns: 2, InsecureSkipTLSVerify: os.Getenv("DATABASE_SSL") == "true"})
	if err != nil {
		return err
	}
	defer pool.Close()

	log := logging.New(config.AppEnv(), "", nil)
	// #nosec G101 -- This command never creates or validates sessions.
	svc := auth.NewService(pool, log, auth.Options{Secret: "unused-by-this-command", SessionTTL: time.Hour, UpdateAge: time.Hour, BcryptCost: cost})
	id, created, err := svc.EnsureAdmin(ctx, email, password, name)
	if err != nil {
		return err
	}
	if created {
		log.Info("created new user", "email", email)
	} else {
		log.Info("user already exists, promoted to admin", "email", email)
	}
	log.Info("account is now an admin", "email", email, "user_id", id)
	return nil
}
