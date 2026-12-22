package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
)

// queueTestPayload is a simple JSON payload used to prove round-tripping and
// to label jobs so handlers can identify which row they ran.
type queueTestPayload struct {
	Label string `json:"label"`
	Value int    `json:"value,omitempty"`
}

// testContext returns a bounded context so a wedged queue fails the test
// instead of hanging until the suite timeout.
func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func mustEnqueue(t *testing.T, q *Queue, ctx context.Context, kind, dedupeKey string, payload any) {
	t.Helper()
	if err := q.Enqueue(ctx, kind, dedupeKey, payload); err != nil {
		t.Fatalf("Enqueue(%q, dedupe %q): %v", kind, dedupeKey, err)
	}
}

// TestEnqueueDedupePayloadAndPendingCount covers dedupe-key conflicts, NULL
// dedupe keys, payload round-tripping, and PendingCount.
func TestEnqueueDedupePayloadAndPendingCount(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	first := queueTestPayload{Label: "article-1", Value: 42}
	mustEnqueue(t, q, ctx, KindEmbed, "article:1", first)
	// A conflicting dedupe key is ignored, even with a different payload.
	mustEnqueue(t, q, ctx, KindEmbed, "article:1", queueTestPayload{Label: "duplicate", Value: 99})
	// Empty dedupe keys store NULL and never conflict with each other.
	mustEnqueue(t, q, ctx, KindEmbed, "", queueTestPayload{Label: "no-dedupe-1", Value: 1})
	mustEnqueue(t, q, ctx, KindHydrate, "", queueTestPayload{Label: "no-dedupe-2", Value: 2})

	pending, err := q.PendingCount(ctx)
	if err != nil {
		t.Fatalf("PendingCount: %v", err)
	}
	if pending != 3 {
		t.Fatalf("PendingCount = %d, want 3", pending)
	}

	var withKey int64
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE dedupe_key = 'article:1'`).Scan(&withKey); err != nil {
		t.Fatalf("count rows with dedupe key: %v", err)
	}
	if withKey != 1 {
		t.Fatalf("rows with dedupe_key 'article:1' = %d, want 1", withKey)
	}

	var nullKey int64
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE dedupe_key IS NULL`).Scan(&nullKey); err != nil {
		t.Fatalf("count rows with NULL dedupe key: %v", err)
	}
	if nullKey != 2 {
		t.Fatalf("rows with NULL dedupe_key = %d, want 2", nullKey)
	}

	var raw string
	if err := d.QueryRow(ctx, `SELECT payload FROM jobs WHERE dedupe_key = 'article:1'`).Scan(&raw); err != nil {
		t.Fatalf("read payload: %v", err)
	}
	var got queueTestPayload
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal payload %s: %v", raw, err)
	}
	if got != first {
		t.Fatalf("payload round-trip = %+v, want %+v", got, first)
	}

	// Only pending rows count.
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'done' WHERE id = (SELECT min(id) FROM jobs WHERE dedupe_key IS NULL)`); err != nil {
		t.Fatalf("mark one job done: %v", err)
	}
	pending, err = q.PendingCount(ctx)
	if err != nil {
		t.Fatalf("PendingCount after done row: %v", err)
	}
	if pending != 2 {
		t.Fatalf("PendingCount after done row = %d, want 2", pending)
	}
}

// TestRunOnceSuccessAndNoPendingJob covers the success path and the empty
// queue path, including the handler receiving the exact stored payload.
func TestRunOnceSuccessAndNoPendingJob(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	want := queueTestPayload{Label: "hydrate-1", Value: 7}
	received := make(chan queueTestPayload, 1)
	q.Register(KindHydrate, func(ctx context.Context, payload []byte) error {
		var got queueTestPayload
		if err := json.Unmarshal(payload, &got); err != nil {
			return fmt.Errorf("unmarshal handler payload: %w", err)
		}
		received <- got
		return nil
	})
	mustEnqueue(t, q, ctx, KindHydrate, "", want)

	ran, err := q.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if !ran {
		t.Fatal("RunOnce = false, want true for a pending job")
	}
	select {
	case got := <-received:
		if got != want {
			t.Fatalf("handler payload = %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler was not invoked")
	}

	var status string
	var lastErrorNull bool
	if err := d.QueryRow(ctx, `SELECT status, last_error IS NULL FROM jobs`).Scan(&status, &lastErrorNull); err != nil {
		t.Fatalf("read finished job: %v", err)
	}
	if status != "done" {
		t.Fatalf("job status = %q, want done", status)
	}
	if !lastErrorNull {
		t.Fatal("job last_error is not NULL after success")
	}

	ran, err = q.RunOnce(ctx)
	if err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}
	if ran {
		t.Fatal("second RunOnce = true, want false with no pending job")
	}
}

// TestRunOnceUnknownKindRecorded proves a job without a handler is recorded as
// a handled failure instead of silently disappearing or being retried forever.
func TestRunOnceUnknownKindRecorded(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	mustEnqueue(t, q, ctx, "kind_without_handler", "", queueTestPayload{Label: "orphan"})

	ran, err := q.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if !ran {
		t.Fatal("RunOnce = false, want true for a pending job")
	}

	var attempts int
	var status, lastError string
	if err := d.QueryRow(ctx, `SELECT attempts, status, COALESCE(last_error, '') FROM jobs`).Scan(&attempts, &status, &lastError); err != nil {
		t.Fatalf("read failed job: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if status != "pending" {
		t.Fatalf("status = %q, want pending after first failure", status)
	}
	if !strings.Contains(lastError, "no handler") || !strings.Contains(lastError, "kind_without_handler") {
		t.Fatalf("last_error = %q, want a descriptive no-handler error", lastError)
	}
}

// TestConcurrentSkipLockedClaims proves two workers claim distinct jobs rather
// than blocking or double-running one job. SQLite serializes the claiming
// UPDATE statements on the single write connection, so each caller must mark a
// different row running.
func TestConcurrentSkipLockedClaims(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	labels := []string{"concurrent-a", "concurrent-b"}
	for _, label := range labels {
		mustEnqueue(t, q, ctx, KindEmbed, "", queueTestPayload{Label: label})
	}

	// Map each payload label to its real database id so handlers can record
	// exactly which queue rows ran.
	idByLabel := make(map[string]int64, len(labels))
	rows, err := d.Query(ctx, `SELECT id, payload FROM jobs`)
	if err != nil {
		t.Fatalf("query job ids: %v", err)
	}
	for rows.Next() {
		var (
			id      int64
			payload []byte
		)
		if err := rows.Scan(&id, &payload); err != nil {
			rows.Close()
			t.Fatalf("scan job id: %v", err)
		}
		var p queueTestPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			rows.Close()
			t.Fatalf("unmarshal payload %s: %v", payload, err)
		}
		idByLabel[p.Label] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate job ids: %v", err)
	}
	if len(idByLabel) != len(labels) {
		t.Fatalf("found %d job ids for %d labels", len(idByLabel), len(labels))
	}

	var (
		mu       sync.Mutex
		executed = make(map[int64]int)
	)
	started := make(chan struct{}, len(labels))
	release := make(chan struct{})
	q.Register(KindEmbed, func(ctx context.Context, payload []byte) error {
		var p queueTestPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return fmt.Errorf("unmarshal handler payload: %w", err)
		}
		mu.Lock()
		executed[idByLabel[p.Label]]++
		mu.Unlock()
		started <- struct{}{}
		<-release
		return nil
	})

	type runResult struct {
		ran bool
		err error
	}
	results := make(chan runResult, len(labels))
	for range labels {
		go func() {
			ran, err := q.RunOnce(ctx)
			results <- runResult{ran: ran, err: err}
		}()
	}

	bothStarted := true
	for range labels {
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			bothStarted = false
		}
		if !bothStarted {
			break
		}
	}
	close(release)
	if !bothStarted {
		t.Fatal("both jobs did not run concurrently; the second claim did not mark a distinct row running")
	}

	for range labels {
		select {
		case res := <-results:
			if res.err != nil {
				t.Fatalf("concurrent RunOnce: %v", res.err)
			}
			if !res.ran {
				t.Fatal("concurrent RunOnce = false, want true")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("concurrent RunOnce did not finish")
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(executed) != len(labels) {
		t.Fatalf("executed %d distinct jobs, want %d: %v", len(executed), len(labels), executed)
	}
	for id, times := range executed {
		if times != 1 {
			t.Fatalf("job %d executed %d times, want 1", id, times)
		}
	}

	var done int64
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE status = 'done'`).Scan(&done); err != nil {
		t.Fatalf("count done jobs: %v", err)
	}
	if done != int64(len(labels)) {
		t.Fatalf("done jobs = %d, want %d", done, len(labels))
	}
}

