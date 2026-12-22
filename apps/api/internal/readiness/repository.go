package readiness

import (
	"context"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// Profile is one target tier's current readiness.
type Profile struct {
	CompanyTierID    string    `db:"company_tier_id" json:"company_tier_id"`
	CompanyName      string    `db:"company_name" json:"company_name"`
	TierName         string    `db:"tier_name" json:"tier_name"`
	Score            float64   `db:"score" json:"score"`
	Probability      float64   `db:"probability" json:"probability"`
	AptitudeScore    *float64  `db:"aptitude_score" json:"aptitude_score"`
	CodingScore      *float64  `db:"coding_score" json:"coding_score"`
	ResumeScore      *float64  `db:"resume_score" json:"resume_score"`
	InterviewScore   *float64  `db:"interview_score" json:"interview_score"`
	ConsistencyScore *float64  `db:"consistency_score" json:"consistency_score"`
	LastComputed     time.Time `db:"last_computed" json:"last_computed"`
}

// HistoryPoint is one readiness_score_history row.
type HistoryPoint struct {
	Score         float64   `db:"score" json:"score"`
	Probability   float64   `db:"probability" json:"probability"`
	TriggerReason string    `db:"trigger_reason" json:"trigger_reason"`
	ComputedAt    time.Time `db:"computed_at" json:"computed_at"`
}

type repository interface {
	SubScores(ctx context.Context, q db.Querier, userID string) (SubScores, error)
	PreviousScore(ctx context.Context, q db.Querier, userID, tierID string) (*float64, error)
	Upsert(ctx context.Context, q db.Querier, userID, tierID string, score, prob float64, s SubScores) error
	InsertHistory(ctx context.Context, q db.Querier, userID, tierID string, score, prob float64, reason Reason) error
	FullProfile(ctx context.Context, q db.Querier, userID string) ([]Profile, error)
	History(ctx context.Context, q db.Querier, userID, tierID string, limit int) ([]HistoryPoint, error)
	UserIDsWithTargets(ctx context.Context, q db.Querier) ([]string, error)
}

// PgRepository implements repository.
type PgRepository struct{}

// SubScores computes all five components in one round trip each.
func (PgRepository) SubScores(ctx context.Context, q db.Querier, userID string) (SubScores, error) {
	var s SubScores
	var err error
	// Aptitude: accuracy over the last 30 aptitude/mock attempts.
	if s.Aptitude, _, err = db.Scalar[float64](ctx, q, `
		SELECT COALESCE(AVG(is_correct::int) * 100, 0)::float8 FROM (
		  SELECT is_correct FROM assessment_attempts
		  WHERE user_id = $1 AND attempt_type IN ('aptitude','mock_test')
		  ORDER BY created_at DESC LIMIT 30) recent`, userID); err != nil {
		return s, err
	}
	// Coding: difficulty-weighted (1/2/3) solve rate over distinct attempted problems.
	if s.Coding, _, err = db.Scalar[float64](ctx, q, `
		WITH per_question AS (
		  SELECT q.id, q.difficulty, BOOL_OR(cs.status = 'accepted') AS solved
		  FROM code_submissions cs JOIN questions q ON q.id = cs.question_id
		  WHERE cs.user_id = $1 GROUP BY q.id, q.difficulty),
		weighted AS (
		  SELECT CASE difficulty WHEN 'easy' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END AS weight, solved FROM per_question)
		SELECT COALESCE(SUM(weight) FILTER (WHERE solved)::float8 / NULLIF(SUM(weight), 0) * 100, 0)::float8 FROM weighted`, userID); err != nil {
		return s, err
	}
	// Resume: the current resume's ATS score.
	if s.Resume, _, err = db.Scalar[float64](ctx, q,
		`SELECT COALESCE((SELECT ats_score FROM resumes WHERE user_id = $1 AND is_current LIMIT 1), 0)::float8`, userID); err != nil {
		return s, err
	}
	// Interview: mean overall score of the last 5 scorecards.
	if s.Interview, _, err = db.Scalar[float64](ctx, q, `
		SELECT COALESCE(AVG(overall_score), 0)::float8 FROM (
		  SELECT isc.overall_score FROM interview_scorecards isc
		  JOIN interview_sessions s ON s.id = isc.session_id
		  WHERE s.user_id = $1 ORDER BY isc.created_at DESC LIMIT 5) sc`, userID); err != nil {
		return s, err
	}
	// Consistency: current streak normalised to a 30-day cap.
	streak, _, err := db.Scalar[int32](ctx, q, `SELECT current_streak FROM student_streaks WHERE user_id = $1`, userID)
	if err != nil {
		return s, err
	}
	f := float64(streak) / 30
	if f > 1 {
		f = 1
	}
	s.Consistency = f * 100
	return s, nil
}

// PreviousScore returns nil only when no row exists. (The original treated a
// stored score of 0 as "no previous score", so every recompute of a
// zero-scored tier looked like a significant change and re-called the AI.)
func (PgRepository) PreviousScore(ctx context.Context, q db.Querier, userID, tierID string) (*float64, error) {
	v, ok, err := db.Scalar[float64](ctx, q,
		`SELECT score::float8 FROM readiness_scores WHERE user_id = $1 AND company_tier_id = $2`, userID, tierID)
	if err != nil || !ok {
		return nil, err
	}
	return &v, nil
}

func (PgRepository) Upsert(ctx context.Context, q db.Querier, userID, tierID string, score, prob float64, s SubScores) error {
	_, err := q.Exec(ctx, `
		INSERT INTO readiness_scores
		  (user_id, company_tier_id, score, probability, aptitude_score, coding_score, resume_score, interview_score, consistency_score, last_computed)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, now())
		ON CONFLICT (user_id, company_tier_id) DO UPDATE SET
		  score = EXCLUDED.score, probability = EXCLUDED.probability, aptitude_score = EXCLUDED.aptitude_score,
		  coding_score = EXCLUDED.coding_score, resume_score = EXCLUDED.resume_score,
		  interview_score = EXCLUDED.interview_score, consistency_score = EXCLUDED.consistency_score, last_computed = now()`,
		userID, tierID, score, prob, s.Aptitude, s.Coding, s.Resume, s.Interview, s.Consistency)
	return err
}

func (PgRepository) InsertHistory(ctx context.Context, q db.Querier, userID, tierID string, score, prob float64, reason Reason) error {
	_, err := q.Exec(ctx,
		`INSERT INTO readiness_score_history (user_id, company_tier_id, score, probability, trigger_reason)
		 VALUES ($1,$2,$3,$4,$5::readiness_trigger_reason)`, userID, tierID, score, prob, string(reason))
	return err
}

func (PgRepository) FullProfile(ctx context.Context, q db.Querier, userID string) ([]Profile, error) {
	return db.Select[Profile](ctx, q, `
		SELECT rs.company_tier_id, c.name AS company_name, ct.tier_name, rs.score::float8 AS score, rs.probability::float8 AS probability,
		       rs.aptitude_score::float8 AS aptitude_score, rs.coding_score::float8 AS coding_score,
		       rs.resume_score::float8 AS resume_score, rs.interview_score::float8 AS interview_score,
		       rs.consistency_score::float8 AS consistency_score, rs.last_computed
		FROM readiness_scores rs
		JOIN company_tiers ct ON ct.id = rs.company_tier_id
		JOIN companies c ON c.id = ct.company_id
		WHERE rs.user_id = $1 ORDER BY rs.score DESC`, userID)
}

func (PgRepository) History(ctx context.Context, q db.Querier, userID, tierID string, limit int) ([]HistoryPoint, error) {
	return db.Select[HistoryPoint](ctx, q, `
		SELECT score::float8 AS score, probability::float8 AS probability, trigger_reason::text AS trigger_reason, computed_at
		FROM readiness_score_history WHERE user_id = $1 AND company_tier_id = $2
		ORDER BY computed_at DESC LIMIT $3`, userID, tierID, limit)
}

func (PgRepository) UserIDsWithTargets(ctx context.Context, q db.Querier) ([]string, error) {
	return db.Strings(ctx, q, `SELECT DISTINCT user_id::text FROM user_target_companies`)
}
