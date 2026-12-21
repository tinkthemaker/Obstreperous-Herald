package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

var (
	errOutage    = &model.TransientError{Err: errors.New("HTTP 503")}
	errPermanent = errors.New("invalid model output")
)

// retryHarness drives a queue on a fake clock so outages lasting days run
// without sleeping.
type retryHarness struct {
	t    *testing.T
	ctx  context.Context
	db   *db.DB
	q    *Queue
	now  time.Time
	fail error
	runs int
	last string
}

func newRetryHarness(t *testing.T) *retryHarness {
	t.Helper()
	d := db.NewTestDB(t)
	h := &retryHarness{t: t, ctx: testContext(t), db: d, q: NewQueue(d),
		now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	h.q.now = func() time.Time { return h.now }
	h.q.Register(KindStoryCluster, func(_ context.Context, payload []byte) error {
		h.runs++
		h.last = string(payload)
		return h.fail
	})
	return h
}

type jobRow struct {
	status     string
	attempts   int
	transient  int
	runAfter   time.Time
	createdAt  time.Time
	lastErrNil bool
}

func (h *retryHarness) job(key string) jobRow {
	h.t.Helper()
	var r jobRow
	if err := h.db.QueryRow(h.ctx, `
		SELECT status, attempts, transient_attempts, run_after, created_at, last_error IS NULL
		FROM jobs WHERE dedupe_key = ?`, key).
		Scan(&r.status, &r.attempts, &r.transient, db.ScanTime(&r.runAfter), db.ScanTime(&r.createdAt), &r.lastErrNil); err != nil {
		h.t.Fatalf("read job %q: %v", key, err)
	}
	return r
}

func (h *retryHarness) runOnce() bool {
	h.t.Helper()
	ran, err := h.q.RunOnce(h.ctx)
	if err != nil {
		h.t.Fatalf("RunOnce: %v", err)
	}
	return ran
}

// runUntilSettled moves the clock to each retry until the job leaves pending.
func (h *retryHarness) runUntilSettled(key string) jobRow {
	h.t.Helper()
	for i := 0; i < 1000; i++ {
		r := h.job(key)
		if r.status != "pending" {
			return r
		}
		if r.runAfter.After(h.now) {
			h.now = r.runAfter
		}
		h.runOnce()
	}
	h.t.Fatal("job did not settle in 1000 runs")
	return jobRow{}
}

func TestOutageLongerThanShortBudgetStillCompletes(t *testing.T) {
	h := newRetryHarness(t)
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", map[string]int{"article_id": 1})
	start := h.now
	h.fail = errOutage
	for h.now.Sub(start) < 6*24*time.Hour {
		if !h.runOnce() {
			t.Fatalf("job was not runnable %s into the outage: %+v", h.now.Sub(start), h.job("k"))
		}
		h.now = h.job("k").runAfter
	}
	if r := h.job("k"); r.attempts != 0 || r.transient == 0 {
		t.Fatalf("attempts = %d, transient_attempts = %d; want outages counted separately", r.attempts, r.transient)
	}
	h.fail = nil
	h.runOnce()
	if r := h.job("k"); r.status != "done" {
		t.Fatalf("status after recovery = %q, want done", r.status)
	}
}

func TestTransientRetryDelayDoublesToOneHour(t *testing.T) {
	h := newRetryHarness(t)
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", nil)
	h.fail = errOutage
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
		8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	for i, delay := range want {
		h.runOnce()
		r := h.job("k")
		if got := r.runAfter.Sub(h.now); got != delay {
			t.Fatalf("delay after transient failure %d = %s, want %s", i+1, got, delay)
		}
		h.now = r.runAfter
	}
}

func TestTransientRetriesStopAfterSevenDays(t *testing.T) {
	h := newRetryHarness(t)
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", nil)
	start := h.now
	h.fail = errOutage
	r := h.runUntilSettled("k")
	if r.status != "failed" {
		t.Fatalf("status = %q, want failed", r.status)
	}
	if elapsed := h.now.Sub(start); elapsed < 7*24*time.Hour || elapsed > 7*24*time.Hour+time.Hour {
		t.Fatalf("gave up after %s, want about 7 days", elapsed)
	}
}

// A job can already be older than the window when it first runs, for example
// after the server was switched off for a week.
func TestOldJobStillGetsRetriesDuringAnOutage(t *testing.T) {
	h := newRetryHarness(t)
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", nil)
	h.now = h.now.Add(10 * 24 * time.Hour)
	h.fail = errOutage
	h.runOnce()
	if r := h.job("k"); r.status != "pending" {
		t.Fatalf("status after one failure = %q, want pending", r.status)
	}
	if r := h.runUntilSettled("k"); r.status != "failed" || h.runs != maxAttempts {
		t.Fatalf("status = %q after %d runs, want failed after %d", r.status, h.runs, maxAttempts)
	}
}

func TestPermanentErrorsKeepTheShortBudgetAfterAnOutage(t *testing.T) {
	h := newRetryHarness(t)
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", nil)
	h.fail = errOutage
	for i := 0; i < 10; i++ {
		h.runOnce()
		h.now = h.job("k").runAfter
	}
	h.runs, h.fail = 0, errPermanent
	if r := h.runUntilSettled("k"); r.status != "failed" || h.runs != maxAttempts {
		t.Fatalf("status = %q after %d permanent failures, want failed after %d", r.status, h.runs, maxAttempts)
	}
}

func TestEnqueueRevivesOnlyFailedJobs(t *testing.T) {
	h := newRetryHarness(t)
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", map[string]int{"v": 1})
	h.fail = errPermanent
	h.runUntilSettled("k")

	h.now = h.now.Add(30 * 24 * time.Hour)
	h.runs, h.fail = 0, nil
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", map[string]int{"v": 2})
	if r := h.job("k"); r.status != "pending" || r.attempts != 0 || r.transient != 0 || !r.lastErrNil ||
		!r.createdAt.Equal(h.now) || !r.runAfter.Equal(h.now) {
		t.Fatalf("revived job = %+v, want a fresh pending job", r)
	}
	h.runOnce()
	if h.runs != 1 || h.last != `{"v":2}` {
		t.Fatalf("runs = %d with payload %s, want one run with the new payload", h.runs, h.last)
	}

	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", map[string]int{"v": 3})
	if h.runOnce() {
		t.Fatal("enqueueing over a done job ran it again")
	}
}

func TestEnqueueLeavesDelayedJobUntouched(t *testing.T) {
	h := newRetryHarness(t)
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", nil)
	h.fail = errOutage
	h.runOnce()
	before := h.job("k")
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", nil)
	if after := h.job("k"); after != before {
		t.Fatalf("job = %+v, want unchanged %+v", after, before)
	}
}

func TestShutdownDoesNotConsumeAnAttempt(t *testing.T) {
	h := newRetryHarness(t)
	mustEnqueue(t, h.q, h.ctx, KindStoryCluster, "k", nil)
	ctx, cancel := context.WithCancel(h.ctx)
	h.q.Register(KindStoryCluster, func(ctx context.Context, _ []byte) error {
		cancel()
		return ctx.Err()
	})
	if _, err := h.q.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if r := h.job("k"); r.status != "pending" || r.attempts != 0 || r.transient != 0 || r.runAfter.After(h.now) {
		t.Fatalf("job after shutdown = %+v, want pending and runnable with no attempts", r)
	}
}

func TestRetryFailedRevivesOneJobPerPieceOfWork(t *testing.T) {
	h := newRetryHarness(t)
	insert := func(kind, key, payload, status string) {
		t.Helper()
		if _, err := h.db.Exec(h.ctx, `INSERT INTO jobs (kind, dedupe_key, payload, status, attempts, last_error)
			VALUES (?, ?, ?, ?, 5, 'x')`, kind, key, payload, status); err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
	}
	insert(KindEditionGenerate, "e1", "{}", "failed")
	insert(KindEditionGenerate, "e2", "{}", "failed")
	insert(KindStoryCluster, "s1", `{"article_id":1}`, "failed")
	insert(KindStoryCluster, "s2", `{"article_id":2}`, "failed")
	insert(KindStoryCluster, "s3", `{"article_id":3}`, "done")
	failed := func() (n int) {
		t.Helper()
		if err := h.db.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE status = 'failed'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func(kind string, dryRun bool, wantKinds map[string]int64, wantFailedLeft int) {
		t.Helper()
		got, err := h.q.RetryFailed(h.ctx, kind, dryRun)
		if err != nil {
			t.Fatalf("RetryFailed(%q, %v): %v", kind, dryRun, err)
		}
		if len(got) != len(wantKinds) {
			t.Fatalf("RetryFailed(%q, %v) = %v, want %v", kind, dryRun, got, wantKinds)
		}
		for k, n := range wantKinds {
			if got[k] != n {
				t.Fatalf("RetryFailed(%q, %v) = %v, want %v", kind, dryRun, got, wantKinds)
			}
		}
		if n := failed(); n != wantFailedLeft {
			t.Fatalf("failed jobs left = %d, want %d", n, wantFailedLeft)
		}
	}
	check("", true, map[string]int64{KindEditionGenerate: 1, KindStoryCluster: 2}, 4)
	check(KindStoryCluster, false, map[string]int64{KindStoryCluster: 2}, 2)
	check("", false, map[string]int64{KindEditionGenerate: 1}, 0)
	if r := h.job("s1"); r.status != "pending" || r.attempts != 0 || !r.lastErrNil {
		t.Fatalf("revived job = %+v, want fresh pending", r)
	}
	if r := h.job("s3"); r.status != "done" {
		t.Fatalf("done job became %q", r.status)
	}
	check("", false, map[string]int64{}, 0)
}

// Provider keys come from the environment, so replacing one means a restart.
// Work delayed by the bad key should resume then, not up to an hour later.
func TestRunResumesJobsDelayedByAnOutage(t *testing.T) {
	h := newRetryHarness(t)
	for _, key := range []string{"outage", "permanent"} {
		mustEnqueue(t, h.q, h.ctx, KindStoryCluster, key, nil)
	}
	h.fail = errOutage
	h.runOnce()
	h.fail = errPermanent
	h.runOnce()
	h.fail = nil

	ctx, stop := context.WithCancel(h.ctx)
	done := make(chan error, 1)
	go func() { done <- h.q.Run(ctx, 1) }()
	for deadline := time.Now().Add(10 * time.Second); h.job("outage").status != "done"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("delayed job did not run after a restart")
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if r := h.job("permanent"); r.status != "pending" {
		t.Fatalf("job backing off from its own failure = %q, want still pending", r.status)
	}
}

// An active job already covers the same work, so reviving a failed twin would
// do it, and bill for it, twice.
func TestRetryFailedSkipsWorkAlreadyQueued(t *testing.T) {
	h := newRetryHarness(t)
	for _, job := range [][3]string{
		{"old", "{}", "failed"}, {"waiting", "{}", "pending"},
		{"old-1", `{"article_id":1}`, "failed"}, {"active-1", `{"article_id":1}`, "running"},
		{"old-2", `{"article_id":2}`, "failed"}, {"done-2", `{"article_id":2}`, "done"},
	} {
		if _, err := h.db.Exec(h.ctx, `INSERT INTO jobs (kind, dedupe_key, payload, status) VALUES (?, ?, ?, ?)`,
			KindEditionGenerate, job[0], job[1], job[2]); err != nil {
			t.Fatal(err)
		}
	}
	for _, dryRun := range []bool{true, false} {
		got, err := h.q.RetryFailed(h.ctx, "", dryRun)
		if err != nil || len(got) != 1 || got[KindEditionGenerate] != 1 {
			t.Fatalf("RetryFailed(dryRun=%v) = %v, %v; want only the job with no active twin", dryRun, got, err)
		}
	}
	if r := h.job("old-2"); r.status != "pending" {
		t.Fatalf("job whose twin is done = %q, want pending", r.status)
	}
	var left int
	if err := h.db.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE status = 'failed'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("superseded failed jobs left = %d, %v; want none to revive later", left, err)
	}
}
