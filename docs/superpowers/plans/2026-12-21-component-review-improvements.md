# Component Review Improvements Implementation Plan

> **For agentic workers:** Implement one task per pull request, in order unless a task says otherwise. Steps use checkbox (`- [ ]`) syntax for tracking.

**Status:** Proposed, awaiting review. No code in this plan has been written yet.

**Goal:** Stop the job queue from permanently losing work, remove or replace the few components that no longer earn their place, and fix the slowest paths found in a review of `main` at `d62c948` (v2026.12.19).

**Approach:** Keep the architecture. SQLite, FTS5, the in-process vector index, the hand-written job queue, and the AI client all stay. The changes are targeted fixes inside those components, plus consolidation of logic that exists in more than one copy.

## Decisions needed from reviewers

1. **Retry window (Task 2).** The plan retries AI provider outages for up to 7 days, which is long enough for a weekly usage limit to reset. Is that the right limit?
2. **Failed job retention (Task 4).** The plan keeps finished jobs for 7 days and failed jobs for 30. Is 30 days long enough to notice and retry them?
3. **`pg2sqlite`.** It is the only code that uses `pgx` and `pgvector-go`. Does anyone still need to migrate from Postgres? If not, it can be deleted in a follow-up. This plan leaves it alone.

## What the review found

"Measured" means reproduced with a throwaway test or benchmark on synthetic data, on a 20-core Windows machine. "Read" means established from the code and not reproduced.

| # | Finding | Evidence | Task |
|---|---|---|---|
| 1 | A failing job is abandoned after 5 attempts, about 15 seconds. The failed row keeps its unique `dedupe_key`, so enqueueing the same job again silently does nothing. | Measured: failed at 15.1s, then re-enqueued after recovery with 0 successful runs | 2 |
| 2 | Embedding backfill later embeds affected articles but does not queue clustering or topic assignment. They stay ungrouped until someone runs `edition recluster`. | Read: `internal/clustering/embed.go`, `EmbedArchiveBatch` | 2 |
| 3 | No Go code calls `recover()`. A panic in a job or feed poll stops the server, and `RecoverStaleRunning` re-queues the job without counting the attempt, so it can crash again on every start. | Read | 3 |
| 4 | Completed jobs are deleted only by retention, which is off by default. | Read | 4 |
| 5 | `/api/health` reports pending jobs but not failed ones. | Read | 4 |
| 6 | `@tanstack/react-query` is installed and its provider is mounted, but no query or mutation uses it. | Read | 5 |
| 7 | The rank score formula exists in four places. The Front Page and offline copies omit the followed-sharer boost, so their order can differ from the online stream. | Read | 6 |
| 8 | `web/public/sw.js` reimplements the offline sync code by hand and has drifted. After a full sync it does not remove deleted saved articles from offline storage. | Read | 7 |
| 9 | Rank refresh compares every unread article with every vote and recomputes vector norms each time. It can be queued every 30 seconds. | Measured: 2.3s for 4,000 unread articles and 500 votes | 8 |
| 10 | The mixed streams load every matching story cluster for each page. | Measured: about 110ms (unread) and 220ms (all) with 40,000 articles and 10,000 clusters | 9 |
| 11 | The web app ships as one 592 kB script (168 kB gzipped), and `readerStore.ts` is about 2,700 lines. | Measured | 10 |
| 12 | Page responses have no Content-Security-Policy. Feed HTML is already sanitized on the server and the client, so this would be an additional layer. | Read | 11 |
| 13 | CI builds only the marketing site. The backend, race, and frontend suites run only when someone runs them locally. | Read: `.github/workflows/pages.yml` | 1 |

## Global constraints

- Keep `CGO_ENABLED=0` release builds, one binary, and one SQLite file. Add no external services.
- Do not edit existing migrations. New schema goes in `internal/db/migrations/010_*.sql`.
- Never delete articles, saved items, or feedback as a side effect of these changes.
- Enqueue jobs only after the surrounding write transaction commits, because there is one write connection.
- `/api/health` is public. Expose counts only, never error text, URLs, or payloads.
- Each user-facing change adds a dated `CHANGELOG.md` entry in the format `AGENTS.md` requires.
- Each bug fix starts with a test that fails on current `main`.

## Review focus

