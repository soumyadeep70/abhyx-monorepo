// Package interview runs AI-scored mock interview sessions.
package interview

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/badge"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/aiclient"
	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/background"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
	"github.com/abhyx/abhyx/apps/api/internal/readiness"
	"github.com/abhyx/abhyx/apps/api/internal/streak"
)

// The AI service has no "generate opening question" endpoint (HLD §09), so the
// first question per round is fixed; every later question is the follow-up the
// AI returns while scoring the previous answer.
var openingQuestions = map[string]string{
	"technical":     "Let’s start with the basics: can you walk me through how a hash map works internally, and its time complexity for insert and lookup?",
	"hr":            "Tell me about yourself and why you’re interested in this role.",
	"system_design": "Let’s design a URL shortener. How would you approach the high-level architecture?",
}

const fallbackFollowUp = "Could you elaborate a bit more on that, with a specific example?"

// ---------- models ----------

type session struct {
	ID          string    `db:"id"`
	UserID      string    `db:"user_id"`
	RoundType   string    `db:"round_type"`
	Status      string    `db:"status"`
	StartedAt   time.Time `db:"started_at"`
	CompanyName *string   `db:"company_name"`
}

type message struct {
	ID      string `db:"id"`
	Role    string `db:"role"`
	Message string `db:"message"`
}

type answerScore struct {
	TechnicalAccuracy      float64  `db:"technical_accuracy"`
	CommunicationClarity   float64  `db:"communication_clarity"`
	ProblemSolvingApproach float64  `db:"problem_solving_approach"`
	DepthOfKnowledge       float64  `db:"depth_of_knowledge"`
	HRReadiness            *float64 `db:"hr_readiness"`
}

// Scorecard is the stored final report.
type Scorecard struct {
	SessionID              string    `db:"session_id" json:"session_id"`
	TechnicalAccuracy      *float64  `db:"technical_accuracy" json:"technical_accuracy"`
	CommunicationClarity   *float64  `db:"communication_clarity" json:"communication_clarity"`
	ProblemSolvingApproach *float64  `db:"problem_solving_approach" json:"problem_solving_approach"`
	DepthOfKnowledge       *float64  `db:"depth_of_knowledge" json:"depth_of_knowledge"`
	HRReadiness            *float64  `db:"hr_readiness" json:"hr_readiness"`
	OverallScore           *float64  `db:"overall_score" json:"overall_score"`
	Strengths              []string  `db:"strengths" json:"strengths"`
	Weaknesses             []string  `db:"weaknesses" json:"weaknesses"`
	ImprovementPlan        []string  `db:"improvement_plan" json:"improvement_plan"`
	HiringRecommendation   *string   `db:"hiring_recommendation" json:"hiring_recommendation"`
	CreatedAt              time.Time `db:"created_at" json:"created_at"`
}

type SessionSummary struct {
	ID                   string     `db:"id" json:"id"`
	RoundType            string     `db:"round_type" json:"round_type"`
	Status               string     `db:"status" json:"status"`
	StartedAt            time.Time  `db:"started_at" json:"started_at"`
	CompletedAt          *time.Time `db:"completed_at" json:"completed_at"`
	DurationSeconds      *int32     `db:"duration_seconds" json:"duration_seconds"`
	TierName             *string    `db:"tier_name" json:"tier_name"`
	CompanyName          *string    `db:"company_name" json:"company_name"`
	OverallScore         *float64   `db:"overall_score" json:"overall_score"`
	HiringRecommendation *string    `db:"hiring_recommendation" json:"hiring_recommendation"`
}

// ---------- scoring (pure) ----------

type synthesized struct {
	dims            dims
	overall         float64
	strengths       []string
	weaknesses      []string
	improvementPlan []string
	recommendation  string
}

type dims struct {
	Technical, Communication, ProblemSolving, Depth float64
	HR                                              *float64
}