// TestRetryBackoffAndDeadLetter covers failure recording, exponential backoff,
// the fifth-attempt dead letter, and that dead-lettered jobs never run again.
func TestRetryBackoffAndDeadLetter(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	var calls atomic.Int32
	q.Register(KindEmbed, func(ctx context.Context, payload []byte) error {
		calls.Add(1)
		return errors.New("boom: embedding provider unavailable")
	})
	mustEnqueue(t, q, ctx, KindEmbed, "", queueTestPayload{Label: "retry-me"})

	var id int64
	if err := d.QueryRow(ctx, `SELECT id FROM jobs`).Scan(&id); err != nil {
		t.Fatalf("read job id: %v", err)
	}

	for attempt := 1; attempt <= 4; attempt++ {
		ran, err := q.RunOnce(ctx)
		if err != nil {
			t.Fatalf("attempt %d RunOnce: %v", attempt, err)
		}
		if !ran {
			t.Fatalf("attempt %d RunOnce = false, want true", attempt)
		}

		var (
			attempts   int
			status     string
			lastError  string
			runAfterUp bool
		)
		if err := d.QueryRow(ctx,
			`SELECT attempts, status, COALESCE(last_error, ''), run_after > ? FROM jobs WHERE id = ?`, db.Now(), id,
		).Scan(&attempts, &status, &lastError, &runAfterUp); err != nil {
			t.Fatalf("read job after attempt %d: %v", attempt, err)
		}
		if attempts != attempt {
			t.Fatalf("attempts after attempt %d = %d, want %d", attempt, attempts, attempt)
		}
		if status != "pending" {
			t.Fatalf("status after attempt %d = %q, want pending", attempt, status)
		}
		if !strings.Contains(lastError, "boom") {
			t.Fatalf("last_error after attempt %d = %q, want handler error", attempt, lastError)
		}
		if !runAfterUp {
			t.Fatalf("run_after after attempt %d is not in the future", attempt)
		}

		if attempt <= 2 {
			var runAfter time.Time
			if err := d.QueryRow(ctx, `SELECT run_after FROM jobs WHERE id = ?`, id).Scan(db.ScanTime(&runAfter)); err != nil {
				t.Fatalf("read backoff delay after attempt %d: %v", attempt, err)
			}
			delay := time.Until(runAfter).Seconds()
			if attempt == 1 && (delay < 0.5 || delay > 1.5) {
				t.Fatalf("first retry delay = %.2fs, want about 1s", delay)
			}
			if attempt == 2 && delay < 1.5 {
				t.Fatalf("second retry delay = %.2fs, want about 2s (exponential backoff)", delay)
			}
		}

		// Release the backoff so the next attempt is claimable immediately.
		if _, err := d.Exec(ctx, `UPDATE jobs SET run_after = ? WHERE id = ?`, db.Now(), id); err != nil {
			t.Fatalf("force run_after after attempt %d: %v", attempt, err)
		}
	}

	ran, err := q.RunOnce(ctx)
	if err != nil {
		t.Fatalf("fifth attempt RunOnce: %v", err)
	}
	if !ran {
		t.Fatal("fifth attempt RunOnce = false, want true")
	}

	var attempts int
	var status, lastError string
	if err := d.QueryRow(ctx, `SELECT attempts, status, COALESCE(last_error, '') FROM jobs WHERE id = ?`, id).Scan(&attempts, &status, &lastError); err != nil {
		t.Fatalf("read dead-lettered job: %v", err)
	}
	if attempts != 5 {
		t.Fatalf("attempts = %d, want 5", attempts)
	}
	if status != "failed" {
		t.Fatalf("status = %q, want failed after fifth failure", status)
	}
	if !strings.Contains(lastError, "boom") {
		t.Fatalf("last_error = %q, want handler error", lastError)
	}

	// A dead-lettered job must not run again even if its run_after is forced back.
	if _, err := d.Exec(ctx, `UPDATE jobs SET run_after = ? WHERE id = ?`, db.Now(), id); err != nil {
		t.Fatalf("force run_after on failed job: %v", err)
	}
	ran, err = q.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce after dead letter: %v", err)
	}
	if ran {
		t.Fatal("RunOnce = true after dead letter, want false")
	}
	if got := calls.Load(); got != 5 {
		t.Fatalf("handler calls = %d, want 5", got)
	}
}

