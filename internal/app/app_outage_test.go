package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/obra/edition/internal/config"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/service"
)

// fakeAIProvider answers embeddings and yes/no decisions, or rejects every
// request while down.
func fakeAIProvider(t *testing.T) (url string, down *atomic.Bool) {
	t.Helper()
	down = &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Input     json.RawMessage            `json:"input"`
			Questions map[string]json.RawMessage `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch r.URL.Path {
		case "/embeddings":
			var inputs []string
			_ = json.Unmarshal(req.Input, &inputs)
			data := make([]map[string]any, len(inputs))
			for i := range inputs {
				data[i] = map[string]any{"index": i, "embedding": []float32{1, 0, 0}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case "/systemone":
			answers := map[string]any{}
			for key := range req.Questions {
				answers[key] = map[string]any{"noul": 0.99}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		default:
			text := `{"headline":"Shared story","overview_md":"Both feeds report it."}`
			_ = json.NewEncoder(w).Encode(map[string]any{"output": []any{map[string]any{
				"type": "message", "content": []any{map[string]any{"type": "output_text", "text": text}}}}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, down
}

func newOutageTestApp(t *testing.T) (*App, *db.DB, *atomic.Bool) {
	t.Helper()
	d := db.NewTestDB(t)
	url, down := fakeAIProvider(t)
	application := newRetentionTestApp(t, d, config.Config{
		LunaRouteBaseURL: url, LunaRouteAPIKey: "k",
		EmbedModel: "e", DeciderModel: "d", LLMModel: "l", ClusterWindowDays: 30,
	})
	return application, d, down
}

func countRows(t *testing.T, d *db.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v\n%s", err, query)
	}
	return n
}

// releaseDelayedJobs makes every waiting retry due, standing in for the clock.
func releaseDelayedJobs(t *testing.T, d *db.DB) {
	t.Helper()
	if _, err := d.Exec(context.Background(), `UPDATE jobs SET run_after = ? WHERE status = 'pending'`, db.Now()); err != nil {
		t.Fatalf("release delayed jobs: %v", err)
	}
}

func TestArticlesAreGroupedAfterProviderOutage(t *testing.T) {
	ctx := context.Background()
	application, d, down := newOutageTestApp(t)
	_, _ = seedRetentionAppArticle(t, d, false)
	var feedID, second int64
	if err := d.WriteQueryRow(ctx, `INSERT INTO feeds (url, title) VALUES ('https://b.example/rss', 'B') RETURNING id`).Scan(&feedID); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteQueryRow(ctx, `INSERT INTO articles (feed_id, guid, url, title, published_at)
		VALUES (?, 'b', 'https://b.example/1', 'Article recent', ?) RETURNING id`, feedID,
		db.FormatTime(time.Now().UTC().Add(-time.Hour))).Scan(&second); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Query(ctx, `SELECT id FROM articles`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if err := application.Queue.Enqueue(ctx, jobs.KindEmbed, "", articlePayload{ArticleID: id}); err != nil {
			t.Fatal(err)
		}
	}

	// Fail embedding well past the old five-attempt limit, recover just long
	// enough to embed, then fail the clustering jobs the same way.
	outage := func(kind string) {
		t.Helper()
		down.Store(true)
		for i := 0; i < 8; i++ {
			releaseDelayedJobs(t, d)
			drainAppQueue(t, ctx, application)
		}
		if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE status = 'failed'`); n != 0 {
			t.Fatalf("%d jobs were abandoned during the outage", n)
		}
		if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE kind = ? AND transient_attempts > 0`, kind); n == 0 {
			t.Fatalf("no %s job recorded the outage as transient", kind)
		}
		down.Store(false)
	}
	outage(jobs.KindEmbed)
	releaseDelayedJobs(t, d)
	for range ids {
		if _, err := application.Queue.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	outage(jobs.KindStoryCluster)
	releaseDelayedJobs(t, d)
	drainAppQueue(t, ctx, application)

	if n := countRows(t, d, `SELECT count(*) FROM story_cluster_articles`); n != 2 {
		t.Fatalf("articles grouped after recovery = %d, want 2", n)
	}
}

func TestDelayedJobsDoNotBlockEmbedBackfill(t *testing.T) {
	ctx := context.Background()
	application, d, _ := newOutageTestApp(t)
	insert := func(status string, runAfter time.Time) {
		t.Helper()
		if _, err := d.Exec(ctx, `INSERT INTO jobs (kind, payload, status, run_after) VALUES ('embed', '{}', ?, ?)`,
			status, db.FormatTime(runAfter)); err != nil {
			t.Fatal(err)
		}
	}
	want := func(n int64) {
		t.Helper()
		got, err := application.liveJobCount(ctx)
		if err != nil || got != n {
			t.Fatalf("liveJobCount = %d, %v; want %d", got, err, n)
		}
	}
	insert("pending", time.Now().Add(time.Hour))
	want(0)
	insert("pending", time.Now().Add(-time.Minute))
	want(1)
	insert("running", time.Now().Add(-time.Minute))
	want(2)
}

func TestScheduledAIJobsDoNotStackDuringAnOutage(t *testing.T) {
	ctx := context.Background()
	application, d, down := newOutageTestApp(t)
	down.Store(true)
	now := time.Now()
	for i := 0; i < 4; i++ {
		if err := application.enqueueEditionGeneration(ctx, now.Add(time.Duration(i)*editionDedupeWindow)); err != nil {
			t.Fatal(err)
		}
		if err := application.enqueueTopicDiscovery(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{jobs.KindEditionGenerate, jobs.KindTopicDiscover} {
		if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE kind = ?`, kind); n != 1 {
			t.Errorf("%s jobs waiting = %d, want 1", kind, n)
		}
	}
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'done'`); err != nil {
		t.Fatal(err)
	}
	if err := application.enqueueEditionGeneration(ctx, now.Add(5*editionDedupeWindow)); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE kind = ? AND status = 'pending'`, jobs.KindEditionGenerate); n != 1 {
		t.Errorf("edition jobs after the previous one finished = %d, want 1", n)
	}
}

