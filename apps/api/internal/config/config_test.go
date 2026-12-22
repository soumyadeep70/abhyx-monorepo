package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadDefaultsAndRequired(t *testing.T) {
	_, err := load(env(map[string]string{}))
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") || !strings.Contains(err.Error(), "AUTH_SECRET") {
		t.Fatalf("expected both required-var errors, got %v", err)
	}

	cfg, err := load(env(map[string]string{
		"DATABASE_URL": "postgres://x",
		"AUTH_SECRET":  strings.Repeat("s", 32),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8080 || cfg.APIBasePath != "/api/v1" || cfg.BcryptCost != 11 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.SessionExpiresIn != 30*24*time.Hour || cfg.SessionUpdateAge != 24*time.Hour {
		t.Fatalf("unexpected session durations: %v %v", cfg.SessionExpiresIn, cfg.SessionUpdateAge)
	}
	if !cfg.AllowAnyOrigin() {
		t.Fatal("CORS_ORIGINS should default to wildcard")
	}
	if cfg.EnableCron {
		t.Fatal("ENABLE_CRON must default to false (only 'true'/'1' enable it)")
	}
}

func TestLegacyNamesAndQuotedValues(t *testing.T) {
	cfg, err := load(env(map[string]string{
		"DATABASE_URL":       "postgres://x",
		"BETTER_AUTH_SECRET": strings.Repeat("s", 32), // deprecated name still honoured
		"NODE_ENV":           "production",            // deprecated name still honoured
		"NIGHTLY_JOB_CRON":   `"0 3 * * *"`,           // docker --env-file keeps the quotes
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthSecret != strings.Repeat("s", 32) || cfg.Env != "production" || cfg.NightlyJobCron != "0 3 * * *" {
		t.Fatalf("legacy/quoted handling wrong: %+v", cfg)
	}
	// New names win over legacy ones.
	cfg, _ = load(env(map[string]string{
		"DATABASE_URL": "postgres://x", "AUTH_SECRET": strings.Repeat("n", 32), "BETTER_AUTH_SECRET": strings.Repeat("o", 32),
		"APP_ENV": "test", "NODE_ENV": "production",
	}))
	if cfg.AuthSecret[0] != 'n' || cfg.Env != "test" {
		t.Fatalf("AUTH_SECRET/APP_ENV must take precedence: %+v", cfg)
	}
}

func TestLoadParsesLists(t *testing.T) {
	cfg, err := load(env(map[string]string{
		"DATABASE_URL":       "postgres://x",
		"BETTER_AUTH_SECRET": strings.Repeat("s", 32),
		"CORS_ORIGINS":       "http://a.test, http://b.test",
		"ENABLE_CRON":        "true",
		"PORT":               "9999",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.CORSOrigins) != 2 || cfg.CORSOrigins[1] != "http://b.test" || cfg.AllowAnyOrigin() {
		t.Fatalf("bad CORS parse: %+v", cfg.CORSOrigins)
	}
	if !cfg.EnableCron || cfg.Port != 9999 {
		t.Fatalf("bad scalar parse: %+v", cfg)
	}
}
