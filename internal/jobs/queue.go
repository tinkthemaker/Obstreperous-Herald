// Package jobs provides Edition's SQLite-backed durable job queue.
//
// A claim is a single UPDATE ... RETURNING statement that picks the oldest
// runnable pending job and marks it running. Claims run on the write pool,
// whose one connection serializes writers, so several workers can drain the
// queue without running the same row twice. A job whose handler fails is
// retried with exponential backoff and dead-lettered after five attempts.
// Transient failures, such as an AI provider outage, are counted separately
// and retried for up to a week.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

// Job kinds consumed by Edition's background pipeline.
const (
	KindHydrate         = "hydrate"
	KindEmbed           = "embed"
	KindStoryCluster    = "story_cluster"
	KindClusterOverview = "cluster_overview"
	KindTopicAssign     = "topic_assign"
	KindTopicDiscover   = "topic_discover"
	KindTopicBackfill   = "topic_backfill"
	KindRankRefresh           = "rank_refresh"
	KindEditionGenerate       = "edition_generate"
	KindWeeklyEditionGenerate = "weekly_edition_generate"
	KindRetentionPrune        = "retention_prune"
	KindWebhookDeliver        = "webhook_deliver"
)

const (
	// maxAttempts is how many failed attempts a job gets before it is
	// dead-lettered with status 'failed'.
	maxAttempts = 5
	// retryBaseDelay is the first retry delay. It doubles after each failure.
	retryBaseDelay = time.Second
	// retryMaxDelay caps the exponential backoff.
	retryMaxDelay = time.Hour
	// transientBaseDelay is the first retry delay after a transient failure.
	transientBaseDelay = 30 * time.Second
	// transientRetryWindow is how long after creation a job keeps retrying
	// transient failures. It outlasts a weekly provider usage limit.
	transientRetryWindow = 7 * 24 * time.Hour
	// idlePollInterval is how long an idle worker waits before polling again.
	idlePollInterval = 50 * time.Millisecond
	// bookkeepingTimeout bounds status writes made after a handler returns, so
	// a canceled handler context cannot leave a claimed job stuck in 'running'.
	bookkeepingTimeout = 10 * time.Second
	// queueErrorBackoff is how long a worker waits after an infrastructure
	// error before polling again, so a transient database outage does not spin.
	queueErrorBackoff = time.Second
)

// Queue is a SQLite-backed job queue. It is safe for concurrent use.
type Queue struct {
	db *db.DB

	// now is the clock; tests replace it to simulate long outages.
	now func() time.Time

	mu       sync.RWMutex
	handlers map[string]func(ctx context.Context, payload []byte) error
	// held is a JSON array of kinds whose delayed jobs are not claimed.
	held string
}

// NewQueue returns a queue backed by d.
func NewQueue(d *db.DB) *Queue {
	return &Queue{
		db:       d,
		now:      func() time.Time { return time.Now().UTC() },
		handlers: make(map[string]func(ctx context.Context, payload []byte) error),
		held:     "[]",
	}
}

// Enqueue inserts a pending job. An empty dedupeKey is stored as SQL NULL, so
// it never collides with another job. A non-empty dedupeKey makes the insert
// idempotent, except that a dead-lettered job with the same key is replaced by
// the new one so a past failure cannot block the work forever.
func (q *Queue) Enqueue(ctx context.Context, kind, dedupeKey string, payload any) error {
	return q.enqueue(ctx, kind, dedupeKey, payload, true)
}

// EnqueueOnce is Enqueue without the revival: if any job with dedupeKey exists,
// even a failed one, it does nothing. Schedulers that offer the same
// time-bucketed key repeatedly use it so a job that failed for good stays
// failed until the next bucket.
func (q *Queue) EnqueueOnce(ctx context.Context, kind, dedupeKey string, payload any) error {
	return q.enqueue(ctx, kind, dedupeKey, payload, false)
}