// The social scheduler checks far more often than its dedupe buckets change, so
// it must not revive a sync that already failed for good in this bucket.
func TestSocialSchedulerDoesNotReviveFailedJobs(t *testing.T) {
	ctx := context.Background()
	application, d, _ := newOutageTestApp(t)
	if _, err := d.Exec(ctx, `INSERT INTO social_sources (platform, account_id, handle) VALUES ('bluesky', 'did:1', 'broken.example')`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(socialFollowsInterval)
	if err := application.enqueueDueSocialJobs(ctx, now); err != nil {
		t.Fatal(err)
	}
	queued := countRows(t, d, `SELECT count(*) FROM jobs WHERE status = 'pending'`)
	if queued != 2 {
		t.Fatalf("social jobs queued = %d, want a timeline poll and a follows sync", queued)
	}
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'failed', attempts = 5`); err != nil {
		t.Fatal(err)
	}
	if err := application.enqueueDueSocialJobs(ctx, now.Add(socialSchedulerInterval)); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE status = 'pending'`); n != 0 {
		t.Fatalf("%d failed social jobs were revived within their dedupe bucket", n)
	}
	if err := application.enqueueDueSocialJobs(ctx, now.Add(socialFollowsInterval)); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE status = 'pending'`); n != 2 {
		t.Fatalf("social jobs queued in the next bucket = %d, want 2", n)
	}
}

// Startup and periodic schedulers must not revive a retention_prune or
// edition_generate job that RecoverStaleRunning already dead-lettered in the
// current dedupe bucket.
func TestStartupSchedulersDoNotReviveCrashLoopingJobs(t *testing.T) {
	ctx := context.Background()
	application, d, _ := newOutageTestApp(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	if err := application.enqueueRetentionPrune(ctx, now); err != nil {
		t.Fatalf("initial enqueueRetentionPrune: %v", err)
	}
	if err := application.enqueueEditionGeneration(ctx, now); err != nil {
		t.Fatalf("initial enqueueEditionGeneration: %v", err)
	}

	if _, err := d.Exec(ctx, `UPDATE jobs SET attempts = 4`); err != nil {
		t.Fatalf("seed crash-looping jobs: %v", err)
	}
	// Each job kills the process while running alone, so each crash is charged.
	for _, kind := range []string{jobs.KindRetentionPrune, jobs.KindEditionGenerate} {
		if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'running' WHERE kind = ?`, kind); err != nil {
			t.Fatalf("mark %s running: %v", kind, err)
		}
		recovered, err := application.Queue.RecoverStaleRunning(ctx)
		if err != nil {
			t.Fatalf("RecoverStaleRunning: %v", err)
		}
		if recovered != 1 {
			t.Fatalf("RecoverStaleRunning = %d, want 1", recovered)
		}
	}

	// Re-offer the same dedupe bucket, as a server restart would.
	if err := application.enqueueRetentionPrune(ctx, now.Add(time.Minute)); err != nil {
		t.Fatalf("repeat enqueueRetentionPrune: %v", err)
	}
	if err := application.enqueueEditionGeneration(ctx, now.Add(time.Minute)); err != nil {
		t.Fatalf("repeat enqueueEditionGeneration: %v", err)
	}

	for _, kind := range []string{jobs.KindRetentionPrune, jobs.KindEditionGenerate} {
		var (
			count    int
			status   string
			attempts int
		)
		if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = ?`, kind).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", kind, err)
		}
		if count != 1 {
			t.Fatalf("%s job rows = %d, want 1", kind, count)
		}
		if err := d.QueryRow(ctx, `SELECT status, attempts FROM jobs WHERE kind = ?`, kind).Scan(&status, &attempts); err != nil {
			t.Fatalf("read %s: %v", kind, err)
		}
		if status != "failed" || attempts != 5 {
			t.Errorf("%s after reschedule = (status=%q, attempts=%d), want (\"failed\", 5)", kind, status, attempts)
		}
	}
}

// A job that fails for good after a week-long outage must outlive the next
// cleanup, or there is nothing left for retry-jobs to recover.
func TestRetentionKeepsNewlyFailedJobs(t *testing.T) {
	ctx := context.Background()
	application, d, down := newOutageTestApp(t)
	_, articleID := seedRetentionAppArticle(t, d, false)
	if err := application.Queue.Enqueue(ctx, jobs.KindEmbed, "", articlePayload{ArticleID: articleID}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(ctx, `UPDATE jobs SET created_at = ?, run_after = ?, transient_attempts = 50`,
		db.FormatTime(time.Now().Add(-8*24*time.Hour)), db.FormatTime(time.Now().Add(-8*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	down.Store(true)
	drainAppQueue(t, ctx, application)
	if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE status = 'failed'`); n != 1 {
		t.Fatalf("failed jobs = %d, want the exhausted embed job", n)
	}
	prune := func(now time.Time, dryRun bool) int {
		t.Helper()
		res, err := application.Retention.Prune(ctx, service.PruneOptions{Now: now, DryRun: dryRun})
		if err != nil {
			t.Fatal(err)
		}
		return res.JobsDeleted
	}
	for _, dryRun := range []bool{true, false} {
		if n := prune(time.Now(), dryRun); n != 0 {
			t.Fatalf("cleanup (dryRun=%v) deleted %d just-failed jobs", dryRun, n)
		}
	}
	if n := prune(time.Now().Add(8*24*time.Hour), false); n != 0 {
		t.Fatalf("cleanup 8 days after the failure deleted %d jobs, want 0", n)
	}
	if n := prune(time.Now().Add(jobs.FailedJobMaxAge+24*time.Hour), true); n != 1 {
		t.Fatalf("dry-run cleanup after 30 days deleted %d jobs, want 1", n)
	}
	if n := prune(time.Now().Add(jobs.FailedJobMaxAge+24*time.Hour), false); n != 1 {
		t.Fatalf("cleanup after 30 days deleted %d jobs, want 1", n)
	}
}

// Without AI configured, AI jobs finish as no-ops. Work already caught in an
// outage must wait for AI to return instead of being thrown away like that.
func TestFeedOnlyModeKeepsOutageWork(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	application := newRetentionTestApp(t, d, config.Config{})
	if application.aiReady {
		t.Fatal("test app has AI configured, want feed-only")
	}
	for _, kind := range AIJobKinds {
		for transientAttempts := range 2 {
			if _, err := d.Exec(ctx, `INSERT INTO jobs (kind, payload, transient_attempts) VALUES (?, '{}', ?)`,
				kind, transientAttempts); err != nil {
				t.Fatal(err)
			}
		}
	}
	drainAppQueue(t, ctx, application)
	if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE transient_attempts = 0 AND status = 'done'`); n != len(AIJobKinds) {
		t.Errorf("fresh AI jobs finished = %d, want %d", n, len(AIJobKinds))
	}
	if n := countRows(t, d, `SELECT count(*) FROM jobs WHERE transient_attempts = 1 AND status = 'pending'`); n != len(AIJobKinds) {
		t.Errorf("outage jobs kept waiting = %d, want %d", n, len(AIJobKinds))
	}
}