// toFixed2 mimics Number(x.toFixed(2)) for non-negative x.
func toFixed2(x float64) float64 { return math.Floor(x*100+0.5) / 100 }

func avg(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return toFixed2(s / float64(len(xs)))
}

func recommendationFor(overall float64) string {
	switch {
	case overall >= 80:
		return "hire"
	case overall >= 60:
		return "borderline"
	}
	return "no_hire"
}

// synthesize derives the scorecard deterministically from per-answer scores
// (there is no stored AI prose to summarise; see the original design note).
func synthesize(rows []answerScore, roundType string) synthesized {
	if len(rows) == 0 {
		return synthesized{
			weaknesses:      []string{"No answers were recorded in this session."},
			improvementPlan: []string{"Complete a full interview session to receive a scorecard."},
			strengths:       []string{},
			recommendation:  "no_hire",
		}
	}
	var t, c, p, d, h []float64
	for _, r := range rows {
		t, c, p, d = append(t, r.TechnicalAccuracy), append(c, r.CommunicationClarity), append(p, r.ProblemSolvingApproach), append(d, r.DepthOfKnowledge)
		if r.HRReadiness != nil {
			h = append(h, *r.HRReadiness)
		}
	}
	dm := dims{Technical: avg(t), Communication: avg(c), ProblemSolving: avg(p), Depth: avg(d)}
	// For HR rounds with no HR scores at all, leave the dimension unscored instead of
	// reporting a 0 that would be flagged as a weakness and drag the overall score down.
	if roundType == "hr" && len(h) > 0 {
		v := avg(h)
		dm.HR = &v
	}

	type dim struct {
		label string
		v     *float64
	}
	list := []dim{{"Technical accuracy", &dm.Technical}, {"Communication clarity", &dm.Communication},
		{"Problem-solving approach", &dm.ProblemSolving}, {"Depth of knowledge", &dm.Depth}, {"HR readiness", dm.HR}}
	strengths, weaknesses := []string{}, []string{}
	var relevant []float64
	for _, x := range list {
		if x.v == nil {
			continue
		}
		relevant = append(relevant, *x.v)
		if *x.v >= 7.5 {
			strengths = append(strengths, x.label)
		}
		if *x.v < 5 {
			weaknesses = append(weaknesses, x.label)
		}
	}
	overall := toFixed2(avg(relevant) * 10)
	plan := []string{"Keep practicing to maintain consistency across dimensions."}
	if len(weaknesses) > 0 {
		plan = plan[:0]
		for _, w := range weaknesses {
			plan = append(plan, "Practice targeted mock questions to improve: "+strings.ToLower(w)+".")
		}
	}
	return synthesized{dm, overall, strengths, weaknesses, plan, recommendationFor(overall)}
}

// ---------- repository ----------

type repository interface {
	CreateSession(ctx context.Context, tx db.Querier, userID, roundType, tierID string) (id string, startedAt time.Time, err error)
	Session(ctx context.Context, q db.Querier, id string) (*session, error)
	LockSession(ctx context.Context, tx db.Querier, id string) (status string, err error)
	LastInterviewerMessage(ctx context.Context, q db.Querier, id string) (*message, error)
	History(ctx context.Context, q db.Querier, id string) ([]aiclient.Turn, error)
	NextSequence(ctx context.Context, tx db.Querier, id string) (int, error)
	InsertMessage(ctx context.Context, tx db.Querier, sessionID, role, msg string, seq int) (string, error)
	InsertAnswerScore(ctx context.Context, tx db.Querier, sessionID, messageID string, s aiclient.InterviewScore, hr *float64) error
	AnswerScores(ctx context.Context, q db.Querier, id string) ([]answerScore, error)
	MarkCompleted(ctx context.Context, tx db.Querier, id string, durationSecs int) error
	Scorecard(ctx context.Context, q db.Querier, id string) (*Scorecard, error)
	InsertScorecard(ctx context.Context, tx db.Querier, id string, s synthesized) error
	List(ctx context.Context, q db.Querier, userID string) ([]SessionSummary, error)
}

