package readiness

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/company"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/aiclient"
	"github.com/abhyx/abhyx/apps/api/internal/platform/background"
	"github.com/abhyx/abhyx/apps/api/internal/platform/cache"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db/dbtest"
)

func TestWeightedScoreAndProbability(t *testing.T) {
	w := company.TierWeights{AptitudeWeight: 20, CodingWeight: 40, ResumeWeight: 10, InterviewWeight: 20, ConsistencyWeight: 10}
	got := WeightedScore(SubScores{Aptitude: 50, Coding: 100, Resume: 66, Interview: 72, Consistency: 3.33}, w)
	if want := 71.33; got != want { // (1000+4000+660+1440+33.3)/100
		t.Fatalf("score %v want %v", got, want)
	}
	for score, want := range map[float64]float64{0: 0, 40: 0, 70: 0.5, 100: 1, 120: 1, 55: 0.25} {
		if p := ScoreToProbability(score); p != want {
			t.Errorf("prob(%v)=%v want %v", score, p, want)
		}
	}
}

type fakeRepo struct {
	prev     *float64
	sub      SubScores
	upserts  int
	histInts int
}

func (f *fakeRepo) SubScores(context.Context, db.Querier, string) (SubScores, error) {
	return f.sub, nil
}
func (f *fakeRepo) PreviousScore(context.Context, db.Querier, string, string) (*float64, error) {
	return f.prev, nil
}
func (f *fakeRepo) Upsert(context.Context, db.Querier, string, string, float64, float64, SubScores) error {
	f.upserts++
	return nil
}
func (f *fakeRepo) InsertHistory(context.Context, db.Querier, string, string, float64, float64, Reason) error {
	f.histInts++
	return nil
}
func (f *fakeRepo) FullProfile(context.Context, db.Querier, string) ([]Profile, error) {
	return nil, nil
}
func (f *fakeRepo) History(context.Context, db.Querier, string, string, int) ([]HistoryPoint, error) {
	return nil, nil
}
func (f *fakeRepo) UserIDsWithTargets(context.Context, db.Querier) ([]string, error) { return nil, nil }

type fakeTiers struct{ w company.TierWeights }

func (f fakeTiers) Weights(context.Context, db.Querier, string) (*company.TierWeights, error) {
	return &f.w, nil
}
func (f fakeTiers) TargetsFor(context.Context, db.Querier, string) ([]company.TierWeights, error) {
	return []company.TierWeights{f.w}, nil
}

type countingAI struct{ calls int }

func (c *countingAI) GetReadinessInsights(context.Context, aiclient.ReadinessRequest) (*aiclient.ReadinessInsights, error) {
	c.calls++
	return &aiclient.ReadinessInsights{Headline: "h"}, nil
}

type memCache2 struct{}

func (memCache2) Get(context.Context, string, any) (bool, error) { return false, nil }
func (memCache2) Set(context.Context, string, cache.Type, any, time.Duration, string) error {
	return nil
}

func newSvc(r *fakeRepo, ai *countingAI) *Service {
	return &Service{db: dbtest.Fake{}, repo: r, tiers: fakeTiers{company.TierWeights{ID: "t", CompanyName: "C", TierName: "T", AptitudeWeight: 100}},
		ai: ai, cache: &memCache2{}, bg: background.Inline{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, insights: time.Hour}
}

func TestAIInsightsOnlyOnSignificantChange(t *testing.T) {
	ctx := context.Background()
	f := func(v float64) *float64 { return &v }

	// First ever compute (no previous row) => AI called.
	ai := &countingAI{}
	s := newSvc(&fakeRepo{sub: SubScores{Aptitude: 50}}, ai)
	if _, err := s.RecomputeForTier(ctx, "u", "t", Manual); err != nil || ai.calls != 1 {
		t.Fatalf("first compute should enrich: calls=%d err=%v", ai.calls, err)
	}

	// Small delta (<=5) => no AI.
	ai = &countingAI{}
	s = newSvc(&fakeRepo{sub: SubScores{Aptitude: 52}, prev: f(50)}, ai)
	_, _ = s.RecomputeForTier(ctx, "u", "t", Manual)
	if ai.calls != 0 {
		t.Fatal("a 2-point change must not call the AI")
	}

	// Large delta => AI.
	ai = &countingAI{}
	s = newSvc(&fakeRepo{sub: SubScores{Aptitude: 80}, prev: f(50)}, ai)
	_, _ = s.RecomputeForTier(ctx, "u", "t", Manual)
	if ai.calls != 1 {
		t.Fatal("a 30-point change must call the AI")
	}

	// Regression: a stored previous score of exactly 0 is a real previous score
	// (the original treated 0 as "none" and re-called the AI on every recompute).
	ai = &countingAI{}
	s = newSvc(&fakeRepo{sub: SubScores{Aptitude: 0}, prev: f(0)}, ai)
	_, _ = s.RecomputeForTier(ctx, "u", "t", Manual)
	if ai.calls != 0 {
		t.Fatal("0 -> 0 must not count as a significant change")
	}
}
