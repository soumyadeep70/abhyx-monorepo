# Abhyx API (`apps/api`)

REST API for the Abhyx placement-preparation platform: Go 1.22, PostgreSQL 16, no ORM.
It lives in the Abhyx monorepo as the moon project **`api`** (`apps/api`) and is a self-contained Go module
(`github.com/abhyx/abhyx/apps/api`) with no code shared with other projects.

> Ported 1:1 from the original TypeScript/Express backend. See **[PORTING_NOTES.md](PORTING_NOTES.md)** for every
> deliberate difference and the bugs fixed along the way.

## Quick start (from the monorepo root)

```bash
cd apps/api && cp .env.example .env     # set DATABASE_URL and AUTH_SECRET (>= 32 chars)
go mod tidy                             # first time only: writes go.sum (commit it)

moon run api:migrate                    # schema (forward-only, advisory-locked, one tx per file)
moon run api:seed                       # reference data + 372-question bank (idempotent, one tx)
moon run api:create-admin -- admin@abhyx.dev 'a-strong-password' 'Admin'
moon run api:mock-ai                    # (separate terminal) deterministic stand-in for the AI service
moon run api:dev                        # the API, with .env loaded

curl localhost:8080/health
```

Every moon task is a thin wrapper over a plain Go command, so nothing here *requires* moon:
`set -a; . ./.env; set +a; go run ./cmd/api`.

## Developer environment

