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
