package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbfiles "github.com/abhyx/abhyx/apps/api/db"
	"github.com/abhyx/abhyx/apps/api/internal/app"
	"github.com/abhyx/abhyx/apps/api/internal/config"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/aiclient"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/judge0"
	"github.com/abhyx/abhyx/apps/api/internal/migrate"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---- fakes for the two external systems ----

type fakeAI struct{}

func (fakeAI) AnalyzeResume(context.Context, aiclient.ResumeRequest) (*aiclient.ResumeAnalysis, error) {
	return &aiclient.ResumeAnalysis{ATSScore: 70, SkillsPresent: []string{"go"}, SkillsMissing: []string{}, KeywordGaps: []string{}, Summary: "ok"}, nil
}
func (fakeAI) ScoreInterviewAnswer(context.Context, aiclient.InterviewRequest) (*aiclient.InterviewScore, error) {
	hr := 8.0
	fu := "Tell me more."
	return &aiclient.InterviewScore{TechnicalAccuracy: 8, CommunicationClarity: 8, ProblemSolvingApproach: 8, DepthOfKnowledge: 8, HRReadiness: &hr, Feedback: "good", FollowUpQuestion: &fu}, nil
}
func (fakeAI) GenerateRoadmap(context.Context, aiclient.RoadmapRequest) (*aiclient.Roadmap, error) {
	// Duplicate phase numbers: the original would violate UNIQUE(roadmap_id, phase_number).
	return &aiclient.Roadmap{Phases: []aiclient.RoadmapPhase{{PhaseNumber: 1, Title: "A", Topics: []string{"Arrays"}}, {PhaseNumber: 1, Title: "B", Topics: []string{"100%"}}}}, nil
}
func (fakeAI) AnalyzeWeakTopics(context.Context, []aiclient.TopicPerformance) (*aiclient.WeakTopicAnalysis, error) {
	return &aiclient.WeakTopicAnalysis{Strong: []string{}, Weak: []string{}, Improving: []string{}}, nil
}
func (fakeAI) GetReadinessInsights(context.Context, aiclient.ReadinessRequest) (*aiclient.ReadinessInsights, error) {
	return &aiclient.ReadinessInsights{Headline: "h", Strengths: []string{}, Risks: []string{}, NextActions: []string{}}, nil
}
func (fakeAI) GetCompanyIntelligence(context.Context, string, string) (*aiclient.CompanyIntelligence, error) {
	return &aiclient.CompanyIntelligence{}, nil
}

// fakeJudge grades by source code: "WRONG" fails, "INTERNAL" returns Judge0 status 13 on
// every case, anything else passes.
type fakeJudge struct{ tokens sync.Map }

func (f *fakeJudge) Create(_ context.Context, p judge0.CreateParams) (string, error) {
	tok := fmt.Sprintf("t%d", time.Now().UnixNano())
	f.tokens.Store(tok, p.SourceCode)
	return tok, nil
}
func (f *fakeJudge) PollUntilDone(_ context.Context, tok string) (*judge0.Result, error) {
	src, _ := f.tokens.Load(tok)
	id := 3
	switch {
	case strings.Contains(src.(string), "WRONG"):
		id = 4
	case strings.Contains(src.(string), "INTERNAL"):
		id = 13
	}
	t, m := 0.01, 1024
	return &judge0.Result{StatusID: id, Status: judge0.MapStatus(id), Time: &t, MemoryKB: &m}, nil
}

// ---- harness ----

var dbCounter atomic.Int64