// TestRunWorkersProcessAllAndStopOnCancel covers the worker pool draining a
// backlog exactly once each and shutting down cleanly on context cancellation.
func TestRunWorkersProcessAllAndStopOnCancel(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	const jobCount = 6
	for i := 0; i < jobCount; i++ {
		mustEnqueue(t, q, ctx, KindHydrate, "", queueTestPayload{Label: fmt.Sprintf("worker-job-%d", i), Value: i})
	}

	var (
		mu   sync.Mutex
		seen = make(map[string]int)
	)
	done := make(chan string, jobCount)
	q.Register(KindHydrate, func(ctx context.Context, payload []byte) error {
		var p queueTestPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return fmt.Errorf("unmarshal handler payload: %w", err)
		}
		mu.Lock()
		seen[p.Label]++
		mu.Unlock()
		done <- p.Label
		return nil
	})

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	runErr := make(chan error, 1)
	go func() {
		runErr <- q.Run(runCtx, 3)
	}()

	completed := make(map[string]int, jobCount)
	timeout := time.After(20 * time.Second)
	for i := 0; i < jobCount; i++ {
		select {
		case label := <-done:
			completed[label]++
		case <-timeout:
			t.Fatalf("only %d of %d jobs completed before timeout", i, jobCount)
		}
	}
	stop()

	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned error after cancellation: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}

	for i := 0; i < jobCount; i++ {
		label := fmt.Sprintf("worker-job-%d", i)
		if completed[label] != 1 {
			t.Fatalf("handler completed %q %d times, want 1", label, completed[label])
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != jobCount {
		t.Fatalf("handled %d distinct jobs, want %d: %v", len(seen), jobCount, seen)
	}
	for label, times := range seen {
		if times != 1 {
			t.Fatalf("handler saw %q %d times, want 1", label, times)
		}
	}

	var doneRows int64
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE status = 'done'`).Scan(&doneRows); err != nil {
		t.Fatalf("count done jobs: %v", err)
	}
	if doneRows != jobCount {
		t.Fatalf("done jobs = %d, want %d", doneRows, jobCount)
	}
}

// TestRecoverStaleRunningResetsStrandedJobs proves a job stranded in
// 'running' by a crash returns to the queue, while finished jobs stay put.
func TestRecoverStaleRunningResetsStrandedJobs(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	for _, label := range []string{"stranded", "done", "failed"} {
		mustEnqueue(t, q, ctx, KindHydrate, "recover-"+label, queueTestPayload{Label: label})
	}
	if _, err := d.Exec(ctx, `
		UPDATE jobs SET status = 'running', run_after = ?
		WHERE dedupe_key = 'recover-stranded'`, db.FormatTime(time.Now().UTC().Add(time.Hour))); err != nil {
		t.Fatalf("mark job running: %v", err)
	}
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'done' WHERE dedupe_key = 'recover-done'`); err != nil {
		t.Fatalf("mark job done: %v", err)
	}
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'failed' WHERE dedupe_key = 'recover-failed'`); err != nil {
		t.Fatalf("mark job failed: %v", err)
	}

	recovered, err := q.RecoverStaleRunning(ctx)
	if err != nil {
		t.Fatalf("RecoverStaleRunning: %v", err)
	}
	if recovered != 1 {
		t.Fatalf("RecoverStaleRunning = %d, want 1", recovered)
	}

	var (
		status   string
		attempts int
		runnable bool
	)
	if err := d.QueryRow(ctx, `
		SELECT status, attempts, run_after <= ? FROM jobs WHERE dedupe_key = 'recover-stranded'`, db.Now(),
	).Scan(&status, &attempts, &runnable); err != nil {
		t.Fatalf("read recovered job: %v", err)
	}
	if status != "pending" {
		t.Errorf("recovered job status = %q, want pending", status)
	}
	if attempts != 1 {
		t.Errorf("recovered job attempts = %d, want 1", attempts)
	}
	if !runnable {
		t.Error("recovered job run_after is in the future, want it runnable now")
	}

	for key, want := range map[string]string{"recover-done": "done", "recover-failed": "failed"} {
		if err := d.QueryRow(ctx, `SELECT status FROM jobs WHERE dedupe_key = ?`, key).Scan(&status); err != nil {
			t.Fatalf("read %s job: %v", key, err)
		}
		if status != want {
			t.Errorf("%s job status = %q, want %q", key, status, want)
		}
	}
}

// TestRecoverStaleRunningDeadLettersAtMaxAttempts proves a job that was
// running alone when the process died, as after an OOM kill or SIGKILL that
// recover() cannot catch, has the crash counted as an attempt and is
// dead-lettered at attempt 5.
func TestRecoverStaleRunningDeadLettersAtMaxAttempts(t *testing.T) {
	cases := []struct {
		name         string
		attempts     int
		lastError    any
		wantStatus   string
		wantAttempts int
		wantError    string
	}{
		{name: "retry", attempts: 3, lastError: nil, wantStatus: "pending", wantAttempts: 4, wantError: ""},
		{name: "dead-empty", attempts: 4, lastError: "", wantStatus: "failed", wantAttempts: 5, wantError: "job interrupted while running"},
		{name: "dead-existing", attempts: 4, lastError: "prior crash detail", wantStatus: "failed", wantAttempts: 5, wantError: "prior crash detail"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := db.NewTestDB(t)
			q := NewQueue(d)
			ctx := testContext(t)

			mustEnqueue(t, q, ctx, KindHydrate, "recover-"+tc.name, queueTestPayload{Label: tc.name})
			if _, err := d.Exec(ctx, `
				UPDATE jobs SET status = 'running', attempts = ?, last_error = ?`, tc.attempts, tc.lastError); err != nil {
				t.Fatalf("seed running job: %v", err)
			}

			recovered, err := q.RecoverStaleRunning(ctx)
			if err != nil {
				t.Fatalf("RecoverStaleRunning: %v", err)
			}
			if recovered != 1 {
				t.Fatalf("RecoverStaleRunning = %d, want 1", recovered)
			}

			var (
				status    string
				attempts  int
				lastError string
			)
			if err := d.QueryRow(ctx, `
				SELECT status, attempts, COALESCE(last_error, '') FROM jobs`,
			).Scan(&status, &attempts, &lastError); err != nil {
				t.Fatalf("read job: %v", err)
			}
			if status != tc.wantStatus || attempts != tc.wantAttempts || lastError != tc.wantError {
				t.Errorf("job = (status=%q, attempts=%d, last_error=%q), want (%q, %d, %q)",
					status, attempts, lastError, tc.wantStatus, tc.wantAttempts, tc.wantError)
			}
		})
	}
}

// TestRecoverStaleRunningDoesNotChargeSeveralJobs proves that when several
// jobs were running at the crash, none is charged an attempt, because the
// healthy ones cannot be told apart from the one that killed the process.
func TestRecoverStaleRunningDoesNotChargeSeveralJobs(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	for _, key := range []string{"several-a", "several-b"} {
		mustEnqueue(t, q, ctx, KindHydrate, key, queueTestPayload{Label: key})
	}
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'running', attempts = 4`); err != nil {
		t.Fatalf("seed running jobs: %v", err)
	}

	recovered, requeued, err := q.recoverStale(ctx)
	if err != nil {
		t.Fatalf("recoverStale: %v", err)
	}
	if recovered != 2 || len(requeued) != 2 {
		t.Fatalf("recoverStale = (%d, %v), want 2 recovered and 2 requeued", recovered, requeued)
	}

	var pendingAtFour int
	if err := d.QueryRow(ctx, `
		SELECT count(*) FROM jobs WHERE status = 'pending' AND attempts = 4 AND run_after <= ?`, db.Now(),
	).Scan(&pendingAtFour); err != nil {
		t.Fatalf("count requeued jobs: %v", err)
	}
	if pendingAtFour != 2 {
		t.Fatalf("runnable pending jobs still at 4 attempts = %d, want 2", pendingAtFour)
	}
}