func (q *Queue) enqueue(ctx context.Context, kind, dedupeKey string, payload any, reviveFailed bool) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal %s job payload: %w", kind, err)
	}
	now := db.FormatTime(q.now())
	_, err = q.db.Exec(ctx, `
		INSERT INTO jobs (kind, dedupe_key, payload, run_after, created_at)
		VALUES (?, NULLIF(?, ''), ?, ?, ?)
		ON CONFLICT (dedupe_key) DO UPDATE SET
			payload = excluded.payload, status = 'pending', attempts = 0, transient_attempts = 0,
			last_error = NULL, run_after = excluded.run_after, created_at = excluded.created_at
		WHERE jobs.status = 'failed' AND ?`, kind, dedupeKey, string(encoded), now, now, reviveFailed)
	if err != nil {
		return fmt.Errorf("enqueue %s job: %w", kind, err)
	}
	return nil
}

// Register installs the handler for a job kind, replacing any existing one.
// RunOnce treats a job kind with no handler as a handled failure.
func (q *Queue) Register(kind string, fn func(ctx context.Context, payload []byte) error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.handlers[kind] = fn
}

// handle looks up the handler registered for kind.
func (q *Queue) handle(kind string) (func(ctx context.Context, payload []byte) error, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	fn, ok := q.handlers[kind]
	return fn, ok
}

// claimedJob is one row claimed for execution.
type claimedJob struct {
	id      int64
	kind    string
	payload []byte
}

// HoldDelayed leaves jobs of kinds that have been through a transient failure
// waiting instead of running them. A process that cannot do the work uses it to
// keep them for one that can. Call it before the queue is shared.
func (q *Queue) HoldDelayed(kinds ...string) error {
	encoded, err := json.Marshal(append([]string{}, kinds...))
	if err != nil {
		return fmt.Errorf("marshal held job kinds: %w", err)
	}
	q.held = string(encoded)
	return nil
}

// claim marks the oldest runnable pending job running and returns it. The
// single UPDATE ... RETURNING statement is the whole claim: it executes on the
// write pool, whose single connection serializes claims, so two workers can
// never mark the same row running.
func (q *Queue) claim(ctx context.Context) (claimedJob, bool, error) {
	var (
		job     claimedJob
		payload []byte
	)
	err := q.db.WriteQueryRow(ctx, `
		UPDATE jobs
		SET status = 'running'
		WHERE id = (
			SELECT id FROM jobs
			WHERE status = 'pending' AND run_after <= ?
			  AND (transient_attempts = 0 OR kind NOT IN (SELECT value FROM json_each(?)))
			ORDER BY id
			LIMIT 1
		)
		RETURNING id, kind, payload`, db.FormatTime(q.now()), q.held).Scan(&job.id, &job.kind, &payload)
	if errors.Is(err, db.ErrNoRows) {
		return claimedJob{}, false, nil
	}
	if err != nil {
		return claimedJob{}, false, fmt.Errorf("claim pending job: %w", err)
	}
	job.payload = payload
	return job, true, nil
}

// RunOnce claims and runs at most one pending job. The bool reports whether a
// job was claimed. Handler failures are recorded on the job and reported as
// (true, nil); only claim or status-write infrastructure errors are returned.
// A failure while ctx is canceled means the server is stopping, so the job is
// released without counting an attempt.
func (q *Queue) RunOnce(ctx context.Context) (bool, error) {
	job, ok, err := q.claim(ctx)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	if err := q.execute(ctx, job); err != nil {
		return false, err
	}
	return true, nil
}

// execute runs a claimed job and records the outcome. Handler failures are
// recorded on the job; only status-write errors are returned.
func (q *Queue) execute(ctx context.Context, job claimedJob) error {
	if err := q.invoke(ctx, job); err != nil {
		bookkeepingCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
		defer cancel()
		if ctx.Err() != nil {
			return q.release(bookkeepingCtx, job.id)
		}
		return q.recordFailure(bookkeepingCtx, job.id, err)
	}

	bookkeepingCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
	defer cancel()
	return q.markDone(bookkeepingCtx, job.id)
}

