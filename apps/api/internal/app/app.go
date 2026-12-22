// Package app is the composition root: it builds every repository, service
// and handler, wires them together, and returns the HTTP handler. Nothing
// else in the codebase constructs another package's dependencies.
package app

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/analytics"
	"github.com/abhyx/abhyx/apps/api/internal/assessment"
	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/badge"
	"github.com/abhyx/abhyx/apps/api/internal/coding"
	"github.com/abhyx/abhyx/apps/api/internal/company"
	"github.com/abhyx/abhyx/apps/api/internal/config"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/aiclient"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/judge0"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/pdftext"
	"github.com/abhyx/abhyx/apps/api/internal/interview"
	"github.com/abhyx/abhyx/apps/api/internal/leaderboard"
	"github.com/abhyx/abhyx/apps/api/internal/mocktest"
	"github.com/abhyx/abhyx/apps/api/internal/platform/background"
	"github.com/abhyx/abhyx/apps/api/internal/platform/cache"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/filestore"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/question"
	"github.com/abhyx/abhyx/apps/api/internal/readiness"
	"github.com/abhyx/abhyx/apps/api/internal/resume"
	"github.com/abhyx/abhyx/apps/api/internal/roadmap"
	"github.com/abhyx/abhyx/apps/api/internal/scheduler"
	"github.com/abhyx/abhyx/apps/api/internal/streak"
	"github.com/abhyx/abhyx/apps/api/internal/user"
)

// Overrides let tests (and alternative deployments) replace external systems.
type Overrides struct {
	AI        aiclient.API
	Judge     judge0.Runner
	Extractor pdftext.Extractor
	Files     filestore.Store
	// SyncBackground runs side effects inline (deterministic tests).
	SyncBackground bool
}

// App is the assembled service.
type App struct {
	Handler   http.Handler
	BG        *background.Pool // nil when SyncBackground is set
	Scheduler *scheduler.Scheduler
	limiters  []*httpx.RateLimiter
}

// StartBackground launches the rate-limiter sweeper (and cron when enabled).
func (a *App) StartBackground(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	for _, l := range a.limiters {
		go l.Sweep(ctx)
	}
	if !cfg.EnableCron {
		log.Info("cron disabled (set ENABLE_CRON=true to enable)")
		return nil
	}
	return a.Scheduler.Start(cfg.NightlyJobCron)
}

