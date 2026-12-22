// Package readiness computes the deterministic weighted placement-readiness
// score per target company tier and (cost-controlled) AI insights on top.
package readiness

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/company"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/aiclient"
	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/background"
	"github.com/abhyx/abhyx/apps/api/internal/platform/cache"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// Reason is why a recompute happened (readiness_trigger_reason enum).
type Reason string

const (
	AssessmentBatch    Reason = "assessment_batch"
	InterviewCompleted Reason = "interview_completed"
	ResumeUploaded     Reason = "resume_uploaded"
	NightlyJob         Reason = "nightly_job"
	Manual             Reason = "manual"
)

// Recomputer is what other features call after events that move the score.
type Recomputer interface {
	RecomputeAll(ctx context.Context, userID string, reason Reason) error
}

type tierStore interface {
	Weights(ctx context.Context, q db.Querier, id string) (*company.TierWeights, error)
	TargetsFor(ctx context.Context, q db.Querier, userID string) ([]company.TierWeights, error)
}

// InsightsProvider is the AI dependency.
type InsightsProvider interface {
	GetReadinessInsights(ctx context.Context, in aiclient.ReadinessRequest) (*aiclient.ReadinessInsights, error)
}

// Service implements Recomputer.
type Service struct {
	db       db.DB
	repo     repository
	tiers    tierStore
	ai       InsightsProvider
	cache    cache.Cache
	bg       background.Runner
	insights time.Duration
	log      *slog.Logger
}

func NewService(d db.DB, ai InsightsProvider, c cache.Cache, bg background.Runner, insightsTTL time.Duration, log *slog.Logger) *Service {
	return &Service{db: d, repo: PgRepository{}, tiers: company.Repository{}, ai: ai, cache: c, bg: bg, insights: insightsTTL, log: log}
}

// TierResult is the outcome of recomputing one tier.
type TierResult struct {
	TierID               string
	Score, Probability   float64
	Sub                  SubScores
	ChangedSignificantly bool
}

// RecomputeForTier recomputes, persists and journals one tier's score.
func (s *Service) RecomputeForTier(ctx context.Context, userID, tierID string, reason Reason) (*TierResult, error) {
	w, err := s.tiers.Weights(ctx, s.db, tierID)
	if err != nil {
		return nil, err
	}
	if w == nil {
		return nil, apperr.NotFound("Company tier not found")
	}
	return s.recompute(ctx, userID, *w, reason)
}

func (s *Service) recompute(ctx context.Context, userID string, w company.TierWeights, reason Reason) (*TierResult, error) {
	sub, err := s.repo.SubScores(ctx, s.db, userID)
	if err != nil {
		return nil, err
	}
	score := WeightedScore(sub, w)
	prob := ScoreToProbability(score)

	prev, err := s.repo.PreviousScore(ctx, s.db, userID, w.ID)
	if err != nil {
		return nil, err
	}
	// Score + history are written together so history never disagrees with the live row.
	if err := s.db.WithTx(ctx, func(tx db.Querier) error {
		if err := s.repo.Upsert(ctx, tx, userID, w.ID, score, prob, sub); err != nil {
			return err
		}
		return s.repo.InsertHistory(ctx, tx, userID, w.ID, score, prob, reason)
	}); err != nil {
		return nil, err
	}

	changed := prev == nil || abs(score-*prev) > SignificantChange
	if changed {
		// AI enrichment never blocks (or fails) the deterministic score write.
		s.bg.Go(ctx, "readiness-ai-insights", func(ctx context.Context) error {
			return s.enrich(ctx, userID, w, score, prob, sub)
		})
	}
	return &TierResult{w.ID, score, prob, sub, changed}, nil
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func (s *Service) enrich(ctx context.Context, userID string, w company.TierWeights, score, prob float64, sub SubScores) error {
	res, err := s.ai.GetReadinessInsights(ctx, aiclient.ReadinessRequest{
		Company: w.CompanyName, Tier: w.TierName, Score: score, Probability: prob,
		Breakdown: map[string]float64{"aptitude": sub.Aptitude, "coding": sub.Coding, "resume": sub.Resume, "interview": sub.Interview, "consistency": sub.Consistency},
	})
	if err != nil {
		return err
	}
	return s.cache.Set(ctx, cache.Key(cache.ReadinessInsight, userID, w.ID), cache.ReadinessInsight, res, s.insights, userID)
}

// RecomputeAll recomputes every target tier a user has selected.
func (s *Service) RecomputeAll(ctx context.Context, userID string, reason Reason) error {
	tiers, err := s.tiers.TargetsFor(ctx, s.db, userID)
	if err != nil {
		return err
	}
	for _, t := range tiers {
		if _, err := s.recompute(ctx, userID, t, reason); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Profile(ctx context.Context, userID string) ([]Profile, error) {
	return s.repo.FullProfile(ctx, s.db, userID)
}

func (s *Service) History(ctx context.Context, userID, tierID string) ([]HistoryPoint, error) {
	return s.repo.History(ctx, s.db, userID, tierID, 30)
}

// Insights returns the cached AI insight document, or nil when none is cached.
func (s *Service) Insights(ctx context.Context, userID, tierID string) (json.RawMessage, error) {
	var raw json.RawMessage
	found, err := s.cache.Get(ctx, cache.Key(cache.ReadinessInsight, userID, tierID), &raw)
	if err != nil || !found {
		return nil, err
	}
	return raw, nil
}

// UserIDsForNightlyJob lists every user with at least one target company.
func (s *Service) UserIDsForNightlyJob(ctx context.Context) ([]string, error) {
	return s.repo.UserIDsWithTargets(ctx, s.db)
}
