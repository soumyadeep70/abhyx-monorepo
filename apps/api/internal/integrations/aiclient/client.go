// Package aiclient is the single choke point to the separate AI microservice
// (HLD §09). The frontend never calls AI directly and no other package speaks
// HTTP to it. Every response is validated here, so an out-of-range model
// output becomes a clean 502 instead of a database constraint violation deep
// inside an unrelated request.
package aiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
)

// Client talks to the AI service.
type Client struct {
	base   string
	apiKey string
	http   *http.Client
	log    *slog.Logger
}

// New builds a Client with a hard per-request timeout.
func New(baseURL, apiKey string, timeout time.Duration, log *slog.Logger) *Client {
	return &Client{base: strings.TrimRight(baseURL, "/"), apiKey: apiKey, http: &http.Client{Timeout: timeout}, log: log}
}

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("X-Internal-Api-Key", c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.log.Error("AI service call failed", "err", err, "path", path)
		return apperr.BadGateway(fmt.Sprintf("AI service call to %s failed", path)).WithCause(err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		c.log.Error("AI service call failed", "status", resp.StatusCode, "path", path)
		var upstream any
		if json.Unmarshal(raw, &upstream) != nil {
			upstream = string(raw)
		}
		return apperr.BadGateway(fmt.Sprintf("AI service call to %s failed", path),
			map[string]any{"upstreamStatus": resp.StatusCode, "upstreamBody": upstream})
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return apperr.BadGateway(fmt.Sprintf("AI service call to %s returned malformed JSON", path)).WithCause(err)
	}
	return nil
}

func invalid(path, why string) error {
	return apperr.BadGateway(fmt.Sprintf("AI service call to %s returned an invalid response", path), why)
}

// ---- resume ----

type ResumeAnalysis struct {
	ATSScore      float64  `json:"ats_score"`
	SkillsPresent []string `json:"skills_present"`
	SkillsMissing []string `json:"skills_missing"`
	KeywordGaps   []string `json:"keyword_gaps"`
	Summary       string   `json:"summary"`
}

type ResumeRequest struct {
	ResumeText    string `json:"resume_text"`
	TargetCompany string `json:"target_company,omitempty"`
}

func (c *Client) AnalyzeResume(ctx context.Context, in ResumeRequest) (*ResumeAnalysis, error) {
	var out ResumeAnalysis
	if err := c.post(ctx, "/resume/analyze", in, &out); err != nil {
		return nil, err
	}
	if out.ATSScore < 0 || out.ATSScore > 100 {
		return nil, invalid("/resume/analyze", "ats_score must be within 0-100")
	}
	out.SkillsPresent, out.SkillsMissing, out.KeywordGaps = nz(out.SkillsPresent), nz(out.SkillsMissing), nz(out.KeywordGaps)
	return &out, nil
}

// ---- interview ----

type Turn struct {
	Role    string `json:"role"`
	Message string `json:"message"`
}

type InterviewRequest struct {
	RoundType           string `json:"round_type"`
	Company             string `json:"company,omitempty"`
	Question            string `json:"question"`
	Answer              string `json:"answer"`
	ConversationHistory []Turn `json:"conversation_history"`
}

type InterviewScore struct {
	TechnicalAccuracy      float64  `json:"technical_accuracy"`
	CommunicationClarity   float64  `json:"communication_clarity"`
	ProblemSolvingApproach float64  `json:"problem_solving_approach"`
	DepthOfKnowledge       float64  `json:"depth_of_knowledge"`
	HRReadiness            *float64 `json:"hr_readiness"`
	Feedback               string   `json:"feedback"`
	FollowUpQuestion       *string  `json:"follow_up_question,omitempty"`
}

func (c *Client) ScoreInterviewAnswer(ctx context.Context, in InterviewRequest) (*InterviewScore, error) {
	var out InterviewScore
	if err := c.post(ctx, "/interview/score", in, &out); err != nil {
		return nil, err
	}
	dims := []float64{out.TechnicalAccuracy, out.CommunicationClarity, out.ProblemSolvingApproach, out.DepthOfKnowledge}
	if out.HRReadiness != nil {
		dims = append(dims, *out.HRReadiness)
	}
	for _, d := range dims {
		if d < 0 || d > 10 {
			return nil, invalid("/interview/score", "scores must be within 0-10")
		}
	}
	return &out, nil
}

// ---- roadmap ----