// TestRecoverStaleRunningIsolatesCrashLoop proves a job that kills the process
// every time it runs is dead-lettered after 5 crashes while a healthy job that
// was running beside it at the first crash keeps all of its attempts.
func TestRecoverStaleRunningIsolatesCrashLoop(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	mustEnqueue(t, q, ctx, KindHydrate, "crash-fatal", queueTestPayload{Label: "fatal"})
	mustEnqueue(t, q, ctx, KindHydrate, "crash-healthy", queueTestPayload{Label: "healthy"})

	var fatalID, healthyID int64
	if err := d.QueryRow(ctx, `SELECT id FROM jobs WHERE dedupe_key = 'crash-fatal'`).Scan(&fatalID); err != nil {
		t.Fatalf("read fatal id: %v", err)
	}
	if err := d.QueryRow(ctx, `SELECT id FROM jobs WHERE dedupe_key = 'crash-healthy'`).Scan(&healthyID); err != nil {
		t.Fatalf("read healthy id: %v", err)
	}

	// The first crash happens while both jobs are running.
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'running'`); err != nil {
		t.Fatalf("seed running jobs: %v", err)
	}
	_, requeued, err := q.recoverStale(ctx)
	if err != nil {
		t.Fatalf("first recoverStale: %v", err)
	}
	if len(requeued) != 2 || requeued[0] != fatalID || requeued[1] != healthyID {
		t.Fatalf("first recoverStale requeued %v, want [%d %d]", requeued, fatalID, healthyID)
	}

	// Each restart runs the recovered jobs one at a time, so the fatal job is
	// the only one running when the process dies again.
	for crash := 1; crash <= maxAttempts; crash++ {
		job, ok, err := q.claimID(ctx, fatalID)
		if err != nil {
			t.Fatalf("crash %d claimID: %v", crash, err)
		}
		if !ok || job.id != fatalID {
			t.Fatalf("crash %d claimID = (%d, %v), want fatal job %d", crash, job.id, ok, fatalID)
		}
		recovered, _, err := q.recoverStale(ctx)
		if err != nil {
			t.Fatalf("crash %d recoverStale: %v", crash, err)
		}
		if recovered != 1 {
			t.Fatalf("crash %d recoverStale = %d, want 1", crash, recovered)
		}
	}

	var (
		status    string
		attempts  int
		lastError string
	)
	if err := d.QueryRow(ctx, `
		SELECT status, attempts, COALESCE(last_error, '') FROM jobs WHERE id = ?`, fatalID,
	).Scan(&status, &attempts, &lastError); err != nil {
		t.Fatalf("read fatal job: %v", err)
	}
	if status != "failed" || attempts != maxAttempts || lastError != "job interrupted while running" {
		t.Fatalf("fatal job = (status=%q, attempts=%d, last_error=%q), want (\"failed\", %d, \"job interrupted while running\")",
			status, attempts, lastError, maxAttempts)
	}
	if _, ok, err := q.claimID(ctx, fatalID); err != nil || ok {
		t.Fatalf("claimID on dead-lettered job = (%v, %v), want not claimed", ok, err)
	}

	var ranHealthy atomic.Bool
	q.Register(KindHydrate, func(ctx context.Context, payload []byte) error {
		var p queueTestPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		if p.Label != "healthy" {
			return fmt.Errorf("unexpected job payload: %+v", p)
		}
		ranHealthy.Store(true)
		return nil
	})
	ran, err := q.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if !ran || !ranHealthy.Load() {
		t.Fatalf("expected healthy job to run (ran=%v, ranHealthy=%v)", ran, ranHealthy.Load())
	}
	if err := d.QueryRow(ctx, `SELECT status, attempts FROM jobs WHERE id = ?`, healthyID).Scan(&status, &attempts); err != nil {
		t.Fatalf("read healthy job: %v", err)
	}
	if status != "done" || attempts != 0 {
		t.Fatalf("healthy job = (status=%q, attempts=%d), want (\"done\", 0)", status, attempts)
	}
}

// TestRunExecutesRecoveredJobsOneAtATime proves Run executes jobs stranded by
// a crash one at a time, in ID order, before its workers claim anything else.
func TestRunExecutesRecoveredJobsOneAtATime(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	baseCtx := testContext(t)
	ctx, cancel := context.WithCancel(baseCtx)
	defer cancel()

	for _, label := range []string{"stale-1", "stale-2", "stale-3"} {
		mustEnqueue(t, q, ctx, KindHydrate, label, queueTestPayload{Label: label})
	}
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'running'`); err != nil {
		t.Fatalf("seed running jobs: %v", err)
	}
	mustEnqueue(t, q, ctx, KindHydrate, "fresh", queueTestPayload{Label: "fresh"})

	var (
		mu          sync.Mutex
		order       []string
		inFlight    int
		maxInFlight int
	)
	done := make(chan struct{})
	q.Register(KindHydrate, func(ctx context.Context, payload []byte) error {
		var p queueTestPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return err
		}
		mu.Lock()
		order = append(order, p.Label)
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		inFlight--
		finished := len(order) == 4 && inFlight == 0
		mu.Unlock()
		if finished {
			close(done)
		}
		return nil
	})

	runErr := make(chan error, 1)
	go func() { runErr <- q.Run(ctx, 4) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for jobs to run")
	}
	cancel()
	if err := <-runErr; err != nil {
		t.Fatalf("Run: %v", err)
	}

	want := []string{"stale-1", "stale-2", "stale-3", "fresh"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("run order = %v, want %v", order, want)
	}
	if maxInFlight != 1 {
		t.Fatalf("max jobs in flight = %d, want 1", maxInFlight)
	}
	var charged int
	if err := d.QueryRow(baseCtx, `SELECT count(*) FROM jobs WHERE attempts > 0`).Scan(&charged); err != nil {
		t.Fatalf("count charged jobs: %v", err)
	}
	if charged != 0 {
		t.Fatalf("jobs charged an attempt = %d, want 0", charged)
	}
}

