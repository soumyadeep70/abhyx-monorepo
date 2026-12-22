// Package cache is a thin wrapper over the ai_cache table (migration 007).
// It centralises key construction so modules don't invent their own scheme.
package cache

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// Type labels what a cache row holds.
type Type string

const (
	ReadinessInsight Type = "readiness_insight"
	WeakTopic        Type = "weak_topic"
	ResumeAnalysis   Type = "resume_analysis"
	Roadmap          Type = "roadmap"
	CompanyIntel     Type = "company_intel"
)

// Key builds "type:part:part".
func Key(t Type, parts ...string) string {
	return strings.Join(append([]string{string(t)}, parts...), ":")
}

// Cache is what services depend on.
type Cache interface {
	// Get loads an unexpired entry into dst. found is false on a miss.
	Get(ctx context.Context, key string, dst any) (found bool, err error)
	Set(ctx context.Context, key string, typ Type, payload any, ttl time.Duration, userID string) error
}

// Store is the Postgres-backed Cache.
type Store struct{ DB db.Querier }

func (s Store) Get(ctx context.Context, key string, dst any) (bool, error) {
	raw, ok, err := db.Scalar[[]byte](ctx, s.DB,
		`SELECT payload FROM ai_cache WHERE cache_key = $1 AND expires_at > now()`, key)
	if err != nil || !ok {
		return false, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, nil // a corrupt/old-shape entry is just a miss
	}
	return true, nil
}

func (s Store) Set(ctx context.Context, key string, typ Type, payload any, ttl time.Duration, userID string) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var uid any
	if userID != "" {
		uid = userID
	}
	_, err = s.DB.Exec(ctx,
		`INSERT INTO ai_cache (cache_key, cache_type, user_id, payload, expires_at)
		 VALUES ($1, $2, $3, $4::jsonb, now() + $5::float8 * interval '1 second')
		 ON CONFLICT (cache_key) DO UPDATE
		   SET payload = EXCLUDED.payload, expires_at = EXCLUDED.expires_at, created_at = now()`,
		key, string(typ), uid, string(raw), ttl.Seconds())
	return err
}
