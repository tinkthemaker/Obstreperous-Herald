package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/config"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/jobs"
)

// Fetching an article's page can reveal that it is a copy. The count must
// follow, with or without an AI provider.
func TestHydrationAndSweepUpdateSourceGroups(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	sentence := "Regulators opened a formal inquiry into the merger on Monday after months of pressure from rival chip makers and lawmakers. "
	var text strings.Builder
	for _, tail := range []string{"Shares fell sharply.", "Neither company commented.", "A ruling is due in spring.", "Suppliers were surprised.", "Workers were briefed.", "Analysts expect delays."} {
		text.WriteString("<p>" + sentence + tail + "</p>")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><head><title>Inquiry</title></head><body><article><h1>Inquiry</h1>" + text.String() + "</article></body></html>"))
	}))
	defer server.Close()

	plain := strings.NewReplacer("<p>", "", "</p>", " ").Replace(text.String())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := d.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO feeds (id, url, title) VALUES (101, 'https://a.example.com/rss', 'A'), (102, 'https://b.example.com/rss', 'B')`)
	exec(`INSERT INTO articles (id, feed_id, guid, url, title, content_html, content_text, published_at) VALUES
		(1, 101, 'a', 'https://a.example.com/story/1', 'A', ?, ?, ?),
		(2, 102, 'b', ?, 'B', '<p>Read more.</p>', 'Read more.', ?)`,
		text.String(), plain, db.FormatTime(time.Now().Add(-time.Hour)), server.URL+"/story/2", db.Now())
	exec(`INSERT INTO story_clusters (id, headline, first_published_at, last_published_at) VALUES (1, 'Inquiry', ?, ?)`, db.Now(), db.Now())
	exec(`INSERT INTO story_cluster_articles (cluster_id, article_id) VALUES (1, 1), (1, 2)`)

	application, err := New(ctx, config.Config{AuthDisabled: true, AllowPrivateFeeds: true}, WithDB(d), WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		var n int
		if err := d.QueryRow(ctx, `SELECT COALESCE(independent_source_count, -1) FROM story_clusters`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	application.sweepSourceGroups(ctx)
	if got := count(); got != 2 {
		t.Fatalf("count before fetching = %d, want 2", got)
	}
	if err := application.Queue.Enqueue(ctx, jobs.KindHydrate, "", articlePayload{ArticleID: 2}); err != nil {
		t.Fatal(err)
	}
	if ran, err := application.Queue.RunOnce(ctx); err != nil || !ran {
		t.Fatalf("RunOnce = %v, %v", ran, err)
	}
	if got := count(); got != 1 {
		t.Errorf("count after fetching the copy's page = %d, want 1", got)
	}

	// If grouping fails after a fetch, the sweep has to find the story again.
	if err := application.Hydrator.HydrateArticle(ctx, 2); err != nil {
		t.Fatal(err)
	}
	var ungrouped int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM story_cluster_articles WHERE source_group_id IS NULL`).Scan(&ungrouped); err != nil {
		t.Fatal(err)
	}
	if ungrouped != 1 {
		t.Errorf("ungrouped articles after a fetch = %d, want 1", ungrouped)
	}
}