// TestRunRecoversFromHandlerPanic proves a panicking handler records a
// permanent failure (not transient), dead-letters after 5 attempts, and leaves
// the worker running to process subsequent jobs.
func TestRunRecoversFromHandlerPanic(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	var panicCalls atomic.Int32
	healthyDone := make(chan struct{}, 1)
	q.Register("panic_kind", func(ctx context.Context, payload []byte) error {
		panicCalls.Add(1)
		panic("kaboom handler")
	})
	q.Register(KindHydrate, func(ctx context.Context, payload []byte) error {
		healthyDone <- struct{}{}
		return nil
	})

	mustEnqueue(t, q, ctx, "panic_kind", "panic-job", queueTestPayload{Label: "boom"})
	mustEnqueue(t, q, ctx, KindHydrate, "healthy-job", queueTestPayload{Label: "ok"})

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	runErr := make(chan error, 1)
	go func() {
		runErr <- q.Run(runCtx, 1)
	}()

	select {
	case <-healthyDone:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not continue to run healthy job after handler panic")
	}
	stop()

	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned error after handler panic: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}

	var (
		id                int64
		attempts          int
		transientAttempts int
		status            string
		lastError         string
	)
	if err := d.QueryRow(ctx, `
		SELECT id, attempts, transient_attempts, status, COALESCE(last_error, '')
		FROM jobs WHERE dedupe_key = 'panic-job'`,
	).Scan(&id, &attempts, &transientAttempts, &status, &lastError); err != nil {
		t.Fatalf("read panicked job: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts after panic = %d, want 1", attempts)
	}
	if transientAttempts != 0 {
		t.Fatalf("transient_attempts after panic = %d, want 0 (panic must be permanent)", transientAttempts)
	}
	if status != "pending" {
		t.Fatalf("status after first panic = %q, want pending", status)
	}
	if !strings.Contains(lastError, "job handler panicked") || !strings.Contains(lastError, "kaboom handler") {
		t.Fatalf("last_error = %q, want panic message", lastError)
	}

	for attempt := 2; attempt <= maxAttempts; attempt++ {
		if _, err := d.Exec(ctx, `UPDATE jobs SET run_after = ? WHERE id = ?`, db.Now(), id); err != nil {
			t.Fatalf("force run_after for attempt %d: %v", attempt, err)
		}
		ran, err := q.RunOnce(ctx)
		if err != nil {
			t.Fatalf("attempt %d RunOnce: %v", attempt, err)
		}
		if !ran {
			t.Fatalf("attempt %d RunOnce = false, want true", attempt)
		}
	}

	if err := d.QueryRow(ctx, `
		SELECT attempts, transient_attempts, status, COALESCE(last_error, '')
		FROM jobs WHERE id = ?`, id,
	).Scan(&attempts, &transientAttempts, &status, &lastError); err != nil {
		t.Fatalf("read dead-lettered panic job: %v", err)
	}
	if attempts != maxAttempts {
		t.Fatalf("attempts after 5 panics = %d, want %d", attempts, maxAttempts)
	}
	if transientAttempts != 0 {
		t.Fatalf("transient_attempts after 5 panics = %d, want 0", transientAttempts)
	}
	if status != "failed" {
		t.Fatalf("status after 5 panics = %q, want failed", status)
	}
	if got := panicCalls.Load(); got != maxAttempts {
		t.Fatalf("panic handler calls = %d, want %d", got, maxAttempts)
	}
}