type pgRepository struct{}

func (pgRepository) CreateSession(ctx context.Context, tx db.Querier, userID, roundType, tierID string) (string, time.Time, error) {
	var tier any
	if tierID != "" {
		tier = tierID
	}
	r, err := db.One[struct {
		ID        string    `db:"id"`
		StartedAt time.Time `db:"started_at"`
	}](ctx, tx, `INSERT INTO interview_sessions (user_id, target_company_id, round_type, status)
		VALUES ($1,$2,$3::interview_round_type,'in_progress') RETURNING id, started_at`, userID, tier, roundType)
	if err != nil {
		return "", time.Time{}, err
	}
	return r.ID, r.StartedAt, nil
}

func (pgRepository) Session(ctx context.Context, q db.Querier, id string) (*session, error) {
	return db.One[session](ctx, q, `
		SELECT s.id, s.user_id, s.round_type::text AS round_type, s.status::text AS status, s.started_at, c.name AS company_name
		FROM interview_sessions s
		LEFT JOIN company_tiers ct ON ct.id = s.target_company_id
		LEFT JOIN companies c ON c.id = ct.company_id
		WHERE s.id = $1`, id)
}

func (pgRepository) LockSession(ctx context.Context, tx db.Querier, id string) (string, error) {
	s, _, err := db.Scalar[string](ctx, tx, `SELECT status::text FROM interview_sessions WHERE id = $1 FOR UPDATE`, id)
	return s, err
}

func (pgRepository) LastInterviewerMessage(ctx context.Context, q db.Querier, id string) (*message, error) {
	return db.One[message](ctx, q, `
		SELECT id, role::text AS role, message FROM interview_messages
		WHERE session_id = $1 AND role = 'interviewer' ORDER BY sequence_number DESC LIMIT 1`, id)
}

func (pgRepository) History(ctx context.Context, q db.Querier, id string) ([]aiclient.Turn, error) {
	rows, err := db.Select[message](ctx, q,
		`SELECT id, role::text AS role, message FROM interview_messages WHERE session_id = $1 ORDER BY sequence_number`, id)
	if err != nil {
		return nil, err
	}
	out := make([]aiclient.Turn, len(rows))
	for i, r := range rows {
		out[i] = aiclient.Turn{Role: r.Role, Message: r.Message}
	}
	return out, nil
}

func (pgRepository) NextSequence(ctx context.Context, tx db.Querier, id string) (int, error) {
	n, _, err := db.Scalar[int32](ctx, tx, `SELECT COALESCE(MAX(sequence_number), 0)::int + 1 FROM interview_messages WHERE session_id = $1`, id)
	return int(n), err
}

func (pgRepository) InsertMessage(ctx context.Context, tx db.Querier, sessionID, role, msg string, seq int) (string, error) {
	id, _, err := db.Scalar[string](ctx, tx,
		`INSERT INTO interview_messages (session_id, role, message, sequence_number) VALUES ($1,$2::interview_message_role,$3,$4) RETURNING id::text`,
		sessionID, role, msg, seq)
	return id, err
}

func (pgRepository) InsertAnswerScore(ctx context.Context, tx db.Querier, sessionID, messageID string, s aiclient.InterviewScore, hr *float64) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO interview_answer_scores
		  (session_id, candidate_message_id, technical_accuracy, communication_clarity, problem_solving_approach, depth_of_knowledge, hr_readiness)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		sessionID, messageID, s.TechnicalAccuracy, s.CommunicationClarity, s.ProblemSolvingApproach, s.DepthOfKnowledge, hr)
	return err
}

func (pgRepository) AnswerScores(ctx context.Context, q db.Querier, id string) ([]answerScore, error) {
	return db.Select[answerScore](ctx, q, `
		SELECT technical_accuracy::float8 AS technical_accuracy, communication_clarity::float8 AS communication_clarity,
		       problem_solving_approach::float8 AS problem_solving_approach, depth_of_knowledge::float8 AS depth_of_knowledge,
		       hr_readiness::float8 AS hr_readiness
		FROM interview_answer_scores WHERE session_id = $1`, id)
}