type RoadmapRequest struct {
	WeakTopics     []string `json:"weak_topics"`
	TargetCompany  string   `json:"target_company"`
	WeeksAvailable int      `json:"weeks_available"`
	ResumeGaps     []string `json:"resume_gaps,omitempty"`
}

type RoadmapPhase struct {
	PhaseNumber   int      `json:"phase_number"`
	Title         string   `json:"title"`
	Topics        []string `json:"topics"`
	EstimatedDays int      `json:"estimated_days"`
	Resources     []string `json:"resources"`
}

type Roadmap struct {
	Phases []RoadmapPhase `json:"phases"`
}

func (c *Client) GenerateRoadmap(ctx context.Context, in RoadmapRequest) (*Roadmap, error) {
	in.WeakTopics = nz(in.WeakTopics)
	var out Roadmap
	if err := c.post(ctx, "/roadmap/generate", in, &out); err != nil {
		return nil, err
	}
	if len(out.Phases) == 0 {
		return nil, invalid("/roadmap/generate", "no phases returned")
	}
	for i := range out.Phases {
		out.Phases[i].Topics = nz(out.Phases[i].Topics)
	}
	return &out, nil
}

// ---- weak topics ----

type TopicPerformance struct {
	Topic    string  `json:"topic"`
	Accuracy float64 `json:"accuracy"`
	Attempts int     `json:"attempts"`
}

type WeakTopicAnalysis struct {
	Strong         []string       `json:"strong"`
	Weak           []string       `json:"weak"`
	Improving      []string       `json:"improving"`
	ErrorBreakdown map[string]int `json:"error_breakdown"`
}

func (c *Client) AnalyzeWeakTopics(ctx context.Context, perf []TopicPerformance) (*WeakTopicAnalysis, error) {
	var out WeakTopicAnalysis
	if err := c.post(ctx, "/analytics/weak-topics", map[string]any{"topic_performance": perf}, &out); err != nil {
		return nil, err
	}
	out.Strong, out.Weak, out.Improving = nz(out.Strong), nz(out.Weak), nz(out.Improving)
	return &out, nil
}

// ---- readiness ----

type ReadinessRequest struct {
	Company     string             `json:"company"`
	Tier        string             `json:"tier"`
	Score       float64            `json:"score"`
	Probability float64            `json:"probability"`
	Breakdown   map[string]float64 `json:"breakdown"`
}

type ReadinessInsights struct {
	Headline    string   `json:"headline"`
	Strengths   []string `json:"strengths"`
	Risks       []string `json:"risks"`
	NextActions []string `json:"next_actions"`
}

func (c *Client) GetReadinessInsights(ctx context.Context, in ReadinessRequest) (*ReadinessInsights, error) {
	var out ReadinessInsights
	if err := c.post(ctx, "/readiness/insights", in, &out); err != nil {
		return nil, err
	}
	out.Strengths, out.Risks, out.NextActions = nz(out.Strengths), nz(out.Risks), nz(out.NextActions)
	return &out, nil
}

// ---- company intelligence (client only: the original exposes no route for it) ----

type CompanyIntelligence struct {
	RecentPatterns      []string `json:"recent_patterns"`
	CommonlyAskedTopics []string `json:"commonly_asked_topics"`
	InterviewTips       []string `json:"interview_tips"`
	Sources             []string `json:"sources"`
}

func (c *Client) GetCompanyIntelligence(ctx context.Context, company, tier string) (*CompanyIntelligence, error) {
	var out CompanyIntelligence
	if err := c.post(ctx, "/company/intelligence", map[string]string{"company": company, "tier": tier}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func nz(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// API is the full surface of the AI service; consumers depend on narrower
// slices of it, and tests substitute fakes.
type API interface {
	AnalyzeResume(ctx context.Context, in ResumeRequest) (*ResumeAnalysis, error)
	ScoreInterviewAnswer(ctx context.Context, in InterviewRequest) (*InterviewScore, error)
	GenerateRoadmap(ctx context.Context, in RoadmapRequest) (*Roadmap, error)
	AnalyzeWeakTopics(ctx context.Context, perf []TopicPerformance) (*WeakTopicAnalysis, error)
	GetReadinessInsights(ctx context.Context, in ReadinessRequest) (*ReadinessInsights, error)
	GetCompanyIntelligence(ctx context.Context, company, tier string) (*CompanyIntelligence, error)
}

var _ API = (*Client)(nil)