Go itself comes from moon's Go toolchain (proto installs the version pinned in the root `.prototools`); editor tools
(gopls, dlv, staticcheck, ...) come from `moon run api:setup-tools`; `moon run api:doctor` shows what your shell resolves.
Step-by-step (proto, moon, VS Code, `go.work`): [`../../monorepo-snippets/README.md`](../../monorepo-snippets/README.md#developer-environment-go-gopls-and-friends).

## moon tasks (`moon run api:<task>`)

| Task | What it does |
|---|---|
| `dev` | run the API (`go run ./cmd/api`, loads `.env`) |
| `mock-ai` | local AI-service stub on `:9000` |
| `migrate` · `migrate-status` · `seed` | database lifecycle |
| `create-admin` | create/promote an admin (`-- <email> <password> [name]`) |
| `fmt` · `vet` · `lint` | gofmt check (fails listing files), `go vet`, `golangci-lint` |
| `test` · `test-race` | unit tests (no external services) |
| `test-integration` | full-stack test on a throwaway DB; needs `TEST_DATABASE_URL` (a Postgres user that can `CREATE DATABASE`, pointed at the `postgres` db) |
| `check` | `fmt` + `vet` + `test` |
| `build` | `check`, then static binaries into `bin/` (cached) |
| `docker` | `docker build -t abhyx-api .` |
| `tidy` | `go mod tidy` |
| `doctor` | print the resolved `go`, `GOROOT`/`GOPATH`, and which editor tools are installed or MISSING |
| `setup-tools` | `go install` gopls, dlv, staticcheck, goimports, gotests, gomodifytags, impl, golangci-lint (versions in the task's `env:`) |

From the root: `moon run :check` (all projects) · `moon ci` · `moon run api:test-integration` with
`TEST_DATABASE_URL=postgres://user:pw@localhost:5432/postgres?sslmode=disable`.

Wiring into an existing workspace: see [`../../monorepo-snippets/README.md`](../../monorepo-snippets/README.md)
(project registration, Go toolchain pin, CI workflow, `.gitignore` entries).

## Architecture

Package-by-feature with a strict one-way dependency flow, wired in a single composition root.

```
cmd/
  api/            HTTP server (graceful shutdown; `api healthcheck` subcommand for Docker)
  migrate/        up | status | seed          create-admin/   bootstrap an admin
  mockai/         local stand-in for the AI microservice
internal/
  app/            composition root: builds every service, registers every route   <- the only place that wires things
  config/         env -> validated Config (only reader of os.Getenv)
  platform/       shared infrastructure, no business logic
    apperr/       error taxonomy (status + message + details)
    httpx/        JSON helpers, error envelope, middleware (recover, request-id, access log, security headers,
                  CORS, gzip, rate limit, uuid param validation)
    validate/     small request-validation collector (zod-`flatten()`-shaped errors)
    db/           pgx pool, Querier/Transactor, generic Select/One/Scalar helpers, slow-query tracer
    background/   panic-safe, bounded, shutdown-aware fire-and-forget runner
    cache/        ai_cache table wrapper        filestore/  upload storage interface (local disk impl)
  auth/ user/ company/ question/ assessment/ coding/ mocktest/ interview/
  resume/ roadmap/ readiness/ analytics/ leaderboard/ badge/ streak/ skillmap/
                  each feature: model + repository (SQL) + service (rules) + handler (HTTP)
  integrations/   aiclient/ (AI service)   judge0/ (code execution)   pdftext/ (PDF -> text)
  scheduler/      cron: nightly readiness recompute + 15-minute leaderboard refresh
  migrate/        SQL migration runner
db/               migrations/*.sql and seeds/*.sql, embedded into the binaries
```

Design rules:

* **Layering**: handler (HTTP, validation) -> service (rules, transactions) -> repository (SQL). Handlers never touch
  SQL; repositories never know about HTTP.
* **Dependencies are interfaces defined by the consumer** (`readiness.Recomputer`, `badge.Checker`, `streak.Recorder`,
  `judge0.Runner`, `aiclient.API`...), so services are unit-tested with small fakes.
* **Transactions are explicit**: repository methods take a `db.Querier` (pool *or* tx); services open `WithTx` around
  multi-step writes (attempt + streak, session + scorecard, ...).
* **Side effects never fail the request**: badge checks, readiness recompute and AI enrichment run through
  `background.Runner` (detached from request cancellation, time-bounded, panic-safe, awaited on shutdown).
* **One error envelope** `{ "error": { "message", "details?" } }`; Postgres integrity errors map to 4xx.
* **No ORM**: plain, reviewable SQL; rows scan into tagged structs.

## API

Base path `/api/v1` (configurable). Everything except `/auth/register|login|refresh|logout` needs
`Authorization: Bearer <token>` (the token returned by register/login; the signed `token.signature` form is also accepted).

| Area | Routes |
|---|---|
| Auth | `POST /auth/register` · `POST /auth/login` · `POST /auth/refresh` · `POST /auth/logout` · `GET /auth/me` |
| Users | `GET /users/{id}` · `GET\|PUT /users/{id}/target-companies` · `GET /users/{id}/activity` · `GET /users/{id}/badges` |
| Companies | `GET /companies` · `GET /companies/tiers/{tierId}` |
| Questions | `GET /questions` · `GET /questions/topics` · `GET /questions/{id}` · `POST /questions` *(admin)* · `DELETE /questions/{id}` *(admin)* |
| Assessment | `POST /assessment/submit` · `GET /assessment/next` · `GET /assessment/analytics/{userId}` |
| Coding | `GET /coding/problem/{id}` · `POST /coding/submit` · `GET /coding/submissions/{id}` · `GET /coding/submissions/user/{userId}` |
| Mock tests | `POST /mock-tests` · `GET /mock-tests/{id}` · `POST /mock-tests/{id}/complete\|abandon` · `GET /mock-tests/user/{userId}` |
| Interview | `POST /interview/session/start` · `POST /interview/session/{id}/respond` · `GET\|POST /interview/session/{id}/scorecard\|complete` · `GET /interview/sessions/user/{userId}` |
| Resume | `POST /resume/upload` (multipart `resume`, optional `target_company_tier_id`) · `GET /resume/user/{userId}` |
| Roadmap | `POST /roadmap/generate` · `GET /roadmap/{userId}/active` · `PATCH /roadmap/{userId}/phase/{id}` |
| Readiness | `GET /readiness/{userId}` · `POST /readiness/{userId}/recompute` · `GET /readiness/{userId}/tiers/{tierId}/history\|insights` |
| Analytics / Leaderboard | `GET /analytics/{userId}/dashboard` · `GET /leaderboard` · `POST /leaderboard/refresh` *(admin)* |
| Ops | `GET /health` · `GET /ready` (DB ping) · `GET /uploads/*` *(admin only)* |

## Configuration

All configuration is environment variables; see [`.env.example`](.env.example) (the single source of truth, with comments).
Renamed during the move into the monorepo, with the old names still accepted as fallbacks:

| New | Deprecated fallback |
|---|---|
| `APP_ENV` | `NODE_ENV` |
| `AUTH_SECRET` | `BETTER_AUTH_SECRET` |

`BETTER_AUTH_URL` is gone (nothing used it). Startup validates everything and reports *all* problems at once.

## Docker

The module is self-contained, so the build context is `apps/api`:

```bash
moon run api:docker                     # == docker build -t abhyx-api apps/api
docker run --rm --env-file apps/api/.env --entrypoint /app/migrate abhyx-api up
docker run -d  --env-file apps/api/.env -p 8080:8080 abhyx-api
```

Static, non-root, shell-less distroless image; `HEALTHCHECK` uses `api healthcheck`. Override `--entrypoint` for
`/app/migrate` and `/app/create-admin`. The Dockerfile runs `go mod tidy`, which is a no-op once `go.sum` is committed.

## Testing

* **Unit** (`moon run api:test`): scoring, grading, answer equality, auth/sessions/tokens, middleware, validation,
  rate limiting, CORS, gzip, config, roadmap cache keys, interview scorecards.
* **Integration** (`moon run api:test-integration`): creates a throwaway database, applies the real migrations and seeds,
  boots the full app with fake AI/Judge0 and exercises auth, grading, ownership rules, mock tests, concurrent interview
  answers, roadmap generation and target changes. Skipped when `TEST_DATABASE_URL` is unset.

## Debugging

* Logs: text in development, JSON in production (`LOG_LEVEL=debug` for more). Every response has `X-Request-Id`, repeated
  in the access-log line. Slow queries (>500 ms) log as `slow query`. Background failures log `background task failed`
  with a task name (`readiness-ai-insights`, `*-badges`, `*-readiness`, ...).
* Step debugger: `dlv debug ./cmd/api` (or a VS Code `go` launch config with `envFile: .env`).
* 429 on auth routes: 20 requests / 15 min / IP shared by register, login and refresh. 502 on submit/upload/interview:
  Judge0 or the AI service is down or returned out-of-range values (the message names the call).

## Operating notes

* **Rate limiting is per process** (in-memory fixed windows). With several replicas, enforce limits at the gateway or move
  to a shared store.
* **Resume files live on local disk** (`UPLOAD_DIR`). Mount a volume, or implement `filestore.Store` for S3/GCS.
* Set `TRUSTED_PROXY_HOPS` to the number of proxies in front of the API (`0` if none).
* Streak "today" is the database server's `CURRENT_DATE`.
* moon note: keep any flag containing `=` (e.g. `-count=1`) in a task's `args:` list; moon splits it inside a `command:` string.
* Config targets moon **2.x** (`layer`, `preset: server`, `project.title`). On moon 1.x use `type`, `options.persistent: true`
  and `project.name`.