// invoke calls the registered handler for job outside the claim transaction.
// Panics are recovered and returned as permanent errors so the worker keeps
// running and the job eventually dead-letters instead of looping forever.
func (q *Queue) invoke(ctx context.Context, job claimedJob) (err error) {
	fn, ok := q.handle(job.kind)
	if !ok {
		return fmt.Errorf("no handler registered for job kind %q", job.kind)
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("job handler panicked", "job_id", job.id, "kind", job.kind, "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("job handler panicked: %v", r)
		}
	}()
	return fn(ctx, job.payload)
}

// markDone records a successful job run.
func (q *Queue) markDone(ctx context.Context, id int64) error {
	if _, err := q.db.Exec(ctx, `UPDATE jobs SET status = 'done', last_error = NULL WHERE id = ?`, id); err != nil {
		return fmt.Errorf("mark job %d done: %w", id, err)
	}
	return nil
}

// release returns an interrupted job to 'pending' so the next start runs it.
func (q *Queue) release(ctx context.Context, id int64) error {
	if _, err := q.db.Exec(ctx, `UPDATE jobs SET status = 'pending' WHERE id = ?`, id); err != nil {
		return fmt.Errorf("release job %d: %w", id, err)
	}
	return nil
}

// recordFailure records a failed attempt. It reads, increments, and writes the
// attempt count in one write transaction: below maxAttempts the job returns to
// 'pending' with exponential backoff, and at maxAttempts it is dead-lettered
// as 'failed'. Transient failures use their own counter and are dead-lettered
// only once the job is also older than transientRetryWindow.
func (q *Queue) recordFailure(ctx context.Context, id int64, cause error) error {
	tx, err := q.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin record failure for job %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	var attempts, transientAttempts int64
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `
		SELECT attempts, transient_attempts, created_at FROM jobs WHERE id = ?`, id).
		Scan(&attempts, &transientAttempts, db.ScanTime(&createdAt)); err != nil {
		if errors.Is(err, db.ErrNoRows) {
			// The handler deleted its own job; there is nothing left to record.
			// Postgres' queue treated the missing row as a no-op too.
			return nil
		}
		return fmt.Errorf("read job %d attempts: %w", id, err)
	}

	now := q.now()
	var delay time.Duration
	var exhausted bool
	if model.IsTransient(cause) {
		delay = retryBackoff(transientBaseDelay, transientAttempts)
		transientAttempts++
		exhausted = transientAttempts >= maxAttempts && now.Sub(createdAt) >= transientRetryWindow
	} else {
		delay = retryBackoff(retryBaseDelay, attempts)
		attempts++
		exhausted = attempts >= maxAttempts
	}

	nextStatus := "pending"
	nextRunAfter := db.FormatTime(now.Add(delay))
	if exhausted {
		nextStatus = "failed"
		// Retention keeps a finished job for a while after run_after, so this
		// leaves time to revive it.
		nextRunAfter = db.FormatTime(now)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE jobs
		SET attempts = ?, transient_attempts = ?, last_error = ?, status = ?, run_after = ?
		WHERE id = ?`, attempts, transientAttempts, cause.Error(), nextStatus, nextRunAfter, id); err != nil {
		return fmt.Errorf("record failure for job %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit failure for job %d: %w", id, err)
	}
	return nil
}

// retryBackoff returns the delay before re-running a job that has already
// failed attempts times. The delay doubles from base per failure and stops
// growing at retryMaxDelay. The loop avoids shifting, so no overflow is
// possible.
func retryBackoff(base time.Duration, attempts int64) time.Duration {
	delay := base
	for i := int64(0); i < attempts && delay < retryMaxDelay; i++ {
		delay *= 2
	}
	if delay > retryMaxDelay {
		delay = retryMaxDelay
	}
	return delay
}

// Run drains the queue with workers concurrent goroutines. Jobs delayed by a
// transient failure become due first, because a restart is how an operator
// applies a new provider key. Jobs stranded in 'running' by a previous process
// are then released and run one at a time before the workers start, so if one
// of them kills the process again it is the only job left running and the only
// one charged an attempt. A transient infrastructure error backs off that
// worker instead of stopping the queue, and Run returns nil when ctx is
// canceled.
func (q *Queue) Run(ctx context.Context, workers int) error {
	if workers < 1 {
		workers = 1
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := q.resumeDelayed(ctx); err != nil {
		slog.Warn("job queue: resume delayed jobs", "error", err)
	}
	stale, requeued, err := q.recoverStale(ctx)
	if err != nil {
		slog.Warn("job queue: recover stale running jobs", "error", err)
	} else if stale > 0 {
		slog.Info("job queue: recovered stale running jobs", "count", stale, "requeued", len(requeued))
	}
	if err := q.runIsolated(ctx, requeued); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		slog.Warn("job queue: run recovered jobs", "error", err)
	}

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for {
				ran, err := q.RunOnce(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					slog.Warn("job queue: infrastructure error", "error", err)
					select {
					case <-ctx.Done():
						return
					case <-time.After(queueErrorBackoff):
					}
					continue
				}
				if ran {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(idlePollInterval):
				}
			}
		}()
	}
	wg.Wait()
	return nil
}

// resumeDelayed makes jobs that have been through a transient failure runnable
// now. It keeps their attempt counts.
func (q *Queue) resumeDelayed(ctx context.Context) error {
	now := db.FormatTime(q.now())
	if _, err := q.db.Exec(ctx, `
		UPDATE jobs SET run_after = ?
		WHERE status = 'pending' AND transient_attempts > 0 AND run_after > ?`, now, now); err != nil {
		return fmt.Errorf("resume delayed jobs: %w", err)
	}
	return nil
}

// PendingCount reports how many jobs are waiting to run.
func (q *Queue) PendingCount(ctx context.Context) (int64, error) {
	var count int64
	if err := q.db.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE status = 'pending'`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count pending jobs: %w", err)
	}
	return count, nil
}