1. **Backfill must not stall.** `liveJobCount` counts every pending job. Once a job can wait days for a retry, one delayed job would block embedding backfill for that whole time. Task 2 must change this count in the same PR.
2. **Retries must not multiply cost.** Only provider failures get the long window. Invalid model output and missing articles keep the 5-attempt limit, so a bad prompt cannot spend tokens for days.
3. **The service worker is hard to recall once deployed.** Task 7 must keep the `/sw.js` URL, database name and version, cache names, and message format unchanged.
4. **Ranking changes are visible.** Task 6 deliberately changes Front Page and offline order for stories shared by followed accounts. Task 8 must not change any order.

## Order

| Phase | Tasks | Why |
|---|---|---|
| 1. Safety net and lost work | 1, 2, 3, 4 | Fixes the only findings that lose data or stop the server |
| 2. Remove and consolidate | 5, 6, 7 | Task 7 follows Task 6 so the shared worker includes the new sync field |
| 3. Performance and hardening | 8, 9, 10, 11, 12 | Independent of each other |

---

### Task 1: Run the existing test suites in CI

**Files:** Create `.github/workflows/ci.yml`

- [ ] Run on pull requests and pushes to `main` with `permissions: contents: read`, and pin actions by commit SHA as `pages.yml` does.
- [ ] Backend job on Linux: `go vet ./...` and `go test -race -count=1 ./...`.
- [ ] Frontend job on Node 22: `npm ci`, `typecheck`, `test -- --run`, and `build`.
- [ ] Embedded build job: build `web/dist`, then `CGO_ENABLED=0 go build -tags embed ./cmd/edition`.

**Done when:** all three jobs pass on `main`. The race suite could not run on the review machine because it has no C compiler, so fix anything it reports before starting Task 2.

### Task 2: Survive AI provider outages

**Files:** Create `internal/db/migrations/010_job_retries.sql`. Modify `internal/jobs/queue.go`, `internal/lunaroute/client.go`, `internal/model/model.go`, `internal/app/app.go`, `cmd/edition/main.go`, `internal/cli/spec.go`, and their tests.

**Design**

- Add `transient_attempts INTEGER NOT NULL DEFAULT 0` to `jobs`.
- Add a transient error type in `internal/model` that handlers can return through normal `%w` wrapping. The AI client uses it for connection failures, timeouts, HTTP 401, 402, 403, 408, 429, and 5xx, and exhausted quotas. Access errors are included because an operator can fix them.
- Transient failures increment `transient_attempts`, not `attempts`. The delay starts at 30 seconds, doubles to a 1-hour cap, and stops 7 days after `created_at`.
- All other failures keep the current 5 attempts and short backoff.
- If the server is shutting down when a handler fails, return the job to `pending` without counting an attempt.
- `Enqueue` revives a job with the same `dedupe_key` only when its status is `failed`: reset both counters, `last_error`, `created_at`, `run_after`, and the payload. Pending, running, and done jobs remain untouched.

**Steps**

- [ ] Write failing tests: a 20-second outage followed by recovery completes the job; enqueueing over a failed job runs it; enqueueing over a done job does not; a permanent error still fails after 5 attempts; shutdown does not consume an attempt. Use an injected clock so the tests do not sleep.
- [ ] Write client tests that classify each status code above, plus HTTP 400 as permanent and caller cancellation as not transient.
- [ ] Implement the migration, error type, queue policy, and revival.
- [ ] Change `liveJobCount` to count only running jobs and pending jobs whose `run_after` has passed. Test that a delayed job does not block backfill.
- [ ] Add a local `edition retry-jobs [--kind KIND] [--dry-run]` command that revives failed jobs. This recovers articles already affected on existing installs.
- [ ] Document the command in `README.md` and add a changelog entry.

**Done when:** an article whose embed, clustering, or topic job fails during an outage is grouped after the provider returns, with no manual step.

### Task 3: Contain panics in background work

**Files:** Modify `internal/jobs/queue.go`, `internal/feeds/poller.go`, and their tests.

- [ ] Write failing tests: a panicking handler records a failure while the worker continues with the next job; a panicking feed poll records an error on that feed while other feeds still update.
- [ ] Recover inside `Queue.invoke`. Log the stack, and return a permanent error so the job stops after 5 attempts.
- [ ] Recover inside each poll goroutine and call `recordPollFailure`, so the normal feed backoff applies.
- [ ] Make `RecoverStaleRunning` increment `attempts` and mark the job `failed` at the limit. This covers crashes that `recover()` cannot catch, such as running out of memory. Update `TestRecoverStaleRunningResetsStrandedJobs` to match.