// New wires the application.
func New(cfg config.Config, log *slog.Logger, pool db.DB, ov Overrides) (*App, error) {
	// ---- infrastructure ----
	var bg background.Runner
	var bgPool *background.Pool
	if ov.SyncBackground {
		bg = background.Inline{Log: log}
	} else {
		bgPool = background.New(log, 2*time.Minute, 8)
		bg = bgPool
	}
	ai := ov.AI
	if ai == nil {
		ai = aiclient.New(cfg.AIBaseURL, cfg.AIAPIKey, cfg.AITimeout, log)
	}
	judge := ov.Judge
	if judge == nil {
		judge = judge0.New(judge0.Options{BaseURL: cfg.Judge0BaseURL, APIKey: cfg.Judge0APIKey, APIHost: cfg.Judge0APIHost,
			PollInterval: cfg.Judge0PollInterval, PollAttempts: cfg.Judge0PollAttempts})
	}
	extractor := ov.Extractor
	if extractor == nil {
		extractor = pdftext.Default{}
	}
	files := ov.Files
	if files == nil {
		files = filestore.Local{Root: cfg.UploadDir, Subdir: "resumes"}
	}
	aiCache := cache.Store{DB: pool}

	// ---- services (leaves first) ----
	authSvc := auth.NewService(pool, log, auth.Options{
		Secret: cfg.AuthSecret, SessionTTL: cfg.SessionExpiresIn, UpdateAge: cfg.SessionUpdateAge, BcryptCost: cfg.BcryptCost})
	badges := badge.NewService(pool)
	streaks := streak.Pg{}
	readinessSvc := readiness.NewService(pool, ai, aiCache, bg, cfg.ReadinessCacheTTL, log)
	questionSvc := question.NewService(pool)
	roadmapSvc := roadmap.NewService(pool, ai, aiCache, cfg.RoadmapCacheTTL)
	userSvc := user.NewService(pool)
	assessSvc := assessment.NewService(assessment.Deps{DB: pool, AI: ai, Cache: aiCache, Streak: streaks, Badges: badges,
		Readiness: readinessSvc, Questions: questionSvc, BG: bg, WeakTTL: cfg.WeakTopicCacheTTL, Log: log})
	codingSvc := coding.NewService(coding.Deps{DB: pool, Judge: judge, Streak: streaks, Badges: badges, Readiness: readinessSvc,
		Questions: questionSvc, BG: bg})
	mockSvc := mocktest.NewService(pool, badges, readinessSvc, bg)
	interviewSvc := interview.NewService(interview.Deps{DB: pool, AI: ai, Streak: streaks, Badges: badges, Readiness: readinessSvc, BG: bg, Log: log})
	resumeSvc := resume.NewService(resume.Deps{DB: pool, AI: ai, Extractor: extractor, Files: files, Badges: badges,
		Readiness: readinessSvc, Roadmaps: roadmapSvc, BG: bg, Log: log})
	boardSvc := leaderboard.NewService(pool)
	analyticsSvc := analytics.NewService(pool, readinessSvc, assessSvc, userSvc)

	// ---- http ----
	globalLimiter := httpx.NewRateLimiter(httpx.RateLimitOptions{Limit: 300, Window: time.Minute, TrustedHops: cfg.TrustedProxyHops})
	authLimiter := httpx.NewRateLimiter(httpx.RateLimitOptions{Limit: 20, Window: 15 * time.Minute, TrustedHops: cfg.TrustedProxyHops,
		Reject: func(w http.ResponseWriter, _ *http.Request) {
			httpx.WriteMessage(w, http.StatusTooManyRequests, "Too many auth attempts, please try again later")
		}})

	mux := http.NewServeMux()
	rt := &router{mux: mux, base: strings.TrimRight(cfg.APIBasePath, "/")}
	requireAuth := auth.RequireAuth(authSvc)
	admin := auth.RequireRole(auth.RoleAdmin)
	uuid := httpx.UUIDParams
	selfOrAdmin := auth.SelfOrAdmin("userId")
	limited := authLimiter.Middleware()

	authH := auth.NewHandler(authSvc, cfg.TrustedProxyHops)
	rt.handle("POST /auth/register", authH.Register, limited)
	rt.handle("POST /auth/login", authH.Login, limited)
	rt.handle("POST /auth/refresh", authH.Refresh, limited)
	rt.handle("POST /auth/logout", authH.Logout)
	rt.handle("GET /auth/me", authH.Me, requireAuth)

	userH := user.NewHandler(userSvc)
	rt.handle("GET /users/{userId}", userH.GetProfile, requireAuth, uuid("userId"), selfOrAdmin)
	rt.handle("GET /users/{userId}/target-companies", userH.GetTargets, requireAuth, uuid("userId"), selfOrAdmin)
	rt.handle("PUT /users/{userId}/target-companies", userH.PutTargets, requireAuth, uuid("userId"), selfOrAdmin)
	rt.handle("GET /users/{userId}/activity", userH.GetActivity, requireAuth, uuid("userId"), selfOrAdmin)
	badgeH := badge.NewHandler(badges)
	rt.handle("GET /users/{userId}/badges", badgeH.List, requireAuth, uuid("userId"), selfOrAdmin)

	companyH := company.NewHandler(pool)
	rt.handle("GET /companies", companyH.List, requireAuth)
	rt.handle("GET /companies/tiers/{tierId}", companyH.Tier, requireAuth, uuid("tierId"))

	qH := question.NewHandler(questionSvc)
	rt.handle("GET /questions/topics", qH.Topics, requireAuth)
	rt.handle("GET /questions", qH.List, requireAuth)
	rt.handle("GET /questions/{questionId}", qH.Get, requireAuth, uuid("questionId"))
	rt.handle("POST /questions", qH.Create, requireAuth, admin)
	rt.handle("DELETE /questions/{questionId}", qH.Deactivate, requireAuth, admin, uuid("questionId"))

	aH := assessment.NewHandler(assessSvc)
	rt.handle("POST /assessment/submit", aH.Submit, requireAuth)
	rt.handle("GET /assessment/next", aH.Next, requireAuth)
	rt.handle("GET /assessment/analytics/{userId}", aH.Analytics, requireAuth, uuid("userId"), selfOrAdmin)

	cH := coding.NewHandler(codingSvc)
	rt.handle("GET /coding/problem/{questionId}", cH.Problem, requireAuth, uuid("questionId"))
	rt.handle("POST /coding/submit", cH.Submit, requireAuth)
	rt.handle("GET /coding/submissions/{submissionId}", cH.GetSubmission, requireAuth, uuid("submissionId"))
	rt.handle("GET /coding/submissions/user/{userId}", cH.ListSubmissions, requireAuth, uuid("userId"), selfOrAdmin)

	mH := mocktest.NewHandler(mockSvc)
	rt.handle("POST /mock-tests", mH.Start, requireAuth)
	rt.handle("GET /mock-tests/user/{userId}", mH.List, requireAuth, uuid("userId"), selfOrAdmin)
	rt.handle("GET /mock-tests/{mockTestId}", mH.Get, requireAuth, uuid("mockTestId"))
	rt.handle("POST /mock-tests/{mockTestId}/complete", mH.Complete, requireAuth, uuid("mockTestId"))
	rt.handle("POST /mock-tests/{mockTestId}/abandon", mH.Abandon, requireAuth, uuid("mockTestId"))

	iH := interview.NewHandler(interviewSvc)
	rt.handle("POST /interview/session/start", iH.Start, requireAuth)
	rt.handle("POST /interview/session/{sessionId}/respond", iH.Respond, requireAuth, uuid("sessionId"))
	rt.handle("GET /interview/session/{sessionId}/scorecard", iH.Scorecard, requireAuth, uuid("sessionId"))
	rt.handle("POST /interview/session/{sessionId}/complete", iH.Complete, requireAuth, uuid("sessionId"))
	rt.handle("GET /interview/sessions/user/{userId}", iH.List, requireAuth, uuid("userId"), selfOrAdmin)

	rH := resume.NewHandler(resumeSvc, cfg.MaxResumeUploadBytes)
	rt.handle("POST /resume/upload", rH.Upload, requireAuth)
	rt.handle("GET /resume/user/{userId}", rH.List, requireAuth, uuid("userId"), selfOrAdmin)

	rmH := roadmap.NewHandler(roadmapSvc)
	rt.handle("POST /roadmap/generate", rmH.Generate, requireAuth)
	rt.handle("GET /roadmap/{userId}/active", rmH.Active, requireAuth, uuid("userId"), selfOrAdmin)
	rt.handle("PATCH /roadmap/{userId}/phase/{id}", rmH.CompletePhase, requireAuth, uuid("userId", "id"), selfOrAdmin)

	rdH := readiness.NewHandler(readinessSvc)
	rt.handle("GET /readiness/{userId}", rdH.Get, requireAuth, uuid("userId"), selfOrAdmin)
	rt.handle("POST /readiness/{userId}/recompute", rdH.Recompute, requireAuth, uuid("userId"), selfOrAdmin)
	rt.handle("GET /readiness/{userId}/tiers/{tierId}/history", rdH.History, requireAuth, uuid("userId", "tierId"), selfOrAdmin)
	rt.handle("GET /readiness/{userId}/tiers/{tierId}/insights", rdH.Insights, requireAuth, uuid("userId", "tierId"), selfOrAdmin)

	anH := analytics.NewHandler(analyticsSvc)
	rt.handle("GET /analytics/{userId}/dashboard", anH.Dashboard, requireAuth, uuid("userId"), selfOrAdmin)

	lbH := leaderboard.NewHandler(boardSvc)
	rt.handle("GET /leaderboard", lbH.Get, requireAuth)
	rt.handle("POST /leaderboard/refresh", lbH.Refresh, requireAuth, admin)

	// Resume PDFs contain PII. The original served them statically to anyone;
	// they are now admin-only (and directory listings are disabled).
	uploads := http.StripPrefix("/uploads/", http.FileServer(noListingFS{http.Dir(cfg.UploadDir)}))
	mux.Handle("GET /uploads/", httpx.Chain(uploads, requireAuth, admin))

	mux.Handle("GET /health", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpx.OK(w, map[string]any{"status": "ok", "env": cfg.Env, "timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z")})
	}))
	mux.Handle("GET /ready", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "SELECT 1"); err != nil {
			httpx.WriteMessage(w, http.StatusServiceUnavailable, "Database not ready")
			return
		}
		httpx.OK(w, map[string]string{"status": "ready"})
	}))

	// Unmatched routes (including 405s) get the JSON 404 envelope, as Express did.
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" {
			httpx.NotFound(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})

	handler := httpx.Chain(root,
		httpx.Recover(),
		httpx.RequestID(),
		httpx.AccessLog(log, "/health", "/ready"),
		httpx.SecureHeaders(),
		httpx.CORS(cfg.CORSOrigins, cfg.AllowAnyOrigin()),
		httpx.StripTrailingSlash(),
		globalLimiter.Middleware(),
		httpx.Gzip(),
	)

	return &App{
		Handler:   handler,
		BG:        bgPool,
		Scheduler: scheduler.New(log, readinessSvc, readinessSvc, boardSvc),
		limiters:  []*httpx.RateLimiter{globalLimiter, authLimiter},
	}, nil
}

type router struct {
	mux  *http.ServeMux
	base string
}

// handle registers "METHOD /path" under the API base path with middleware
// (outermost first) around a failable handler.
func (r *router) handle(pattern string, h httpx.HandlerFunc, mws ...httpx.Middleware) {
	method, path, _ := strings.Cut(pattern, " ")
	r.mux.Handle(method+" "+r.base+path, httpx.Chain(h, mws...))
}

// noListingFS refuses to list directories.
type noListingFS struct{ fs http.FileSystem }

func (n noListingFS) Open(name string) (http.File, error) {
	f, err := n.fs.Open(filepath.Clean(name))
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if st.IsDir() {
		_ = f.Close()
		return nil, os.ErrNotExist
	}
	return f, nil
}