// RecoverStaleRunning resets jobs stranded in 'running' by a crash or kill, so
// a fresh queue process runs them again, and returns how many rows it updated.
//
// A lone stranded job was the only work in flight when the process died, so
// the crash counts as one of its attempts and it is dead-lettered at
// maxAttempts. That catches crashes recover() cannot, such as an OOM kill.
// When several jobs are stranded, the culprit cannot be told apart from
// healthy jobs that happened to be running beside it, so none is charged; Run
// then executes them one at a time, and a repeat crash leaves only the culprit
// stranded.
func (q *Queue) RecoverStaleRunning(ctx context.Context) (int64, error) {
	stale, _, err := q.recoverStale(ctx)
	return stale, err
}

// recoverStale implements RecoverStaleRunning and also returns the IDs of the
// jobs it returned to 'pending', in ID order.
func (q *Queue) recoverStale(ctx context.Context) (int64, []int64, error) {
	tx, err := q.db.Begin(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("begin recover stale running jobs: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	type staleJob struct {
		id       int64
		attempts int64
	}
	rows, err := tx.Query(ctx, `SELECT id, attempts FROM jobs WHERE status = 'running' ORDER BY id`)
	if err != nil {
		return 0, nil, fmt.Errorf("query stale running jobs: %w", err)
	}
	var stale []staleJob
	for rows.Next() {
		var j staleJob
		if err := rows.Scan(&j.id, &j.attempts); err != nil {
			rows.Close()
			return 0, nil, fmt.Errorf("scan stale running job: %w", err)
		}
		stale = append(stale, j)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, nil, fmt.Errorf("iterate stale running jobs: %w", err)
	}
	rows.Close()
	if len(stale) == 0 {
		return 0, nil, nil
	}

	now := db.FormatTime(q.now())
	charge := len(stale) == 1
	requeued := make([]int64, 0, len(stale))
	for _, j := range stale {
		attempts := j.attempts
		if charge {
			attempts++
		}
		if attempts >= maxAttempts {
			if _, err := tx.Exec(ctx, `
				UPDATE jobs
				SET status = 'failed',
				    attempts = ?,
				    run_after = ?,
				    last_error = COALESCE(NULLIF(last_error, ''), 'job interrupted while running')
				WHERE id = ?`, attempts, now, j.id); err != nil {
				return 0, nil, fmt.Errorf("dead-letter stale running job %d: %w", j.id, err)
			}
			continue
		}
		if _, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'pending',
			    attempts = ?,
			    run_after = ?
			WHERE id = ?`, attempts, now, j.id); err != nil {
			return 0, nil, fmt.Errorf("requeue stale running job %d: %w", j.id, err)
		}
		requeued = append(requeued, j.id)
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, fmt.Errorf("commit recover stale running jobs: %w", err)
	}
	return int64(len(stale)), requeued, nil
}

// runIsolated runs the given jobs one at a time, in order, skipping any that
// are no longer runnable. Run uses it for jobs recovered after a crash, so
// only one of them is ever in 'running' while they are retried.
func (q *Queue) runIsolated(ctx context.Context, ids []int64) error {
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		job, ok, err := q.claimID(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := q.execute(ctx, job); err != nil {
			return err
		}
	}
	return nil
}

// claimID claims the job with the given ID if it is pending and runnable,
// under the same rules as claim.
func (q *Queue) claimID(ctx context.Context, id int64) (claimedJob, bool, error) {
	var (
		job     claimedJob
		payload []byte
	)
	err := q.db.WriteQueryRow(ctx, `
		UPDATE jobs
		SET status = 'running'
		WHERE id = ? AND status = 'pending' AND run_after <= ?
		  AND (transient_attempts = 0 OR kind NOT IN (SELECT value FROM json_each(?)))
		RETURNING id, kind, payload`, id, db.FormatTime(q.now()), q.held).Scan(&job.id, &job.kind, &payload)
	if errors.Is(err, db.ErrNoRows) {
		return claimedJob{}, false, nil
	}
	if err != nil {
		return claimedJob{}, false, fmt.Errorf("claim job %d: %w", id, err)
	}
	job.payload = payload
	return job, true, nil
}

// RetryFailed gives dead-lettered jobs a fresh start and returns how many it
// revived by kind. An empty kind selects every kind, kinds in except are left
// alone, and dryRun only counts. Jobs with the same kind and payload describe
// the same work, so only the newest failed one is revived, and none is if such
// a job is already waiting or running. The superseded failed jobs are deleted.
func (q *Queue) RetryFailed(ctx context.Context, kind string, dryRun bool, except ...string) (map[string]int64, error) {
	excluded, err := json.Marshal(append([]string{}, except...))
	if err != nil {
		return nil, fmt.Errorf("marshal excluded job kinds: %w", err)
	}
	args := []any{kind, kind, string(excluded)}

	tx, err := q.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin retry failed jobs: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	counts, err := countRetryable(ctx, tx, args)
	if err != nil {
		return nil, err
	}
	if dryRun {
		return counts, nil
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM jobs
		WHERE `+selectedFailedJobs+` AND NOT `+newestUnqueuedFailure, args...); err != nil {
		return nil, fmt.Errorf("delete superseded failed jobs: %w", err)
	}
	now := db.FormatTime(q.now())
	if _, err := tx.Exec(ctx, `
		UPDATE jobs
		SET status = 'pending', attempts = 0, transient_attempts = 0, last_error = NULL,
			run_after = ?, created_at = ?
		WHERE `+selectedFailedJobs, append([]any{now, now}, args...)...); err != nil {
		return nil, fmt.Errorf("revive failed jobs: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit retry failed jobs: %w", err)
	}
	return counts, nil
}

const (
	// selectedFailedJobs matches the failed jobs RetryFailed was asked about.
	// Its parameters are the kind twice and a JSON array of excluded kinds.
	selectedFailedJobs = `(status = 'failed' AND (? = '' OR kind = ?)
		AND kind NOT IN (SELECT value FROM json_each(?)))`
	// newestUnqueuedFailure matches the newest failed job for its work when no
	// waiting or running job already covers it.
	newestUnqueuedFailure = `(id IN (SELECT max(id) FROM jobs WHERE status = 'failed' GROUP BY kind, payload)
		AND NOT EXISTS (SELECT 1 FROM jobs active
			WHERE active.status IN ('pending', 'running')
			  AND active.kind = jobs.kind AND active.payload = jobs.payload))`
)

// countRetryable counts the failed jobs RetryFailed would revive by kind.
func countRetryable(ctx context.Context, tx db.DBTX, args []any) (map[string]int64, error) {
	rows, err := tx.Query(ctx, `
		SELECT kind, count(*) FROM jobs
		WHERE `+selectedFailedJobs+` AND `+newestUnqueuedFailure+`
		GROUP BY kind`, args...)
	if err != nil {
		return nil, fmt.Errorf("count failed jobs: %w", err)
	}
	defer rows.Close()
	counts := make(map[string]int64)
	for rows.Next() {
		var jobKind string
		var count int64
		if err := rows.Scan(&jobKind, &count); err != nil {
			return nil, fmt.Errorf("scan failed job count: %w", err)
		}
		counts[jobKind] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count failed jobs: %w", err)
	}
	return counts, nil
}

const (
	// DoneJobMaxAge is how long finished 'done' jobs are kept before cleanup.
	DoneJobMaxAge = 7 * 24 * time.Hour
	// FailedJobMaxAge is how long dead-lettered 'failed' jobs are kept before cleanup.
	FailedJobMaxAge = 30 * 24 * time.Hour
	// jobCleanupBatchSize caps how many finished jobs one DELETE statement removes
	// so cleaning a large backlog does not hold the single write connection long.
	jobCleanupBatchSize = 1000
)

// CleanupFinished deletes 'done' jobs older than DoneJobMaxAge and 'failed'
// jobs older than FailedJobMaxAge, measuring age from max(created_at, run_after).
// When dryRun is true it only returns how many rows match.
func CleanupFinished(ctx context.Context, d *db.DB, now time.Time, dryRun bool) (int, error) {
	nowUTC := now.UTC()
	doneCutoff := db.FormatTime(nowUTC.Add(-DoneJobMaxAge))
	failedCutoff := db.FormatTime(nowUTC.Add(-FailedJobMaxAge))

	if dryRun {
		var count int
		if err := d.QueryRow(ctx, `
			SELECT count(*) FROM jobs
			WHERE (status = 'done' AND max(created_at, run_after) < ?)
			   OR (status = 'failed' AND max(created_at, run_after) < ?)`,
			doneCutoff, failedCutoff).Scan(&count); err != nil {
			return 0, fmt.Errorf("count finished jobs for cleanup: %w", err)
		}
		return count, nil
	}

	total := 0
	for {
		res, err := d.Exec(ctx, `
			DELETE FROM jobs
			WHERE id IN (
				SELECT id FROM jobs
				WHERE (status = 'done' AND max(created_at, run_after) < ?)
				   OR (status = 'failed' AND max(created_at, run_after) < ?)
				ORDER BY id
				LIMIT ?
			)`, doneCutoff, failedCutoff, jobCleanupBatchSize)
		if err != nil {
			return total, fmt.Errorf("delete finished jobs batch: %w", err)
		}
		deleted, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("count deleted finished jobs: %w", err)
		}
		total += int(deleted)
		if deleted < jobCleanupBatchSize {
			return total, nil
		}
	}
}

// CleanupFinished deletes old finished jobs using the queue's database and clock.
func (q *Queue) CleanupFinished(ctx context.Context, dryRun bool) (int, error) {
	return CleanupFinished(ctx, q.db, q.now(), dryRun)
}