**Done when:** a job that always crashes the process is abandoned after 5 starts, and one bad feed cannot stop the server.

### Task 4: Clean up finished jobs and report failed ones

**Files:** Modify `internal/jobs/queue.go`, `internal/app/app.go`, `internal/service/retention.go`, `internal/service/feeds.go`, `internal/model/model.go`, `web/src/api/types.ts`, and their tests.

- [ ] Delete `done` jobs after 7 days and `failed` jobs after 30, at startup and then daily, whether or not retention is enabled.
- [ ] Delete in batches of 1,000 so the first cleanup of an old database does not hold the write connection.
- [ ] Make `edition prune` use the same function and limits, including in `--dry-run`.
- [ ] Add `failed_jobs` and `delayed_jobs` counts to `/api/health`. Keep the meaning of `pending_jobs` unchanged.

**Done when:** a default install deletes old job rows and does not delete articles, and health shows a non-zero count after a job fails.

### Task 5: Remove unused code

**Files:** Modify `web/package.json`, `web/package-lock.json`, `web/src/main.tsx`, and `PRODUCT.md`. Delete `internal/model/deps_anchor.go`.

- [ ] Remove `@tanstack/react-query` and its provider.
- [ ] Delete `deps_anchor.go`, run `go mod tidy`, and confirm that no direct dependency is lost.
- [ ] Correct `PRODUCT.md`, which says X and Threads link imports are not built. They ship through the Feedback integration.

**Done when:** all suites and the embedded build pass with no behavior change.

### Task 6: Use one ranking formula everywhere

**Files:** Create `internal/ranking/score.go` and `internal/ranking/testdata/scores.json`. Modify `internal/ranking/ranker.go`, `internal/service/stream.go`, `internal/service/sync.go`, `internal/clustering/edition.go`, `internal/model/model.go`, `web/src/api/types.ts`, `web/src/lib/localStream.ts`, and their tests.

- [ ] Move the formula to one exported function in `internal/ranking`, which imports only `internal/db`, so `service` and `clustering` can both use it without a cycle.
- [ ] Load followed-sharer counts when ranking Front Page stories.
- [ ] Add `followed_sharer_count` to synced articles and clusters. Treat a missing value as 0 so existing offline data still works.
- [ ] Extend delta sync to include articles and clusters whose sharer count changed. Today it ignores backlink attachments and attachments made directly to a cluster.
- [ ] Test Go and TypeScript against the same `scores.json` cases: affinity outside the range -1 to 1, future dates, zero feeds, and 0, 1, and many sharers.

**Done when:** both languages match the shared cases to 1e-9, and the same stories sort identically online, offline, and as Front Page candidates.

### Task 7: Build the service worker from the shared sync code

**Files:** Create `web/src/sw.ts` and `web/vite.sw.config.ts`. Modify `web/package.json`, `web/tsconfig.json`, and `web/src/lib/sw.test.ts`. Delete `web/public/sw.js`.

- [ ] Write a failing test: a full snapshot that omits a deleted saved article removes it from offline storage when the service worker applies it.
- [ ] Move routing, caching, and share handling to `sw.ts` unchanged. Replace the copied outbox and snapshot functions with `runSyncCycle` and `createIndexedDBOfflineStore`.
- [ ] Build it separately after the main build, as one classic script at `dist/sw.js` with `emptyOutDir: false`. A shared build could split common code into a chunk that a classic worker cannot import.
- [ ] Confirm that `sw.js` stays out of `precache-manifest.json` and is still served with `Cache-Control: no-cache`.
- [ ] Run the existing service worker tests against the built file.
- [ ] Test in a browser: upgrade from the current release, load offline, replay queued changes, share a URL, and sync in the background.

**Done when:** only one implementation of outbox replay and snapshot handling remains, and an existing install upgrades without losing queued changes.

### Task 8: Speed up rank refresh

**Files:** Modify `internal/db/vectors.go`, `internal/ranking/ranker.go`, and their tests.

- [ ] Add a benchmark with 4,000 unread articles, 500 votes, and 1,024 dimensions.
- [ ] Normalize each article and vote vector once when loaded, then compare them with a `float32` dot product. Keep the current result of 0 for empty, mismatched, zero, NaN, and infinite vectors.

