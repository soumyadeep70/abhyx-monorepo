# Porting notes (TypeScript backend -> `apps/api`)

Scope: every route, middleware, background job, migration and seed of the Node backend was ported.
This file lists where behaviour **intentionally differs**, what was **fixed**, and what was **not ported**.

## Not ported / replaced

| Original | Go version |
|---|---|
| `better-auth` library and its native `/api/auth/*` endpoints | Re-implemented on the same tables (`users`, `account`, `session`, `verification`): bcrypt credentials, DB-backed sessions with sliding expiry, bearer tokens (raw or HMAC-signed `token.sig`, and the `abhyx.session_token` cookie value; the old `better-auth.session_token` cookie name is still accepted). Existing users, password hashes and sessions keep working. The **native `/api/auth/*` surface is not exposed** (404); the SPA contract is `/api/v1/auth/*`, which is unchanged. If any client calls `/api/auth/*` directly, tell me and I'll add the specific endpoints. |
| `mock-ai-service/` (referenced by README/scripts but absent from the zip) | `cmd/mockai`, a deterministic implementation of the six endpoints the backend calls. |
| `getCompanyIntelligence` | The AI client method exists, but — as in the original — no route uses it. |

## Naming & configuration (monorepo rename)

The project is **Abhyx**; the service is `apps/api`, Go module `github.com/abhyx/abhyx/apps/api` (change it with
`grep -rl github.com/abhyx/abhyx/apps/api . | xargs sed -i 's#github.com/abhyx/abhyx/apps/api#<your/module/path>#g'`
if your repository path differs). Dead/legacy naming removed:

* `NODE_ENV` -> `APP_ENV`, `BETTER_AUTH_SECRET` -> `AUTH_SECRET` (old names still read as fallbacks, same secret value so
  issued tokens stay valid); `BETTER_AUTH_URL` removed (unused). Surrounding quotes in env values are stripped, so
  `NIGHTLY_JOB_CRON="0 2 * * *"` works in a shell, a dotenv file *and* `docker --env-file`.
* Docker image `abhyx-api`; start-up log line "Abhyx API listening". The Makefile was replaced by moon tasks (`moon.yml`).
* Migration `009_better_auth.sql` keeps its filename on purpose: it is recorded in `schema_migrations` of existing databases.

## Response-shape differences (all backwards compatible for JS clients)

* Postgres `NUMERIC`/`BIGINT` values (scores, probabilities, counts, ranks) are JSON **numbers**. `node-pg` returned
  them as strings (`"72.50"`).
* `DATE` columns (`last_active_date`, `activity_dates`, roadmap `target_date`) are `"YYYY-MM-DD"`. The original emitted
  timezone-shifted ISO timestamps built from a JS `Date`.
* Timestamps have microsecond precision (`2026-12-18T12:52:18.118617Z`) instead of milliseconds.
* Duplicate registration is **409** (what the original's docs/tests state); the better-auth object actually carries 422.

## Bugs fixed

**Security / authorization**
1. IDOR: any logged-in user could read another user's **code submission (incl. source)**, view/complete/abandon their
   **mock tests**, and respond to/complete/read the scorecard of their **interview sessions**. Now owner-or-admin (403).
2. Attempts and code submissions could be attached to any `mock_test_id` (someone else's, or a finished one). Now 403/409.
3. Resume PDFs (PII) were served by a public static route. `/uploads/*` is now admin-only with directory listing disabled.
4. Upload validation: real PDF magic-byte check (not just the client-supplied `Content-Type`); `target_company_tier_id` was never validated.
5. Inactive users could still log in (only later requests were blocked); login now refuses them.

**Correctness**
6. Judge0 status 13/14 mapped to `pending`, which let a submission with failing cases be graded **accepted**. Fixed, with a regression test.
7. `company_tier_id` was compared against `question_companies.company_id` (a tier id is never a company id), so company-aware
   question picking never matched. It now resolves the tier's company.
8. Aptitude answers were compared by `JSON.stringify`, so key order mattered. Now structural JSON equality.
9. Interview: `MAX(sequence_number)` was read outside the transaction → concurrent answers collided on a unique index.
   Now serialised under a session row lock; answering an already-answered question is a clean 409. Session + opening message,
   and session completion + scorecard, are each one transaction. AI follow-up that is blank falls back to the default question.
10. Scorecard: an HR round with no `hr_readiness` values scored the dimension as 0 and flagged it a weakness; it is now skipped.
11. Readiness: a stored previous score of `0` was treated as "no previous score", so every recompute re-called the AI.
12. Streaks were computed in JS from `Date.now()` against a DATE column (timezone/rounding fragile); now one atomic SQL upsert.
    The streak badges (`ten_day_streak`, `thirty_day_streak`) were implemented but **never invoked**; they now run after activity.
13. Roadmap: cache key ignored `weeks_available`/resume gaps/weak topics (stale roadmaps); AI phases with duplicate/missing
    numbers violated `UNIQUE(roadmap_id, phase_number)`; topic names matched with `ILIKE` so `%`/`_` acted as wildcards;
    any phase (even a pending one) could be completed. Now keyed on all inputs, renumbered, exact match, and only the active phase completes.
14. Registration + onboarding rows were two transactions (account could exist without streak/target rows). Now one.
15. Changing target companies left stale `readiness_scores` rows that polluted the leaderboard average; they are removed. Duplicate tier ids no longer 409.
16. Mock test with no matching questions left an orphan `in_progress` row (and returned 500); it now rolls back with 409.
    Completing/abandoning a finished test is a 409 instead of silently overwriting it.
17. AI output is validated at the boundary (scores 0–10 / 0–100, non-empty roadmap); out-of-range values were previously DB
    `CHECK` violations surfacing as unrelated 400s. They are now a 502 naming the AI call.
18. Malformed JSON body returned **500**; now 400. `target_date` is validated as `YYYY-MM-DD`. Empty `expected` test-case output
    is rejected at question creation (Judge0 treats it as "no comparison").
19. Non-admins could fetch deactivated questions; now 404 (admins still can). Deactivating is idempotent (204).
20. Background tasks previously used the request's lifecycle implicitly and were lost on shutdown; they are now detached, bounded and awaited.

## Left as-is (flag if you want them changed)

* Mock-test score averages only the attempted questions (unanswered ones don't count against the score).
* `GET /interview/session/{id}/scorecard` finalises the session (a GET with side effects) — kept for client compatibility.
* Rate limiter is in-process; streak "today" is the DB server's date; `DATABASE_SSL=true` encrypts without verifying the certificate.
* `ScoreToProbability` remains the original placeholder linear ramp (40→0%, 100→100%).

## Verification status

* `go vet` clean; 10 test files; **unit tests** for scoring, grading, answer equality, auth/sessions/tokens, middleware,
  validation, rate limiting, CORS, gzip, config, roadmap cache keys, interview scorecards.
* **Integration test** (real Postgres 16, real migrations + 372-question seed, fake AI/Judge0) passes repeatedly under `-race`.
* Manually smoke-tested every route group against a live server (including multipart resume upload with a real PDF, Judge0 and AI stubs).
* **Not done**: load/perf testing; running against your production data; a diff test against the live Node service
  (not available here) — I verified parity by reading each Node module against its Go counterpart.
* Dependencies resolve and build here via GitHub mirrors (sandbox has no access to `golang.org`). Run `go mod tidy` once
  on a normal network to produce `go.sum`, and commit it.