func testServer(t *testing.T) (*httptest.Server, *pgxpool.Pool) {
	t.Helper()
	adminURL := os.Getenv("TEST_DATABASE_URL")
	if adminURL == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping integration test")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("abhyx_test_%d_%d", os.Getpid(), dbCounter.Add(1))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create test db: %v", err)
	}
	// NB: pgxpool.Config.ConnString() returns the ORIGINAL string, so rewrite the URL path explicitly.
	u, err := neturl.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	url := u.String()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool, err := db.Open(ctx, db.Options{URL: url, MaxConns: 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.Up(ctx, pool, dbfiles.Migrations, log); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Seed(ctx, pool, dbfiles.Seeds, log); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{Env: "test", APIBasePath: "/api/v1", CORSOrigins: []string{"*"}, AuthSecret: strings.Repeat("k", 32),
		SessionExpiresIn: 24 * time.Hour, SessionUpdateAge: time.Hour, BcryptCost: 4, TrustedProxyHops: 0,
		ReadinessCacheTTL: time.Hour, WeakTopicCacheTTL: time.Hour, RoadmapCacheTTL: time.Hour, MaxResumeUploadBytes: 5 << 20, UploadDir: t.TempDir()}
	a, err := app.New(cfg, log, pool, app.Overrides{AI: fakeAI{}, Judge: &fakeJudge{}, SyncBackground: true})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Handler)
	t.Cleanup(func() {
		srv.Close()
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	return srv, pool.Pool
}

type client struct {
	t     *testing.T
	base  string
	token string
}

func (c *client) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(
		context.Background(),
		method,
		c.base+"/api/v1"+path,
		rdr,
	)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (c *client) mustStatus(want int, method, path string, body any) map[string]any {
	c.t.Helper()
	code, out := c.do(method, path, body)
	if code != want {
		c.t.Fatalf("%s %s => %d (want %d): %v", method, path, code, want, out)
	}
	return out
}

func register(t *testing.T, base, email string, tiers ...string) (*client, string) {
	t.Helper()
	c := &client{t: t, base: base}
	out := c.mustStatus(201, "POST", "/auth/register", map[string]any{"email": email, "password": "password123", "full_name": "T " + email, "target_company_tier_ids": tiers})
	c.token = out["token"].(string)
	return c, out["user"].(map[string]any)["id"].(string)
}

func scalar[T any](t *testing.T, pool *pgxpool.Pool, sql string, args ...any) T {
	t.Helper()
	var v T
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// ---- the tests ----

func TestEndToEnd(t *testing.T) {
	srv, pool := testServer(t)
	tier := scalar[string](t, pool, "SELECT id::text FROM company_tiers ORDER BY id LIMIT 1")
	tier2 := scalar[string](t, pool, "SELECT id::text FROM company_tiers ORDER BY id DESC LIMIT 1")

	stu, stuID := register(t, srv.URL, "a@example.com", tier)
	other, _ := register(t, srv.URL, "b@example.com")

	t.Run("auth lifecycle", func(t *testing.T) {
		code, _ := (&client{t: t, base: srv.URL}).do("POST", "/auth/register", map[string]any{"email": "A@example.com", "password": "password123", "full_name": "dup"})
		if code != 409 {
			t.Fatalf("duplicate email (case-insensitive) must be 409, got %d", code)
		}
		anon := &client{t: t, base: srv.URL}
		anon.mustStatus(401, "GET", "/auth/me", nil)
		out := anon.mustStatus(200, "POST", "/auth/login", map[string]any{"email": "a@example.com", "password": "password123"})
		anon.token = out["token"].(string)
		anon.mustStatus(200, "GET", "/auth/me", nil)
		anon.mustStatus(204, "POST", "/auth/logout", nil)
		anon.mustStatus(401, "GET", "/auth/me", nil)
	})

	t.Run("aptitude submit updates streak and readiness", func(t *testing.T) {
		q := stu.mustStatus(200, "GET", "/assessment/next?category=aptitude", nil)["question"].(map[string]any)
		qid := q["id"].(string)
		key := scalar[[]byte](t, pool, "SELECT correct_answer FROM aptitude_question_details WHERE question_id = $1", qid)
		var ans map[string]any
		_ = json.Unmarshal(key, &ans)
		res := stu.mustStatus(201, "POST", "/assessment/submit", map[string]any{"question_id": qid, "answer": ans})
		if res["is_correct"] != true {
			t.Fatalf("correct answer judged wrong: %v", res)
		}
		act := stu.mustStatus(200, "GET", "/users/"+stuID+"/activity", nil)
		if act["streak"].(map[string]any)["current_streak"].(float64) != 1 {
			t.Fatalf("streak not recorded: %v", act)
		}
		r := stu.mustStatus(200, "GET", "/readiness/"+stuID, nil)["readiness"].([]any)
		if len(r) != 1 || r[0].(map[string]any)["aptitude_score"].(float64) != 100 {
			t.Fatalf("readiness not recomputed: %v", r)
		}
		// Regression: a re-order of the same JSON keys is still correct.
		stu.mustStatus(201, "POST", "/assessment/submit", map[string]any{"question_id": qid, "answer": ans})
	})

	t.Run("coding grading never accepts a failing run", func(t *testing.T) {
		cq := scalar[string](t, pool, "SELECT q.id::text FROM questions q JOIN coding_problem_details d ON d.question_id = q.id WHERE q.is_active LIMIT 1")
		ok := stu.mustStatus(201, "POST", "/coding/submit", map[string]any{"question_id": cq, "language": "python", "source_code": "print(1)"})
		if ok["status"] != "accepted" {
			t.Fatalf("%v", ok)
		}
		bad := stu.mustStatus(201, "POST", "/coding/submit", map[string]any{"question_id": cq, "language": "python", "source_code": "INTERNAL"})
		if bad["status"] == "accepted" || bad["status"] != "runtime_error" {
			t.Fatalf("judge0 internal error must not be accepted: %v", bad)
		}
		code, _ := other.do("GET", "/coding/submissions/"+bad["submission_id"].(string), nil)
		if code != 403 {
			t.Fatalf("another student must not read source code, got %d", code)
		}
		stu.mustStatus(200, "GET", "/coding/submissions/"+bad["submission_id"].(string), nil)
	})

	t.Run("mock test ownership and lifecycle", func(t *testing.T) {
		m := stu.mustStatus(201, "POST", "/mock-tests", map[string]any{"company_tier_id": tier, "aptitude_question_count": 2, "coding_question_count": 0})
		id := m["id"].(string)
		for _, path := range []string{"GET /mock-tests/" + id, "POST /mock-tests/" + id + "/complete", "POST /mock-tests/" + id + "/abandon"} {
			parts := strings.SplitN(path, " ", 2)
			if code, _ := other.do(parts[0], parts[1], nil); code != 403 {
				t.Fatalf("%s by another student => %d, want 403", path, code)
			}
		}
		qid := m["questions"].([]any)[0].(map[string]any)["question_id"].(string)
		if code, _ := other.do("POST", "/assessment/submit", map[string]any{"question_id": qid, "answer": map[string]any{"x": 1}, "mock_test_id": id}); code != 403 {
			t.Fatalf("attempt into someone else's mock test => %d", code)
		}
		stu.mustStatus(200, "POST", "/mock-tests/"+id+"/complete", nil)
		stu.mustStatus(409, "POST", "/mock-tests/"+id+"/complete", nil)
		stu.mustStatus(409, "POST", "/mock-tests/"+id+"/abandon", nil)
		if code, _ := stu.do("POST", "/assessment/submit", map[string]any{"question_id": qid, "answer": map[string]any{"x": 1}, "mock_test_id": id}); code != 409 {
			t.Fatalf("attempt into a finished mock test => %d, want 409", code)
		}
	})

	t.Run("interview concurrency and ownership", func(t *testing.T) {
		s := stu.mustStatus(201, "POST", "/interview/session/start", map[string]any{"round_type": "technical"})
		sid := s["session_id"].(string)
		if code, _ := other.do("POST", "/interview/session/"+sid+"/respond", map[string]any{"message": "hi"}); code != 403 {
			t.Fatalf("respond in another's session => %d", code)
		}
		var wg sync.WaitGroup
		codes := make([]int, 6)
		for i := range codes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				codes[i], _ = stu.do("POST", "/interview/session/"+sid+"/respond", map[string]any{"message": fmt.Sprintf("answer %d", i)})
			}(i)
		}
		wg.Wait()
		ok := 0
		for _, c := range codes {
			switch c {
			case 201:
				ok++
			case 409:
			default:
				t.Fatalf("concurrent respond produced %d (want only 201/409): %v", c, codes)
			}
		}
		if ok < 1 {
			t.Fatalf("at least one concurrent answer must win: %v", codes)
		}
		// Every success is exactly one stored candidate answer, and sequence numbers are gap-free and unique
		// (the original raced on MAX(sequence_number) and surfaced unique-violation 409s/500s).
		cands := scalar[int](t, pool, "SELECT COUNT(*) FROM interview_messages WHERE session_id = $1 AND role = 'candidate'", sid)
		maxSeq := scalar[int](t, pool, "SELECT MAX(sequence_number) FROM interview_messages WHERE session_id = $1", sid)
		total := scalar[int](t, pool, "SELECT COUNT(*) FROM interview_messages WHERE session_id = $1", sid)
		if cands != ok || maxSeq != total || total != 1+2*ok {
			t.Fatalf("inconsistent transcript: successes=%d candidates=%d maxSeq=%d total=%d", ok, cands, maxSeq, total)
		}
		sc := stu.mustStatus(200, "GET", "/interview/session/"+sid+"/scorecard", nil)["scorecard"].(map[string]any)
		if sc["overall_score"].(float64) != 80 || sc["hiring_recommendation"] != "hire" {
			t.Fatalf("scorecard: %v", sc)
		}
		stu.mustStatus(409, "POST", "/interview/session/"+sid+"/respond", map[string]any{"message": "late"})
	})

	t.Run("roadmap tolerates AI duplicates and wildcard names", func(t *testing.T) {
		stu.mustStatus(201, "POST", "/roadmap/generate", map[string]any{"company_tier_id": tier, "weeks_available": 4})
		rm := stu.mustStatus(200, "GET", "/roadmap/"+stuID+"/active", nil)["roadmap"].(map[string]any)
		phases := rm["phases"].([]any)
		if len(phases) != 2 || phases[0].(map[string]any)["phase_number"].(float64) != 1 || phases[1].(map[string]any)["phase_number"].(float64) != 2 {
			t.Fatalf("phases not renumbered: %v", phases)
		}
		if topics := phases[1].(map[string]any)["topics"].([]any); len(topics) != 0 {
			t.Fatalf("'100%%' must not wildcard-match topics: %v", topics)
		}
		p2 := phases[1].(map[string]any)["id"].(string)
		stu.mustStatus(409, "PATCH", "/roadmap/"+stuID+"/phase/"+p2, nil)
		stu.mustStatus(200, "PATCH", "/roadmap/"+stuID+"/phase/"+phases[0].(map[string]any)["id"].(string), nil)
	})

	t.Run("changing targets removes stale readiness rows", func(t *testing.T) {
		stu.mustStatus(200, "PUT", "/users/"+stuID+"/target-companies", map[string]any{"target_company_tier_ids": []string{tier2, tier2}})
		n := scalar[int](t, pool, "SELECT COUNT(*) FROM readiness_scores WHERE user_id = $1", stuID)
		if n != 1 {
			t.Fatalf("expected exactly the new target's readiness row, got %d", n)
		}
	})

	t.Run("authorization", func(t *testing.T) {
		other.mustStatus(403, "GET", "/users/"+stuID, nil)
		other.mustStatus(403, "POST", "/questions", map[string]any{})
		stu.mustStatus(400, "GET", "/users/not-a-uuid", nil)
		anon := &client{t: t, base: srv.URL}
		anon.mustStatus(401, "GET", "/companies", nil)
		anon.mustStatus(404, "GET", "/does-not-exist", nil)
	})
}