// TestRunRecoversAfterTransientInfrastructureError proves one failed claim or
// status write backs off instead of permanently stopping the queue.
func TestRunRecoversAfterTransientInfrastructureError(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	const jobCount = 2
	for i := 0; i < jobCount; i++ {
		mustEnqueue(t, q, ctx, KindHydrate, "", queueTestPayload{
			Label: fmt.Sprintf("survive-%d", i),
			Value: i,
		})
	}

	// Fail exactly one UPDATE on jobs, the claim of the first job, then allow
	// every later write. RAISE(FAIL) aborts the failing statement while keeping
	// the trigger's own bookkeeping write, so the marker survives the failure
	// and the trigger stops firing.
	statements := []string{
		`CREATE TABLE fail_once (used INTEGER NOT NULL)`,
		`INSERT INTO fail_once (used) VALUES (0)`,
		`CREATE TRIGGER fail_once_jobs_update BEFORE UPDATE ON jobs
		 WHEN (SELECT used FROM fail_once) = 0
		 BEGIN
			UPDATE fail_once SET used = 1;
			SELECT RAISE(FAIL, 'simulated transient database failure');
		 END`,
	}
	for _, statement := range statements {
		if _, err := d.Exec(ctx, statement); err != nil {
			t.Fatalf("install transient failure trigger: %v\nSQL: %s", err, statement)
		}
	}

	var (
		mu      sync.Mutex
		handled = make(map[string]int, jobCount)
	)
	done := make(chan string, jobCount)
	q.Register(KindHydrate, func(ctx context.Context, payload []byte) error {
		var p queueTestPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return fmt.Errorf("unmarshal handler payload: %w", err)
		}
		mu.Lock()
		handled[p.Label]++
		mu.Unlock()
		done <- p.Label
		return nil
	})

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	runErr := make(chan error, 1)
	go func() {
		runErr <- q.Run(runCtx, 1)
	}()

	timeout := time.After(30 * time.Second)
	for i := 0; i < jobCount; i++ {
		select {
		case <-done:
		case <-timeout:
			t.Fatalf("only %d of %d jobs ran after the transient error", i, jobCount)
		}
	}
	stop()

	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned error after a transient infrastructure error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}

	mu.Lock()
	defer mu.Unlock()
	for i := 0; i < jobCount; i++ {
		label := fmt.Sprintf("survive-%d", i)
		if handled[label] != 1 {
			t.Errorf("handler ran %q %d times, want 1", label, handled[label])
		}
	}

	var doneRows int64
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE status = 'done'`).Scan(&doneRows); err != nil {
		t.Fatalf("count done jobs: %v", err)
	}
	if doneRows != jobCount {
		t.Errorf("done jobs = %d, want %d", doneRows, jobCount)
	}
}

// TestRunOnceHandlerDeletingOwnJobRecordsNoFailure proves a handler that
// removes its own job row and then fails is a handled failure, not an
// infrastructure error. Postgres' queue treated the follow-up UPDATE matching
// no row as a no-op, and RunOnce must do the same for a deleted SQLite row.
func TestRunOnceHandlerDeletingOwnJobRecordsNoFailure(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)

	mustEnqueue(t, q, ctx, KindHydrate, "", queueTestPayload{Label: "self-delete"})
	var id int64
	if err := d.QueryRow(ctx, `SELECT id FROM jobs`).Scan(&id); err != nil {
		t.Fatalf("read job id: %v", err)
	}

	q.Register(KindHydrate, func(ctx context.Context, payload []byte) error {
		if _, err := d.Exec(ctx, `DELETE FROM jobs WHERE id = ?`, id); err != nil {
			return fmt.Errorf("delete own job: %w", err)
		}
		return errors.New("handler failed after deleting its job")
	})

	ran, err := q.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce returned an infrastructure error for a job its handler deleted: %v", err)
	}
	if !ran {
		t.Fatal("RunOnce = false, want true for the claimed job")
	}

	var remaining int64
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&remaining); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("jobs remaining = %d, want 0", remaining)
	}
}

func TestCleanupFinishedCutoffsDryRunAndBatching(t *testing.T) {
	d := db.NewTestDB(t)
	q := NewQueue(d)
	ctx := testContext(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	q.now = func() time.Time { return now }

	insertJob := func(kind, status string, createdAt, runAfter time.Time) int64 {
		t.Helper()
		var id int64
		if err := d.WriteQueryRow(ctx, `
			INSERT INTO jobs (kind, status, payload, created_at, run_after)
			VALUES (?, ?, '{}', ?, ?) RETURNING id`,
			kind, status, db.FormatTime(createdAt), db.FormatTime(runAfter)).Scan(&id); err != nil {
			t.Fatalf("insert job %s/%s: %v", kind, status, err)
		}
		return id
	}

	// Done jobs: 7-day cutoff using max(created_at, run_after).
	doneOld := insertJob("done_old", "done", now.Add(-8*24*time.Hour), now.Add(-8*24*time.Hour))
	doneOldRunAfterRecent := insertJob("done_old_recent_run", "done", now.Add(-10*24*time.Hour), now.Add(-2*24*time.Hour))
	doneOldCreatedRecent := insertJob("done_recent_created", "done", now.Add(-2*24*time.Hour), now.Add(-10*24*time.Hour))
	doneBoundary := insertJob("done_boundary", "done", now.Add(-DoneJobMaxAge), now.Add(-DoneJobMaxAge))

	// Failed jobs: 30-day cutoff using max(created_at, run_after).
	failedOld := insertJob("failed_old", "failed", now.Add(-31*24*time.Hour), now.Add(-31*24*time.Hour))
	failed8d := insertJob("failed_8d", "failed", now.Add(-8*24*time.Hour), now.Add(-8*24*time.Hour))
	failedOldRunAfterRecent := insertJob("failed_old_recent_run", "failed", now.Add(-40*24*time.Hour), now.Add(-10*24*time.Hour))
	failedOldCreatedRecent := insertJob("failed_recent_created", "failed", now.Add(-10*24*time.Hour), now.Add(-40*24*time.Hour))
	failedBoundary := insertJob("failed_boundary", "failed", now.Add(-FailedJobMaxAge), now.Add(-FailedJobMaxAge))

	// Active jobs must never be deleted regardless of age.
	pendingOld := insertJob("pending_old", "pending", now.Add(-60*24*time.Hour), now.Add(-60*24*time.Hour))
	runningOld := insertJob("running_old", "running", now.Add(-60*24*time.Hour), now.Add(-60*24*time.Hour))

	// Add enough old done jobs to force multiple DELETE batches (> jobCleanupBatchSize).
	const extraBatchRows = jobCleanupBatchSize + 50
	tx, err := d.Begin(ctx)
	if err != nil {
		t.Fatalf("begin batch seed tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	oldDoneStr := db.FormatTime(now.Add(-9 * 24 * time.Hour))
	for i := 0; i < extraBatchRows; i++ {
		if _, err := tx.Exec(ctx, `
			INSERT INTO jobs (kind, status, payload, created_at, run_after)
			VALUES ('batch_done', 'done', '{}', ?, ?)`, oldDoneStr, oldDoneStr); err != nil {
			t.Fatalf("insert batch job %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit batch seed tx: %v", err)
	}

	wantDeleted := extraBatchRows + 2 // extraBatchRows + doneOld + failedOld
	var totalBefore int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&totalBefore); err != nil {
		t.Fatalf("count jobs before: %v", err)
	}

	dryCount, err := q.CleanupFinished(ctx, true)
	if err != nil {
		t.Fatalf("CleanupFinished(dryRun=true): %v", err)
	}
	if dryCount != wantDeleted {
		t.Fatalf("dry-run count = %d, want %d", dryCount, wantDeleted)
	}

	var totalAfterDry int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&totalAfterDry); err != nil {
		t.Fatalf("count jobs after dry run: %v", err)
	}
	if totalAfterDry != totalBefore {
		t.Fatalf("dry run modified jobs table: got %d rows, want %d", totalAfterDry, totalBefore)
	}

	deleted, err := q.CleanupFinished(ctx, false)
	if err != nil {
		t.Fatalf("CleanupFinished(dryRun=false): %v", err)
	}
	if deleted != wantDeleted {
		t.Fatalf("deleted = %d, want %d (must match dry run)", deleted, wantDeleted)
	}

	exists := func(id int64) bool {
		t.Helper()
		var n int
		if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatalf("check job %d: %v", id, err)
		}
		return n == 1
	}

	for name, id := range map[string]int64{
		"doneOld":   doneOld,
		"failedOld": failedOld,
	} {
		if exists(id) {
			t.Errorf("%s (id=%d) still exists after cleanup", name, id)
		}
	}
	for name, id := range map[string]int64{
		"doneOldRunAfterRecent":   doneOldRunAfterRecent,
		"doneOldCreatedRecent":    doneOldCreatedRecent,
		"doneBoundary":            doneBoundary,
		"failed8d":                failed8d,
		"failedOldRunAfterRecent": failedOldRunAfterRecent,
		"failedOldCreatedRecent":  failedOldCreatedRecent,
		"failedBoundary":          failedBoundary,
		"pendingOld":              pendingOld,
		"runningOld":              runningOld,
	} {
		if !exists(id) {
			t.Errorf("%s (id=%d) was deleted, want preserved", name, id)
		}
	}

	var remainingBatch int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = 'batch_done'`).Scan(&remainingBatch); err != nil {
		t.Fatalf("count remaining batch jobs: %v", err)
	}
	if remainingBatch != 0 {
		t.Errorf("remaining batch_done jobs = %d, want 0", remainingBatch)
	}

	secondRun, err := q.CleanupFinished(ctx, false)
	if err != nil {
		t.Fatalf("second CleanupFinished: %v", err)
	}
	if secondRun != 0 {
		t.Errorf("second CleanupFinished deleted %d, want 0", secondRun)
	}
}