In a prototype of the comparison step alone, 2 million comparisons dropped from 2.47s to 0.35s, with a maximum difference of 6e-8.

**Done when:** the full refresh benchmark takes less than 0.8s on the review machine (currently 2.3s), and scores match the current ones to 1e-6.

### Task 9: Limit cluster loading in mixed streams

**Files:** Modify `internal/service/stream.go` and `internal/service/stream_test.go`.

- [ ] Apply `streamCandidateLimit` to clusters, newest first, as `loadArticleEntries` already does for articles. The minimum stays at 2,000.
- [ ] Test that chronological paging over more than 2,000 clusters returns every story once and in order.
- [ ] Test that ranked results are unchanged when fewer than 2,000 clusters match.

**Tradeoff:** with more than 2,000 matching clusters, an old cluster with a high affinity score may not appear on the first ranked pages. Standalone articles already work this way.

**Done when:** on the 40,000-article fixture, the first page of the "all" stream takes less than half its current 220ms.

### Task 10: Load less JavaScript up front and split the reader store

Use two PRs so the refactor can be reviewed separately.

**Files:** Modify `web/src/App.tsx`, `web/src/state/readerStore.ts`, and their tests. Create focused modules under `web/src/state/`.

- [ ] PR A: load Settings and the topic manager with `React.lazy`. Confirm that their chunks are in the precache manifest and open offline.
- [ ] PR A: handle a chunk that no longer exists because the server was upgraded while the tab was open. Offer a reload instead of a blank screen.
- [ ] PR B: move auth, editions, mutations, and mark-all-read out of `readerStore.ts`. Keep the `ReaderStore` interface and do not edit existing test assertions.

**Done when:** the initial script is below Vite's 500 kB warning, and existing store tests pass without assertion changes.

### Task 11: Add a Content-Security-Policy

**Files:** Modify `internal/api/respond.go` and `internal/api/respond_test.go`.

- [ ] Send the policy with `index.html` and `sw.js`. Start from `default-src 'self'`, `object-src 'none'`, `base-uri 'none'`, and `frame-ancestors 'none'`.
- [ ] Allow the inline theme script by hash, computed from the embedded `index.html` at startup so the two cannot get out of step.
- [ ] Allow Google Fonts, which `index.html` loads today, and images from any HTTP or HTTPS source, which feeds need.
- [ ] Allow HTTP and HTTPS in `connect-src`. The sync worker and service worker fetch feed images, and those requests are governed by `connect-src`.
- [ ] Browser-test themes, fonts, feed images, offline sync, passkeys, single sign-on, and sharing with no policy violations in the console.

**Done when:** an injected inline script does not run, and every flow above still works.

### Task 12: Routine dependency updates

- [ ] Update `gofeed` to 1.7.0, `modernc.org/sqlite` to 1.64.0, `goldmark` to 1.8.8, the `golang.org/x` modules, and the npm packages with minor or patch updates.
- [ ] Re-run `govulncheck` and `npm audit`. On 2026-12-21, npm reported no vulnerabilities, and `govulncheck` found none that Edition's code calls.
- [ ] Leave TypeScript 7, Vite 8, `@vitejs/plugin-react` 6, and `@testing-library/jest-dom` 8 for separate PRs.

---

## Verification for every task

```bash
go vet ./...
go test -race -count=1 ./...
npm --prefix web run typecheck
npm --prefix web test -- --run
npm --prefix web run build
CGO_ENABLED=0 go build -tags embed -o edition ./cmd/edition
```

On Windows, five Go tests and one frontend test already fail at `d62c948` because of path, permission, and symlink differences. Use the Linux CI results from Task 1 as the reference.

## Components reviewed and kept

- **Vector index:** scans 100,000 vectors of 1,024 dimensions in about 6ms, before exact reranking. A vector database would add a service without a visible gain.
- **Job queue:** claiming a job takes about 3.5ms with 50,000 pending. Its problems are in retry policy, not design.
- **SQLite and FTS5:** the review found no limit that would justify a separate database or search service.
- **AI client:** small, tested, and already supports LunaRoute and Ollama. Task 2 only adds error classification.

## Out of scope

- Fixing the six existing test failures on Windows.
- Tightening access to the CLI token file on Windows, where the `0600` file mode has no effect.
- Removing `pg2sqlite`, pending the decision above.