func (pgRepository) MarkCompleted(ctx context.Context, tx db.Querier, id string, d int) error {
	_, err := tx.Exec(ctx, `UPDATE interview_sessions SET status='completed', completed_at=now(), duration_seconds=$2 WHERE id=$1`, id, d)
	return err
}

func (pgRepository) Scorecard(ctx context.Context, q db.Querier, id string) (*Scorecard, error) {
	return db.One[Scorecard](ctx, q, `
		SELECT session_id, technical_accuracy::float8 AS technical_accuracy, communication_clarity::float8 AS communication_clarity,
		       problem_solving_approach::float8 AS problem_solving_approach, depth_of_knowledge::float8 AS depth_of_knowledge,
		       hr_readiness::float8 AS hr_readiness, overall_score::float8 AS overall_score,
		       strengths, weaknesses, improvement_plan, hiring_recommendation::text AS hiring_recommendation, created_at
		FROM interview_scorecards WHERE session_id = $1`, id)
}

func (pgRepository) InsertScorecard(ctx context.Context, tx db.Querier, id string, s synthesized) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO interview_scorecards
		  (session_id, technical_accuracy, communication_clarity, problem_solving_approach, depth_of_knowledge, hr_readiness,
		   overall_score, strengths, weaknesses, improvement_plan, hiring_recommendation)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::hiring_recommendation)
		ON CONFLICT (session_id) DO NOTHING`,
		id, s.dims.Technical, s.dims.Communication, s.dims.ProblemSolving, s.dims.Depth, s.dims.HR,
		s.overall, s.strengths, s.weaknesses, s.improvementPlan, s.recommendation)
	return err
}

func (pgRepository) List(ctx context.Context, q db.Querier, userID string) ([]SessionSummary, error) {
	return db.Select[SessionSummary](ctx, q, `
		SELECT s.id, s.round_type::text AS round_type, s.status::text AS status, s.started_at, s.completed_at, s.duration_seconds,
		       ct.tier_name, c.name AS company_name, sc.overall_score::float8 AS overall_score, sc.hiring_recommendation::text AS hiring_recommendation
		FROM interview_sessions s
		LEFT JOIN company_tiers ct ON ct.id = s.target_company_id
		LEFT JOIN companies c ON c.id = ct.company_id
		LEFT JOIN interview_scorecards sc ON sc.session_id = s.id
		WHERE s.user_id = $1 ORDER BY s.started_at DESC`, userID)
}

// ---------- service ----------

type scorer interface {
	ScoreInterviewAnswer(ctx context.Context, in aiclient.InterviewRequest) (*aiclient.InterviewScore, error)
}

type Deps struct {
	DB        db.DB
	AI        scorer
	Streak    streak.Recorder
	Badges    badge.Checker
	Readiness readiness.Recomputer
	BG        background.Runner
	Now       func() time.Time
	Log       *slog.Logger
}

type Service struct {
	Deps
	repo repository
}

func NewService(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{Deps: d, repo: pgRepository{}}
}

type Started struct {
	SessionID string    `json:"session_id"`
	StartedAt time.Time `json:"started_at"`
	Question  string    `json:"question"`
}

func (s *Service) Start(ctx context.Context, userID, roundType, tierID string) (*Started, error) {
	opening := openingQuestions[roundType]
	var out *Started
	// Session + opening message are one unit (the original could leave a session with no question).
	err := s.DB.WithTx(ctx, func(tx db.Querier) error {
		id, at, err := s.repo.CreateSession(ctx, tx, userID, roundType, tierID)
		if err != nil {
			return err
		}
		if _, err = s.repo.InsertMessage(ctx, tx, id, "interviewer", opening, 1); err != nil {
			return err
		}
		out = &Started{id, at, opening}
		return nil
	})
	return out, err
}

type Scores struct {
	TechnicalAccuracy      float64  `json:"technical_accuracy"`
	CommunicationClarity   float64  `json:"communication_clarity"`
	ProblemSolvingApproach float64  `json:"problem_solving_approach"`
	DepthOfKnowledge       float64  `json:"depth_of_knowledge"`
	HRReadiness            *float64 `json:"hr_readiness"`
}

type Reply struct {
	Scores               Scores `json:"scores"`
	Feedback             string `json:"feedback"`
	NextQuestion         string `json:"next_question"`
	CandidateMessageID   string `json:"candidate_message_id"`
	InterviewerMessageID string `json:"interviewer_message_id"`
}

func (s *Service) owned(ctx context.Context, p auth.Principal, id string) (*session, error) {
	sess, err := s.repo.Session(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, apperr.NotFound("Interview session not found")
	}
	if err := auth.EnsureOwnerOrAdmin(p, sess.UserID); err != nil {
		return nil, err
	}
	return sess, nil
}

func (s *Service) Respond(ctx context.Context, p auth.Principal, sessionID, msg string) (*Reply, error) {
	sess, err := s.owned(ctx, p, sessionID)
	if err != nil {
		return nil, err
	}
	if sess.Status != "in_progress" {
		return nil, apperr.Conflict("Interview session is not in progress")
	}
	last, err := s.repo.LastInterviewerMessage(ctx, s.DB, sessionID)
	if err != nil {
		return nil, err
	}
	if last == nil {
		return nil, apperr.Internal("Session has no opening question recorded")
	}
	history, err := s.repo.History(ctx, s.DB, sessionID)
	if err != nil {
		return nil, err
	}
	req := aiclient.InterviewRequest{RoundType: sess.RoundType, Question: last.Message, Answer: msg, ConversationHistory: history}
	if sess.CompanyName != nil {
		req.Company = *sess.CompanyName
	}
	ai, err := s.AI.ScoreInterviewAnswer(ctx, req)
	if err != nil {
		return nil, err
	}
	next := fallbackFollowUp
	if ai.FollowUpQuestion != nil && strings.TrimSpace(*ai.FollowUpQuestion) != "" {
		next = *ai.FollowUpQuestion
	}

	var candID, intID string
	err = s.DB.WithTx(ctx, func(tx db.Querier) error {
		// Serialise concurrent answers: the sequence number is taken under the session row lock
		// (the original read MAX() outside the transaction, so two quick submits collided on
		// UNIQUE(session_id, sequence_number) and one failed with a 409).
		status, err := s.repo.LockSession(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		if status != "in_progress" {
			return apperr.Conflict("Interview session is not in progress")
		}
		cur, err := s.repo.LastInterviewerMessage(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		if cur == nil || cur.ID != last.ID {
			return apperr.Conflict("This question was already answered; fetch the latest question and retry")
		}
		seq, err := s.repo.NextSequence(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		if candID, err = s.repo.InsertMessage(ctx, tx, sessionID, "candidate", msg, seq); err != nil {
			return err
		}
		var hr *float64
		if sess.RoundType == "hr" {
			hr = ai.HRReadiness
		}
		if err = s.repo.InsertAnswerScore(ctx, tx, sessionID, candID, *ai, hr); err != nil {
			return err
		}
		if intID, err = s.repo.InsertMessage(ctx, tx, sessionID, "interviewer", next, seq+1); err != nil {
			return err
		}
		return s.Streak.Record(ctx, tx, sess.UserID)
	})
	if err != nil {
		return nil, err
	}
	owner := sess.UserID
	s.BG.Go(ctx, "interview-streak-badge", func(ctx context.Context) error { return s.Badges.CheckStreak(ctx, owner) })
	return &Reply{
		Scores:   Scores{ai.TechnicalAccuracy, ai.CommunicationClarity, ai.ProblemSolvingApproach, ai.DepthOfKnowledge, ai.HRReadiness},
		Feedback: ai.Feedback, NextQuestion: next, CandidateMessageID: candID, InterviewerMessageID: intID,
	}, nil
}

// Complete finalises the session and returns its scorecard (idempotent).
func (s *Service) Complete(ctx context.Context, p auth.Principal, sessionID string) (*Scorecard, error) {
	sess, err := s.owned(ctx, p, sessionID)
	if err != nil {
		return nil, err
	}
	if existing, err := s.repo.Scorecard(ctx, s.DB, sessionID); err != nil || existing != nil {
		return existing, err
	}
	var created *synthesized
	err = s.DB.WithTx(ctx, func(tx db.Querier) error {
		if _, err := s.repo.LockSession(ctx, tx, sessionID); err != nil {
			return err
		}
		if existing, err := s.repo.Scorecard(ctx, tx, sessionID); err != nil || existing != nil {
			return err // a concurrent completion won; fall through and return its card
		}
		rows, err := s.repo.AnswerScores(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		syn := synthesize(rows, sess.RoundType)
		dur := int(math.Round(s.Now().Sub(sess.StartedAt).Seconds()))
		if dur < 1 {
			dur = 1
		}
		// Session status and scorecard are written together (the original wrote them separately).
		if err := s.repo.MarkCompleted(ctx, tx, sessionID, dur); err != nil {
			return err
		}
		if err := s.repo.InsertScorecard(ctx, tx, sessionID, syn); err != nil {
			return err
		}
		created = &syn
		return nil
	})
	if err != nil {
		return nil, err
	}
	if created != nil {
		owner, overall := sess.UserID, created.overall
		s.BG.Go(ctx, "interview-badges", func(ctx context.Context) error { return s.Badges.CheckInterview(ctx, owner, overall) })
		s.BG.Go(ctx, "interview-readiness", func(ctx context.Context) error {
			return s.Readiness.RecomputeAll(ctx, owner, readiness.InterviewCompleted)
		})
	}
	return s.repo.Scorecard(ctx, s.DB, sessionID)
}

// ---------- http ----------

type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

type startRequest struct {
	RoundType     string  `json:"round_type"`
	CompanyTierID *string `json:"company_tier_id"`
}

func (r *startRequest) Validate() error {
	v := validate.New()
	v.OneOf("round_type", r.RoundType, "technical", "hr", "system_design")
	v.OptUUID("company_tier_id", r.CompanyTierID)
	return v.Err()
}

type respondRequest struct {
	Message string `json:"message"`
}

func (r *respondRequest) Validate() error {
	v := validate.New()
	v.StringLen("message", r.Message, 1, 20000)
	return v.Err()
}

func (h *Handler) Start(w http.ResponseWriter, r *http.Request) error {
	var req startRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	tier := ""
	if req.CompanyTierID != nil {
		tier = *req.CompanyTierID
	}
	out, err := h.svc.Start(r.Context(), auth.MustPrincipal(r.Context()).ID, req.RoundType, tier)
	if err != nil {
		return err
	}
	httpx.Created(w, out)
	return nil
}

func (h *Handler) Respond(w http.ResponseWriter, r *http.Request) error {
	var req respondRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.Respond(r.Context(), auth.MustPrincipal(r.Context()), r.PathValue("sessionId"), req.Message)
	if err != nil {
		return err
	}
	httpx.Created(w, out)
	return nil
}

func (h *Handler) Complete(w http.ResponseWriter, r *http.Request) error {
	sc, err := h.svc.Complete(r.Context(), auth.MustPrincipal(r.Context()), r.PathValue("sessionId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"scorecard": sc})
	return nil
}

// Scorecard auto-finalises: asking for the scorecard implicitly ends the session.
func (h *Handler) Scorecard(w http.ResponseWriter, r *http.Request) error { return h.Complete(w, r) }

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.svc.repo.List(r.Context(), h.svc.DB, r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"sessions": rows})
	return nil
}
