package feeds

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mmcdole/gofeed"

	"github.com/obra/edition/internal/db"
)

// pollerTestJob is one recorded enqueue call.
type pollerTestJob struct {
	kind      string
	dedupeKey string
	payload   any
}

// pollerTestEnqueuer records jobs in memory for assertions.
type pollerTestEnqueuer struct {
	mu   sync.Mutex
	jobs []pollerTestJob
}

func (f *pollerTestEnqueuer) Enqueue(ctx context.Context, kind, dedupeKey string, payload any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = append(f.jobs, pollerTestJob{kind: kind, dedupeKey: dedupeKey, payload: payload})
	return nil
}

// snapshot returns a copy of the jobs recorded so far.
func (f *pollerTestEnqueuer) snapshot() []pollerTestJob {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pollerTestJob(nil), f.jobs...)
}

// pollerTestFailingEnqueuer always fails so tests can prove enqueue errors
// reach the PollFeedNow caller.
type pollerTestFailingEnqueuer struct {
	err error
}

func (f *pollerTestFailingEnqueuer) Enqueue(context.Context, string, string, any) error {
	return f.err
}

// pollerTestArticle is the subset of an article row the poller tests inspect.
type pollerTestArticle struct {
	id           int64
	guid         string
	url          string
	canonicalURL string
	linkedURLs   []string
	title        string
	contentHTML  string
	contentText  string
	publishedAt  time.Time
	fetchedAt    time.Time
}

func pollerTestLoadArticles(t *testing.T, d *db.DB, feedID int64) []pollerTestArticle {
	t.Helper()
	rows, err := d.Query(context.Background(), `
		SELECT id, guid, url, COALESCE(canonical_url, ''), linked_urls, title,
		       COALESCE(content_html, ''), COALESCE(content_text, ''),
		       published_at, fetched_at
		FROM articles
		WHERE feed_id = ?
		ORDER BY id`, feedID)
	if err != nil {
		t.Fatalf("query articles for feed %d: %v", feedID, err)
	}
	defer rows.Close()

	articles := []pollerTestArticle{}
	for rows.Next() {
		var article pollerTestArticle
		if err := rows.Scan(
			&article.id, &article.guid, &article.url, &article.canonicalURL,
			db.ScanStringSlice(&article.linkedURLs), &article.title, &article.contentHTML,
			&article.contentText, db.ScanTime(&article.publishedAt), db.ScanTime(&article.fetchedAt),
		); err != nil {
			t.Fatalf("scan article for feed %d: %v", feedID, err)
		}
		articles = append(articles, article)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read articles for feed %d: %v", feedID, err)
	}
	return articles
}

func pollerTestFindArticle(t *testing.T, articles []pollerTestArticle, guid string) pollerTestArticle {
	t.Helper()
	for _, article := range articles {
		if article.guid == guid {
			return article
		}
	}
	t.Fatalf("article with guid %q not found among %d articles", guid, len(articles))
	return pollerTestArticle{}
}

func pollerTestCountArticles(t *testing.T, d *db.DB, feedID int64) int {
	t.Helper()
	var count int
	if err := d.QueryRow(context.Background(),
		`SELECT count(*) FROM articles WHERE feed_id = ?`, feedID,
	).Scan(&count); err != nil {
		t.Fatalf("count articles for feed %d: %v", feedID, err)
	}
	return count
}

// pollerTestFeedState is the subset of a feed row the poller tests inspect.
type pollerTestFeedState struct {
	etag            string
	lastModified    string
	siteURL         string
	pollIntervalSec int
	nextPollAt      *time.Time
	lastPolledAt    *time.Time
	lastError       string
	errorCount      int
}

func pollerTestLoadFeed(t *testing.T, d *db.DB, feedID int64) pollerTestFeedState {
	t.Helper()
	var state pollerTestFeedState
	err := d.QueryRow(context.Background(), `
		SELECT COALESCE(etag, ''), COALESCE(last_modified, ''), COALESCE(site_url, ''),
		       poll_interval_sec, next_poll_at, last_polled_at,
		       COALESCE(last_error, ''), error_count
		FROM feeds
		WHERE id = ?`, feedID,
	).Scan(
		&state.etag, &state.lastModified, &state.siteURL, &state.pollIntervalSec,
		db.ScanNullTime(&state.nextPollAt), db.ScanNullTime(&state.lastPolledAt),
		&state.lastError, &state.errorCount,
	)
	if err != nil {
		t.Fatalf("query feed %d: %v", feedID, err)
	}
	return state
}

func pollerTestJobArticleID(t *testing.T, job pollerTestJob) int64 {
	t.Helper()
	payload, ok := job.payload.(map[string]int64)
	if !ok {
		t.Fatalf("job payload type = %T, want map[string]int64", job.payload)
	}
	articleID, ok := payload["article_id"]
	if !ok {
		t.Fatalf("job payload missing article_id: %v", payload)
	}
	return articleID
}

const pollerTestLastModified = "Wed, 27 Nov 2026 10:00:00 GMT"

const pollerTestConditionalFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Test Feed</title>
    <link>%s</link>
    <description>Conditional polling fixture</description>
    <item>
      <title>Short story</title>
      <link>%s/short-story</link>
      <guid>short-story-guid</guid>
      <pubDate>Wed, 27 Nov 2026 09:00:00 GMT</pubDate>
      <description><![CDATA[<p>Short teaser with a <a href="https://example.org/story">story link</a>.<script>alert("xss")</script></p>]]></description>
    </item>
    <item>
      <title>Long story</title>
      <link>%s/long-story</link>
      <guid>long-story-guid</guid>
      <pubDate>Wed, 27 Nov 2026 09:05:00 GMT</pubDate>
      <description><![CDATA[<p>%s</p>]]></description>
    </item>
  </channel>
</rss>
`

func TestPollerConditionalGETAndUpsert(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	var (
		mu                 sync.Mutex
		requestCount       int
		feedBody           string
		sawIfNoneMatch     string
		sawIfModifiedSince string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestCount++
		attempt := requestCount
		body := feedBody
		mu.Unlock()

		if attempt == 1 {
			w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
			w.Header().Set("ETag", `"test-etag"`)
			w.Header().Set("Last-Modified", pollerTestLastModified)
			fmt.Fprint(w, body)
			return
		}

		mu.Lock()
		sawIfNoneMatch = r.Header.Get("If-None-Match")
		sawIfModifiedSince = r.Header.Get("If-Modified-Since")
		mu.Unlock()
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	longText := strings.Repeat("Long form sentence text. ", 30)
	mu.Lock()
	feedBody = fmt.Sprintf(pollerTestConditionalFeed, srv.URL, srv.URL, srv.URL, longText)
	mu.Unlock()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Test Feed') RETURNING id`,
		srv.URL+"/feed",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	enqueuer := &pollerTestEnqueuer{}
	poller := NewPoller(d, srv.Client(), enqueuer, 1)

	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("first PollFeedNow: %v", err)
	}

	articles := pollerTestLoadArticles(t, d, feedID)
	if len(articles) != 2 {
		t.Fatalf("article count after first poll = %d, want 2", len(articles))
	}
	short := pollerTestFindArticle(t, articles, "short-story-guid")
	long := pollerTestFindArticle(t, articles, "long-story-guid")

	if short.canonicalURL == "" {
		t.Error("short article canonical_url is empty")
	}
	if !slices.Contains(short.linkedURLs, "https://example.org/story") {
		t.Errorf("short article linked_urls = %v, want it to contain %q", short.linkedURLs, "https://example.org/story")
	}
	for _, article := range articles {
		if strings.Contains(strings.ToLower(article.contentHTML), "<script") {
			t.Errorf("article %q content_html still contains script markup: %q", article.guid, article.contentHTML)
		}
	}

	feedState := pollerTestLoadFeed(t, d, feedID)
	if feedState.etag != `"test-etag"` {
		t.Errorf("feed etag = %q, want %q", feedState.etag, `"test-etag"`)
	}
	if feedState.lastModified != pollerTestLastModified {
		t.Errorf("feed last_modified = %q, want %q", feedState.lastModified, pollerTestLastModified)
	}
	if feedState.siteURL != srv.URL {
		t.Errorf("feed site_url = %q, want %q", feedState.siteURL, srv.URL)
	}

	jobs := enqueuer.snapshot()
	if len(jobs) != 2 {
		t.Fatalf("job count after first poll = %d, want 2", len(jobs))
	}
	seen := make(map[int64]bool, len(jobs))
	for _, job := range jobs {
		articleID := pollerTestJobArticleID(t, job)
		seen[articleID] = true
		var wantKind string
		switch articleID {
		case short.id:
			wantKind = "hydrate"
		case long.id:
			wantKind = "embed"
		default:
			t.Fatalf("job references unknown article id %d", articleID)
		}
		if job.kind != wantKind {
			t.Errorf("job for article %d kind = %q, want %q", articleID, job.kind, wantKind)
		}
		if wantKey := fmt.Sprintf("%s:%d", wantKind, articleID); job.dedupeKey != wantKey {
			t.Errorf("job for article %d dedupe key = %q, want %q", articleID, job.dedupeKey, wantKey)
		}
	}
	if !seen[short.id] || !seen[long.id] {
		t.Errorf("jobs reference articles %v, want both %d and %d", seen, short.id, long.id)
	}

	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("second PollFeedNow: %v", err)
	}

	mu.Lock()
	gotIfNoneMatch := sawIfNoneMatch
	gotIfModifiedSince := sawIfModifiedSince
	mu.Unlock()
	if gotIfNoneMatch != `"test-etag"` {
		t.Errorf("If-None-Match = %q, want %q", gotIfNoneMatch, `"test-etag"`)
	}
	if gotIfModifiedSince != pollerTestLastModified {
		t.Errorf("If-Modified-Since = %q, want %q", gotIfModifiedSince, pollerTestLastModified)
	}
	if got := pollerTestCountArticles(t, d, feedID); got != 2 {
		t.Errorf("article count after 304 = %d, want 2", got)
	}
	if got := len(enqueuer.snapshot()); got != 2 {
		t.Errorf("job count after 304 = %d, want 2", got)
	}
	feedState = pollerTestLoadFeed(t, d, feedID)
	if feedState.lastPolledAt == nil {
		t.Error("last_polled_at is NULL after 304")
	}
}

const pollerTestUndatedFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Undated Feed</title>
    <link>%s</link>
    <description>No dates in this feed</description>
    <item>
      <title>Undated story</title>
      <link>https://example.com/nodate</link>
      <description><![CDATA[<p>Undated <script>alert(1)</script> story.</p>]]></description>
    </item>
  </channel>
</rss>
`

func TestPollerMalformedDatesAndBackoff(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, pollerTestUndatedFeed, "http://"+r.Host)
	})
	mux.HandleFunc("/broken", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var healthyFeedID, brokenFeedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Undated Feed') RETURNING id`,
		srv.URL+"/ok",
	).Scan(&healthyFeedID); err != nil {
		t.Fatalf("insert healthy feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Broken Feed') RETURNING id`,
		srv.URL+"/broken",
	).Scan(&brokenFeedID); err != nil {
		t.Fatalf("insert broken feed: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)

	if err := poller.PollFeedNow(ctx, healthyFeedID); err != nil {
		t.Fatalf("PollFeedNow(healthy feed): %v", err)
	}

	articles := pollerTestLoadArticles(t, d, healthyFeedID)
	if len(articles) != 1 {
		t.Fatalf("article count for undated feed = %d, want 1", len(articles))
	}
	article := articles[0]
	if article.guid != "https://example.com/nodate" {
		t.Errorf("guid = %q, want link fallback %q", article.guid, "https://example.com/nodate")
	}
	if article.publishedAt.IsZero() || article.fetchedAt.IsZero() {
		t.Fatalf("published_at = %v, fetched_at = %v; want both set", article.publishedAt, article.fetchedAt)
	}
	if skew := article.publishedAt.Sub(article.fetchedAt); skew < -5*time.Second || skew > 5*time.Second {
		t.Errorf("published_at differs from fetched_at by %v, want at most 5s", skew)
	}
	if strings.Contains(strings.ToLower(article.contentHTML), "<script") {
		t.Errorf("content_html still contains script markup: %q", article.contentHTML)
	}

	beforeBrokenPolls := pollerTestLoadArticles(t, d, healthyFeedID)

	firstPollStart := time.Now()
	if err := poller.PollFeedNow(ctx, brokenFeedID); err != nil {
		t.Fatalf("PollFeedNow(broken feed) returned error instead of recording it: %v", err)
	}
	stateAfterFirst := pollerTestLoadFeed(t, d, brokenFeedID)
	if stateAfterFirst.errorCount != 1 {
		t.Errorf("error_count after first 500 = %d, want 1", stateAfterFirst.errorCount)
	}
	if stateAfterFirst.lastError == "" {
		t.Error("last_error after first 500 is empty")
	}
	if stateAfterFirst.nextPollAt == nil {
		t.Fatal("next_poll_at after first 500 is NULL")
	}
	if !stateAfterFirst.nextPollAt.After(firstPollStart.Add(10 * time.Minute)) {
		t.Errorf("next_poll_at after first 500 = %v, want more than 10 minutes after %v",
			*stateAfterFirst.nextPollAt, firstPollStart)
	}
	if stateAfterFirst.nextPollAt.After(firstPollStart.Add(24*time.Hour + time.Minute)) {
		t.Errorf("next_poll_at after first 500 = %v, want at most 24h+1m after %v",
			*stateAfterFirst.nextPollAt, firstPollStart)
	}

	if err := poller.PollFeedNow(ctx, brokenFeedID); err != nil {
		t.Fatalf("second PollFeedNow(broken feed) returned error instead of recording it: %v", err)
	}
	stateAfterSecond := pollerTestLoadFeed(t, d, brokenFeedID)
	if stateAfterSecond.errorCount != 2 {
		t.Errorf("error_count after second 500 = %d, want 2", stateAfterSecond.errorCount)
	}
	if stateAfterSecond.nextPollAt == nil {
		t.Fatal("next_poll_at after second 500 is NULL")
	}
	if !stateAfterSecond.nextPollAt.After(*stateAfterFirst.nextPollAt) {
		t.Errorf("next_poll_at after second 500 = %v, want later than %v",
			*stateAfterSecond.nextPollAt, *stateAfterFirst.nextPollAt)
	}

	afterBrokenPolls := pollerTestLoadArticles(t, d, healthyFeedID)
	if len(afterBrokenPolls) != len(beforeBrokenPolls) {
		t.Fatalf("healthy feed article count changed from %d to %d after broken-feed polls",
			len(beforeBrokenPolls), len(afterBrokenPolls))
	}
	for i := range beforeBrokenPolls {
		before, after := beforeBrokenPolls[i], afterBrokenPolls[i]
		if after.id != before.id || after.guid != before.guid ||
			after.contentHTML != before.contentHTML || after.contentText != before.contentText ||
			!after.publishedAt.Equal(before.publishedAt) {
			t.Errorf("healthy feed article %d changed after broken-feed polls", before.id)
		}
	}
}

func TestPollerReturnsEnqueueError(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Enqueue Error Feed</title>
    <link>http://%s</link>
    <description>fixture</description>
    <item>
      <title>Long enough</title>
      <link>http://%s/one</link>
      <guid>one-guid</guid>
      <description><![CDATA[<p>%s</p>]]></description>
    </item>
  </channel>
</rss>
`, r.Host, r.Host, strings.Repeat("Readable prose. ", 40))
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Enqueue Error Feed') RETURNING id`,
		srv.URL+"/feed",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	enqueueErr := errors.New("queue unavailable")
	poller := NewPoller(d, srv.Client(), &pollerTestFailingEnqueuer{err: enqueueErr}, 1)
	if err := poller.PollFeedNow(ctx, feedID); !errors.Is(err, enqueueErr) {
		t.Fatalf("PollFeedNow error = %v, want %v", err, enqueueErr)
	}
	if got := pollerTestCountArticles(t, d, feedID); got != 1 {
		t.Errorf("article count after enqueue failure = %d, want 1", got)
	}
}

func TestPollerErrorBackoffDoublesAndCaps(t *testing.T) {
	cases := []struct {
		errorCount int
		want       int
	}{
		{0, 900},
		{1, 900},
		{2, 1800},
		{3, 3600},
		{4, 7200},
		{5, 14400},
		{6, 28800},
		{7, 57600},
		{8, 86400},
		{9, 86400},
		{64, 86400},
	}
	for _, tc := range cases {
		if got := pollerErrorBackoffSeconds(tc.errorCount); got != tc.want {
			t.Errorf("pollerErrorBackoffSeconds(%d) = %d, want %d", tc.errorCount, got, tc.want)
		}
	}
}

func TestPollerRunCancelledContext(t *testing.T) {
	d := db.NewTestDB(t)

	poller := NewPoller(d, http.DefaultClient, &pollerTestEnqueuer{}, 2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan error, 1)
	go func() {
		done <- poller.Run(ctx)
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run returned nil error for an already-cancelled context")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5s of context cancellation")
	}
}

// TestPollerPollsOnlyDueFeeds proves the due-feed query skips paused feeds and
// feeds scheduled for the future while polling feeds with no schedule or a
// schedule in the past.
func TestPollerPollsOnlyDueFeeds(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	var mu sync.Mutex
	requested := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>%s</title>
    <link>http://%s</link>
    <description>fixture</description>
  </channel>
</rss>
`, r.URL.Path, r.Host)
	}))
	defer srv.Close()

	insertFeed := func(path string, nextPollAt any, paused int) {
		t.Helper()
		if _, err := d.Exec(ctx,
			`INSERT INTO feeds (url, title, next_poll_at, paused) VALUES (?, ?, ?, ?)`,
			srv.URL+path, path, nextPollAt, paused,
		); err != nil {
			t.Fatalf("insert feed %s: %v", path, err)
		}
	}
	insertFeed("/unscheduled", nil, 0)
	insertFeed("/past", db.FormatTime(time.Now().Add(-time.Hour)), 0)
	insertFeed("/future", db.FormatTime(time.Now().Add(time.Hour)), 0)
	insertFeed("/paused", nil, 1)

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 2)
	poller.pollDueFeeds(ctx)

	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/unscheduled", "/past"} {
		if requested[path] != 1 {
			t.Errorf("requests to %s = %d, want 1", path, requested[path])
		}
	}
	for _, path := range []string{"/future", "/paused"} {
		if requested[path] != 0 {
			t.Errorf("requests to %s = %d, want 0", path, requested[path])
		}
	}
}

// TestPollerRejectsUnsafeArticleURLs proves a feed item whose link uses a
// script or data scheme is never stored as the article URL.
func TestPollerRejectsUnsafeArticleURLs(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Unsafe Links</title>
    <link>http://%s</link>
    <description>fixture</description>
    <item>
      <title>Script link</title>
      <link>javascript:alert(1)</link>
      <guid>script-link</guid>
      <description><![CDATA[<p>%s</p>]]></description>
    </item>
    <item>
      <title>Data link</title>
      <link>data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==</link>
      <guid>data-link</guid>
      <description><![CDATA[<p>%s</p>]]></description>
    </item>
  </channel>
</rss>
`, r.Host, strings.Repeat("Readable prose. ", 40), strings.Repeat("Readable prose. ", 40))
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Unsafe Links') RETURNING id`,
		srv.URL+"/feed",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("PollFeedNow: %v", err)
	}

	articles := pollerTestLoadArticles(t, d, feedID)
	if len(articles) != 2 {
		t.Fatalf("article count = %d, want 2", len(articles))
	}
	for _, article := range articles {
		lowerURL := strings.ToLower(article.url)
		if strings.HasPrefix(lowerURL, "javascript:") || strings.HasPrefix(lowerURL, "data:") {
			t.Errorf("article %q stored unsafe url %q", article.guid, article.url)
		}
		if !strings.HasPrefix(lowerURL, "http://") && !strings.HasPrefix(lowerURL, "https://") {
			t.Errorf("article %q url = %q, want an http(s) fallback or empty", article.guid, article.url)
		}
		if article.canonicalURL != "" && !strings.HasPrefix(strings.ToLower(article.canonicalURL), "http") {
			t.Errorf("article %q canonical_url = %q, want empty or http(s)", article.guid, article.canonicalURL)
		}
	}
}

// TestPollerPreservesCustomFeedTitle proves a successful poll only auto-titles
// feeds that still carry their URL fallback title.
func TestPollerPreservesCustomFeedTitle(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Publisher Original Name</title>
    <link>http://%s</link>
    <description>fixture</description>
    <item>
      <title>Title story</title>
      <link>http://%s/title-story</link>
      <guid>title-guid</guid>
      <description><![CDATA[<p>Short teaser.</p>]]></description>
    </item>
  </channel>
</rss>
`, r.Host, r.Host)
	}))
	defer srv.Close()

	var customFeedID, defaultFeedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'My Custom Feed Name') RETURNING id`,
		srv.URL+"/custom",
	).Scan(&customFeedID); err != nil {
		t.Fatalf("insert custom-titled feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, ?) RETURNING id`,
		srv.URL+"/default", srv.URL+"/default",
	).Scan(&defaultFeedID); err != nil {
		t.Fatalf("insert default-titled feed: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	for _, feedID := range []int64{customFeedID, defaultFeedID} {
		if err := poller.PollFeedNow(ctx, feedID); err != nil {
			t.Fatalf("PollFeedNow(%d): %v", feedID, err)
		}
	}

	var customTitle, defaultTitle string
	if err := d.QueryRow(ctx, `SELECT title FROM feeds WHERE id = ?`, customFeedID).Scan(&customTitle); err != nil {
		t.Fatalf("read custom feed title: %v", err)
	}
	if customTitle != "My Custom Feed Name" {
		t.Errorf("custom feed title = %q, want %q", customTitle, "My Custom Feed Name")
	}
	if err := d.QueryRow(ctx, `SELECT title FROM feeds WHERE id = ?`, defaultFeedID).Scan(&defaultTitle); err != nil {
		t.Fatalf("read default feed title: %v", err)
	}
	if defaultTitle != "Publisher Original Name" {
		t.Errorf("default feed title = %q, want %q", defaultTitle, "Publisher Original Name")
	}
}

// TestPollerStoresMissingValidatorsAsNull proves a 200 response without ETag
// or Last-Modified leaves those columns NULL, so a later conditional request
// treats them as absent rather than as empty strings.
func TestPollerStoresMissingValidatorsAsNull(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Validatorless Feed</title>
    <link>http://%s</link>
    <description>fixture</description>
  </channel>
</rss>
`, r.Host)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Validatorless Feed') RETURNING id`,
		srv.URL+"/feed",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("PollFeedNow: %v", err)
	}

	var etagNull, lastModifiedNull bool
	if err := d.QueryRow(ctx,
		`SELECT etag IS NULL, last_modified IS NULL FROM feeds WHERE id = ?`, feedID,
	).Scan(&etagNull, &lastModifiedNull); err != nil {
		t.Fatalf("read validator columns for feed %d: %v", feedID, err)
	}
	if !etagNull {
		t.Error("feed etag = '', want NULL when the response has no ETag header")
	}
	if !lastModifiedNull {
		t.Error("feed last_modified = '', want NULL when the response has no Last-Modified header")
	}
}

// TestPollerSkipsManualFeeds proves the due-feed query and PollFeedNow never
// fetch a manual read-it-later feed, even when it is unpaused and due.
func TestPollerSkipsManualFeeds(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	var mu sync.Mutex
	requests := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Manual Feed</title>
    <link>http://%s</link>
    <description>fixture</description>
  </channel>
</rss>
`, r.Host)
	}))
	defer srv.Close()

	var dueFeedID, nowFeedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title, paused, next_poll_at)
		 VALUES ('manual', ?, 'Manual Due', 0, NULL)
		 RETURNING id`,
		srv.URL+"/manual-due",
	).Scan(&dueFeedID); err != nil {
		t.Fatalf("insert due manual feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title, paused)
		 VALUES ('manual', ?, 'Manual Now', 1)
		 RETURNING id`,
		srv.URL+"/manual-now",
	).Scan(&nowFeedID); err != nil {
		t.Fatalf("insert manual feed for PollFeedNow: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	poller.pollDueFeeds(ctx)

	state := pollerTestLoadFeed(t, d, dueFeedID)
	if state.lastPolledAt != nil || state.lastError != "" || state.errorCount != 0 {
		t.Errorf("pollDueFeeds touched manual feed: last_polled_at=%v last_error=%q error_count=%d",
			state.lastPolledAt, state.lastError, state.errorCount)
	}

	if err := poller.PollFeedNow(ctx, nowFeedID); err != nil {
		t.Fatalf("PollFeedNow(manual feed): %v", err)
	}
	state = pollerTestLoadFeed(t, d, nowFeedID)
	if state.lastPolledAt != nil || state.lastError != "" || state.errorCount != 0 || state.nextPollAt != nil {
		t.Errorf("PollFeedNow touched manual feed: last_polled_at=%v last_error=%q error_count=%d next_poll_at=%v",
			state.lastPolledAt, state.lastError, state.errorCount, state.nextPollAt)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/manual-due", "/manual-now"} {
		if requests[path] != 0 {
			t.Errorf("HTTP requests to %s = %d, want 0", path, requests[path])
		}
	}
}

// TestPollerSkipsSocialFeeds proves the due-feed query and PollFeedNow never
// fetch a social-links container feed, even when it is unpaused and due.
func TestPollerSkipsSocialFeeds(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	var mu sync.Mutex
	requests := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Social Feed</title>
    <link>http://%s</link>
    <description>fixture</description>
  </channel>
</rss>
`, r.Host)
	}))
	defer srv.Close()

	var dueFeedID, nowFeedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title, paused, next_poll_at)
		 VALUES ('social', ?, 'Social Due', 0, NULL)
		 RETURNING id`,
		srv.URL+"/social-due",
	).Scan(&dueFeedID); err != nil {
		t.Fatalf("insert due social feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title, paused)
		 VALUES ('social', ?, 'Social Now', 1)
		 RETURNING id`,
		srv.URL+"/social-now",
	).Scan(&nowFeedID); err != nil {
		t.Fatalf("insert social feed for PollFeedNow: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	poller.pollDueFeeds(ctx)

	state := pollerTestLoadFeed(t, d, dueFeedID)
	if state.lastPolledAt != nil || state.lastError != "" || state.errorCount != 0 {
		t.Errorf("pollDueFeeds touched social feed: last_polled_at=%v last_error=%q error_count=%d",
			state.lastPolledAt, state.lastError, state.errorCount)
	}

	if err := poller.PollFeedNow(ctx, nowFeedID); err != nil {
		t.Fatalf("PollFeedNow(social feed): %v", err)
	}
	state = pollerTestLoadFeed(t, d, nowFeedID)
	if state.lastPolledAt != nil || state.lastError != "" || state.errorCount != 0 || state.nextPollAt != nil {
		t.Errorf("PollFeedNow touched social feed: last_polled_at=%v last_error=%q error_count=%d next_poll_at=%v",
			state.lastPolledAt, state.lastError, state.errorCount, state.nextPollAt)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/social-due", "/social-now"} {
		if requests[path] != 0 {
			t.Errorf("HTTP requests to %s = %d, want 0", path, requests[path])
		}
	}
}

// TestPollerSkipsUnsubscribedFeeds proves the due-feed query and PollFeedNow
// never fetch an unsubscribed feed, even when it is unpaused and due.
func TestPollerSkipsUnsubscribedFeeds(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	var mu sync.Mutex
	requests := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Unsubscribed Feed</title>
    <link>http://%s</link>
    <description>fixture</description>
  </channel>
</rss>
`, r.Host)
	}))
	defer srv.Close()

	unsubscribedAt := db.Now()
	var dueFeedID, nowFeedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title, paused, next_poll_at, unsubscribed_at)
		 VALUES (?, 'Unsubscribed Due', 0, NULL, ?)
		 RETURNING id`,
		srv.URL+"/unsubscribed-due", unsubscribedAt,
	).Scan(&dueFeedID); err != nil {
		t.Fatalf("insert due unsubscribed feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title, paused, next_poll_at, unsubscribed_at)
		 VALUES (?, 'Unsubscribed Now', 0, NULL, ?)
		 RETURNING id`,
		srv.URL+"/unsubscribed-now", unsubscribedAt,
	).Scan(&nowFeedID); err != nil {
		t.Fatalf("insert unsubscribed feed for PollFeedNow: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	poller.pollDueFeeds(ctx)
	if err := poller.PollFeedNow(ctx, nowFeedID); err != nil {
		t.Fatalf("PollFeedNow(unsubscribed feed): %v", err)
	}

	for _, feedID := range []int64{dueFeedID, nowFeedID} {
		state := pollerTestLoadFeed(t, d, feedID)
		if state.lastPolledAt != nil || state.lastError != "" || state.errorCount != 0 || state.nextPollAt != nil {
			t.Errorf("unsubscribed feed %d was touched: last_polled_at=%v last_error=%q error_count=%d next_poll_at=%v",
				feedID, state.lastPolledAt, state.lastError, state.errorCount, state.nextPollAt)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/unsubscribed-due", "/unsubscribed-now"} {
		if requests[path] != 0 {
			t.Errorf("HTTP requests to %s = %d, want 0", path, requests[path])
		}
	}
}

// TestPollerSkipsInsertAfterUnsubscribeDuringFetch proves a poll that was
// already fetching when the feed was unsubscribed inserts no articles,
// enqueues no follow-up jobs, and leaves the feed's poll metadata untouched.
func TestPollerSkipsInsertAfterUnsubscribeDuringFetch(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, pollerTestUndatedFeed, "http://"+r.Host)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Race Feed') RETURNING id`,
		srv.URL+"/feed",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	enqueuer := &pollerTestEnqueuer{}
	poller := NewPoller(d, srv.Client(), enqueuer, 1)

	pollDone := make(chan error, 1)
	go func() { pollDone <- poller.PollFeedNow(ctx, feedID) }()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("poll fetch did not start")
	}
	if _, err := d.Exec(ctx,
		`UPDATE feeds SET unsubscribed_at = ?, paused = 1 WHERE id = ?`,
		db.Now(), feedID,
	); err != nil {
		t.Fatalf("unsubscribe feed during fetch: %v", err)
	}
	close(release)

	select {
	case err := <-pollDone:
		if err != nil {
			t.Fatalf("PollFeedNow after in-flight unsubscribe: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("PollFeedNow did not finish")
	}

	if got := pollerTestCountArticles(t, d, feedID); got != 0 {
		t.Errorf("article count after in-flight unsubscribe = %d, want 0", got)
	}
	if jobs := enqueuer.snapshot(); len(jobs) != 0 {
		t.Errorf("jobs enqueued after in-flight unsubscribe = %d, want 0: %+v", len(jobs), jobs)
	}
	state := pollerTestLoadFeed(t, d, feedID)
	if state.lastPolledAt != nil {
		t.Errorf("last_polled_at after in-flight unsubscribe = %v, want NULL", state.lastPolledAt)
	}
}

// TestPollerExtractsAtomRelatedLinksFirst proves Atom <link rel="related">
// URLs are placed at the front of linked_urls before body links, without
// duplicating links already present in content or matching the article host.
func TestPollerExtractsAtomRelatedLinksFirst(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Social Atom Feed</title>
  <id>tag:x.com,2026:alice</id>
  <updated>2026-12-09T04:00:00Z</updated>
  <link rel="alternate" href="https://x.com/alice"/>
  <entry>
    <id>tag:x.com,2026:status-1</id>
    <title>Great read</title>
    <updated>2026-12-09T04:00:00Z</updated>
    <link rel="alternate" href="https://x.com/alice/status/1"/>
    <link rel="related" href="https://arstechnica.com/story"/>
    <link rel="related" href="https://example.net/second-related?utm_source=atom#sec"/>
    <content type="html"><![CDATA[<p>See <a href="https://example.org/body-first">body link</a> and <a href="https://arstechnica.com/story?utm_source=body">dup ars</a> and <a href="https://x.com/alice/status/2">same host</a>.</p>]]></content>
  </entry>
</feed>`)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('atom', ?, 'Social Atom Feed') RETURNING id`,
		srv.URL+"/atom.xml",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("PollFeedNow: %v", err)
	}

	articles := pollerTestLoadArticles(t, d, feedID)
	if len(articles) != 1 {
		t.Fatalf("article count = %d, want 1", len(articles))
	}
	want := []string{
		"https://arstechnica.com/story",
		"https://example.net/second-related",
		"https://example.org/body-first",
	}
	if !slices.Equal(articles[0].linkedURLs, want) {
		t.Fatalf("linked_urls = %v, want %v", articles[0].linkedURLs, want)
	}
}

// TestPollerUpdatesExistingEntryWhenUpdatedAdvancesPreservingReadAndSaved proves
// an existing Atom entry is updated in place when <updated> advances and content,
// title, or links change, without clearing read/saved state or churning on re-poll.
func TestPollerUpdatesExistingEntryWhenUpdatedAdvancesPreservingReadAndSaved(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	var (
		mu       sync.Mutex
		feedBody string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body := feedBody
		mu.Unlock()
		w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
		fmt.Fprint(w, body)
	}))
	defer srv.Close()

	atomDoc := func(updated time.Time, title, relatedURL, contentHTML string) string {
		return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Thread Feed</title>
  <id>tag:x.com,2026:alice</id>
  <updated>%s</updated>
  <link rel="alternate" href="https://x.com/alice"/>
  <entry>
    <id>tag:x.com,2026:thread-1</id>
    <title>%s</title>
    <updated>%s</updated>
    <link rel="alternate" href="https://x.com/alice/status/1"/>
    <link rel="related" href="%s"/>
    <content type="html"><![CDATA[%s]]></content>
  </entry>
</feed>`, updated.UTC().Format(time.RFC3339), title, updated.UTC().Format(time.RFC3339), relatedURL, contentHTML)
	}

	t1 := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	mu.Lock()
	feedBody = atomDoc(t1, "Thread part 1", "https://example.org/initial", "<p>Opening post.</p>")
	mu.Unlock()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('atom', ?, 'Thread Feed') RETURNING id`,
		srv.URL+"/atom.xml",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	enqueuer := &pollerTestEnqueuer{}
	poller := NewPoller(d, srv.Client(), enqueuer, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("first PollFeedNow: %v", err)
	}

	articles := pollerTestLoadArticles(t, d, feedID)
	if len(articles) != 1 {
		t.Fatalf("article count after first poll = %d, want 1", len(articles))
	}
	initial := articles[0]

	readAt := db.FormatTime(time.Now().UTC().Add(-2 * time.Minute))
	savedAt := db.FormatTime(time.Now().UTC().Add(-1 * time.Minute))
	if _, err := d.Exec(ctx,
		`UPDATE articles SET is_read = 1, read_at = ?, is_saved = 1, saved_at = ? WHERE id = ?`,
		readAt, savedAt, initial.id,
	); err != nil {
		t.Fatalf("mark article read and saved: %v", err)
	}

	var stateUpdatedAfterFirst string
	if err := d.QueryRow(ctx, `SELECT state_updated_at FROM articles WHERE id = ?`, initial.id).Scan(&stateUpdatedAfterFirst); err != nil {
		t.Fatalf("query initial state_updated_at: %v", err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO story_clusters (id, headline, first_published_at, last_published_at) VALUES (1, 'Story', ?, ?)`, db.Now(), db.Now()); err != nil {
		t.Fatalf("insert cluster: %v", err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO story_cluster_articles (cluster_id, article_id, source_group_id) VALUES (1, ?, ?)`, initial.id, initial.id); err != nil {
		t.Fatalf("attach article to cluster: %v", err)
	}

	t2 := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Second)
	mu.Lock()
	feedBody = atomDoc(
		t2,
		"Thread part 1 (2/2)",
		"https://arstechnica.com/thread-story",
		`<p>Opening post.</p><p>Appended thread reply with <a href="https://example.org/followup">follow-up</a>.</p>`,
	)
	mu.Unlock()

	time.Sleep(5 * time.Millisecond)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("second PollFeedNow: %v", err)
	}

	if got := pollerTestCountArticles(t, d, feedID); got != 1 {
		t.Fatalf("article count after update poll = %d, want 1", got)
	}
	if got := len(enqueuer.snapshot()); got != 1 {
		t.Fatalf("job count after update poll = %d, want 1 (no duplicate initial jobs)", got)
	}

	var ungrouped bool
	if err := d.QueryRow(ctx, `SELECT source_group_id IS NULL FROM story_cluster_articles WHERE article_id = ?`, initial.id).Scan(&ungrouped); err != nil {
		t.Fatalf("query source group: %v", err)
	}
	if !ungrouped {
		t.Error("changed text kept its old source group")
	}

	updated := pollerTestLoadArticles(t, d, feedID)[0]
	if updated.id != initial.id {
		t.Errorf("updated article id = %d, want %d", updated.id, initial.id)
	}
	if updated.title != "Thread part 1 (2/2)" {
		t.Errorf("title = %q, want %q", updated.title, "Thread part 1 (2/2)")
	}
	if !strings.Contains(updated.contentHTML, "Appended thread reply") {
		t.Errorf("content_html = %q, want appended thread reply", updated.contentHTML)
	}
	if !strings.Contains(updated.contentText, "Appended thread reply") {
		t.Errorf("content_text = %q, want appended thread reply", updated.contentText)
	}
	wantLinks := []string{"https://arstechnica.com/thread-story", "https://example.org/followup"}
	if !slices.Equal(updated.linkedURLs, wantLinks) {
		t.Errorf("linked_urls = %v, want %v", updated.linkedURLs, wantLinks)
	}

	var (
		isRead                  int
		gotReadAt               string
		isSaved                 int
		gotSavedAt              string
		stateUpdatedAfterSecond string
	)
	if err := d.QueryRow(ctx,
		`SELECT is_read, COALESCE(read_at, ''), is_saved, COALESCE(saved_at, ''), state_updated_at FROM articles WHERE id = ?`,
		initial.id,
	).Scan(&isRead, &gotReadAt, &isSaved, &gotSavedAt, &stateUpdatedAfterSecond); err != nil {
		t.Fatalf("query preserved user state: %v", err)
	}
	if isRead != 1 || gotReadAt != readAt {
		t.Errorf("read state = (%d, %q), want (1, %q)", isRead, gotReadAt, readAt)
	}
	if isSaved != 1 || gotSavedAt != savedAt {
		t.Errorf("saved state = (%d, %q), want (1, %q)", isSaved, gotSavedAt, savedAt)
	}
	if stateUpdatedAfterSecond <= stateUpdatedAfterFirst {
		t.Errorf("state_updated_at = %q, want > %q after in-place update", stateUpdatedAfterSecond, stateUpdatedAfterFirst)
	}

	time.Sleep(5 * time.Millisecond)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("third PollFeedNow: %v", err)
	}
	var stateUpdatedAfterThird string
	if err := d.QueryRow(ctx, `SELECT state_updated_at FROM articles WHERE id = ?`, initial.id).Scan(&stateUpdatedAfterThird); err != nil {
		t.Fatalf("query third state_updated_at: %v", err)
	}
	if stateUpdatedAfterThird != stateUpdatedAfterSecond {
		t.Errorf("state_updated_at bumped on unchanged re-poll: got %q, want %q", stateUpdatedAfterThird, stateUpdatedAfterSecond)
	}
}

// TestPollerSkipsUpdateWhenUpdatedDoesNotAdvance proves an entry whose <updated>
// timestamp is not newer than the stored timestamp is not overwritten even if
// feed markup differs.
func TestPollerSkipsUpdateWhenUpdatedDoesNotAdvance(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	t1 := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second).Format(time.RFC3339)
	var (
		mu       sync.Mutex
		title    = "Original title"
		bodyHTML = "<p>Original body</p>"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		curTitle, curBody := title, bodyHTML
		mu.Unlock()
		w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Stable Feed</title>
  <id>tag:x.com,2026:stable</id>
  <updated>%s</updated>
  <link rel="alternate" href="https://x.com/stable"/>
  <entry>
    <id>tag:x.com,2026:stable-1</id>
    <title>%s</title>
    <updated>%s</updated>
    <link rel="alternate" href="https://x.com/stable/status/1"/>
    <content type="html"><![CDATA[%s]]></content>
  </entry>
</feed>`, t1, curTitle, t1, curBody)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('atom', ?, 'Stable Feed') RETURNING id`,
		srv.URL+"/atom.xml",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("first PollFeedNow: %v", err)
	}

	mu.Lock()
	title = "Mutated title without updated bump"
	bodyHTML = "<p>Mutated body</p>"
	mu.Unlock()

	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("second PollFeedNow: %v", err)
	}

	got := pollerTestLoadArticles(t, d, feedID)[0]
	if got.title != "Original title" {
		t.Errorf("title = %q, want %q when <updated> did not advance", got.title, "Original title")
	}
	if !strings.Contains(got.contentHTML, "Original body") {
		t.Errorf("content_html = %q, want original body", got.contentHTML)
	}
}

// TestPollerExtractsJSONFeedExternalURLFirst proves JSON Feed external_url
// entries are placed first in linked_urls before body links without duplicates.
func TestPollerExtractsJSONFeedExternalURLFirst(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/feed+json; charset=utf-8")
		fmt.Fprint(w, `{
  "version": "https://jsonfeed.org/version/1.1",
  "title": "Linkblog JSON",
  "home_page_url": "https://mastodon.social/@alice",
  "items": [
    {
      "id": "jf-1",
      "url": "https://mastodon.social/@alice/123",
      "external_url": "https://arstechnica.com/json-story?utm_source=jf",
      "title": "JSON linked story",
      "content_html": "<p>Note <a href=\"https://example.org/body-link\">body</a> and <a href=\"https://arstechnica.com/json-story\">dup</a>.</p>",
      "date_published": "2026-12-09T04:00:00Z"
    }
  ]
}`)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('jsonfeed', ?, 'Linkblog JSON') RETURNING id`,
		srv.URL+"/feed.json",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("PollFeedNow: %v", err)
	}

	articles := pollerTestLoadArticles(t, d, feedID)
	if len(articles) != 1 {
		t.Fatalf("article count = %d, want 1", len(articles))
	}
	want := []string{
		"https://arstechnica.com/json-story",
		"https://example.org/body-link",
	}
	if !slices.Equal(articles[0].linkedURLs, want) {
		t.Fatalf("linked_urls = %v, want %v", articles[0].linkedURLs, want)
	}
}

// TestExtractItemLinkedURLs proves extractItemLinkedURLs filters unsafe,
// same-host, and duplicate links, ignores articleURL itself, and orders
// item.Links entries ahead of HTML body links.
func TestExtractItemLinkedURLs(t *testing.T) {
	articleURL := "https://x.com/alice/status/1"
	got := extractItemLinkedURLs(articleURL, nil, `<p><a href="https://example.org/only-body">body</a></p>`)
	if want := []string{"https://example.org/only-body"}; !slices.Equal(got, want) {
		t.Fatalf("nil item linked_urls = %v, want %v", got, want)
	}

	item := &gofeed.Item{
		Links: []string{
			"https://x.com/alice/status/1",
			"https://x.com/alice/other",
			"javascript:alert(1)",
			"/relative/path",
			"https://arstechnica.com/story/?utm_source=atom#frag",
			"https://arstechnica.com/story",
		},
	}
	got = extractItemLinkedURLs(articleURL, item, `<p><a href="https://example.org/body-a">a</a> and <a href="https://arstechnica.com/story">dup</a></p>`)
	want := []string{"https://arstechnica.com/story", "https://example.org/body-a"}
	if !slices.Equal(got, want) {
		t.Fatalf("extractItemLinkedURLs = %v, want %v", got, want)
	}
}

// TestPollerFailureSkipsUnsubscribedFeed proves a failure that arrives after
// the feed was unsubscribed does not increment its error state.
func TestPollerFailureSkipsUnsubscribedFeed(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Failing Race Feed') RETURNING id`,
		srv.URL+"/feed",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)

	pollDone := make(chan error, 1)
	go func() { pollDone <- poller.PollFeedNow(ctx, feedID) }()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("poll fetch did not start")
	}
	if _, err := d.Exec(ctx,
		`UPDATE feeds SET unsubscribed_at = ?, paused = 1 WHERE id = ?`,
		db.Now(), feedID,
	); err != nil {
		t.Fatalf("unsubscribe feed during failing fetch: %v", err)
	}
	close(release)

	select {
	case err := <-pollDone:
		if err != nil {
			t.Fatalf("PollFeedNow after in-flight unsubscribe: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("PollFeedNow did not finish")
	}

	state := pollerTestLoadFeed(t, d, feedID)
	if state.errorCount != 0 {
		t.Errorf("error_count after in-flight unsubscribe = %d, want 0", state.errorCount)
	}
	if state.lastError != "" {
		t.Errorf("last_error after in-flight unsubscribe = %q, want NULL", state.lastError)
	}
	if state.lastPolledAt != nil {
		t.Errorf("last_polled_at after in-flight unsubscribe = %v, want NULL", state.lastPolledAt)
	}
}

type pollerRoundTripFunc func(*http.Request) (*http.Response, error)

func (f pollerRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// TestPollerPollDueFeedsContainsPanic proves a panic while polling one feed is
// recovered, recorded as a failure with exponential backoff based on that
// feed's current error_count, and does not stop other due feeds from updating.
func TestPollerPollDueFeedsContainsPanic(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Healthy Feed</title>
    <link>http://%s</link>
    <description>fixture</description>
    <item>
      <title>Healthy story</title>
      <link>http://%s/healthy-story</link>
      <guid>healthy-story-guid</guid>
      <description><![CDATA[<p>Still polled after sibling panic.</p>]]></description>
    </item>
  </channel>
</rss>
`, r.Host, r.Host)
	}))
	defer srv.Close()

	var panicFeedID, healthyFeedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title, error_count) VALUES (?, 'Panic Feed', 1) RETURNING id`,
		srv.URL+"/panic",
	).Scan(&panicFeedID); err != nil {
		t.Fatalf("insert panic feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, 'Healthy Feed') RETURNING id`,
		srv.URL+"/ok",
	).Scan(&healthyFeedID); err != nil {
		t.Fatalf("insert healthy feed: %v", err)
	}

	baseTransport := srv.Client().Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	client := &http.Client{
		Transport: pollerRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/panic" {
				panic("transport exploded")
			}
			return baseTransport.RoundTrip(r)
		}),
	}

	start := time.Now().UTC()
	poller := NewPoller(d, client, &pollerTestEnqueuer{}, 1)
	poller.pollDueFeeds(ctx)

	panicState := pollerTestLoadFeed(t, d, panicFeedID)
	if panicState.errorCount != 2 {
		t.Errorf("panic feed error_count = %d, want 2", panicState.errorCount)
	}
	if !strings.Contains(panicState.lastError, "poll panic:") || !strings.Contains(panicState.lastError, "transport exploded") {
		t.Errorf("panic feed last_error = %q, want poll panic message", panicState.lastError)
	}
	if panicState.lastPolledAt == nil {
		t.Error("panic feed last_polled_at is NULL, want timestamp")
	}
	if panicState.nextPollAt == nil {
		t.Fatal("panic feed next_poll_at is NULL, want exponential backoff")
	}
	// With error_count incremented from 1 to 2, backoff should be 30 minutes.
	wait := panicState.nextPollAt.Sub(start)
	if wait < 25*time.Minute || wait > 35*time.Minute {
		t.Errorf("panic feed backoff = %v, want ~30m", wait)
	}

	healthyState := pollerTestLoadFeed(t, d, healthyFeedID)
	if healthyState.errorCount != 0 {
		t.Errorf("healthy feed error_count = %d, want 0", healthyState.errorCount)
	}
	if healthyState.lastError != "" {
		t.Errorf("healthy feed last_error = %q, want empty", healthyState.lastError)
	}
	if healthyState.lastPolledAt == nil {
		t.Error("healthy feed last_polled_at is NULL, want timestamp")
	}
	if got := pollerTestCountArticles(t, d, healthyFeedID); got != 1 {
		t.Errorf("healthy feed article count = %d, want 1", got)
	}
}

func TestExtractItemLinkedURLsFiltersSelfBareMediaAndShareIntents(t *testing.T) {
	item := &gofeed.Item{
		Links: []string{
			"https://cdn.example/image.png",
			"https://example.org/",
			"https://x.com/intent/tweet?text=hi",
			"https://arstechnica.com/tech/2026/12/good-story",
		},
	}
	got := extractItemLinkedURLs("https://social.example/post/1", item, `<p><a href="https://theverge.com/2026/12/body-story">verge</a></p>`)
	want := []string{
		"https://arstechnica.com/tech/2026/12/good-story",
		"https://theverge.com/2026/12/body-story",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("extractItemLinkedURLs = %v, want %v", got, want)
	}
}

func TestPollerRSS1LegacyLinkGUIDPreservesExistingArticle(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	const feedXML = `<?xml version="1.0" encoding="UTF-8"?>
<rdf:RDF
  xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"
  xmlns="http://purl.org/rss/1.0/">
  <channel rdf:about="https://news.example/rss1">
    <title>RSS 1.0 Feed</title>
    <link>https://news.example/</link>
    <description>fixture</description>
    <items>
      <rdf:Seq>
        <rdf:li rdf:resource="urn:example:article:42"/>
      </rdf:Seq>
    </items>
  </channel>
  <item rdf:about="urn:example:article:42">
    <title>Story 42</title>
    <link>https://news.example/story/42</link>
    <description>Legacy RSS 1.0 story body.</description>
  </item>
</rdf:RDF>`

	parsed, err := gofeed.NewParser().ParseString(feedXML)
	if err != nil {
		t.Fatalf("parse RSS 1.0 fixture: %v", err)
	}
	if len(parsed.Items) != 1 || parsed.Items[0].GUID != "urn:example:article:42" {
		t.Fatalf("parsed RSS 1.0 items = %+v, want single item with GUID %q", parsed.Items, "urn:example:article:42")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprint(w, feedXML)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('rss', ?, 'RSS 1.0 Feed') RETURNING id`,
		srv.URL+"/rss1.xml",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	now := db.FormatTime(time.Now().UTC())
	if _, err := d.Exec(ctx, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, linked_urls, title, content_html, content_text, published_at, fetched_at, state_updated_at, is_read, read_at, is_saved, saved_at)
		VALUES (?, 'https://news.example/story/42', 'https://news.example/story/42', 'https://news.example/story/42', '[]', 'Story 42', '<p>Legacy RSS 1.0 story body.</p>', 'Legacy RSS 1.0 story body.', ?, ?, ?, 1, ?, 1, ?)`,
		feedID, now, now, now, now, now,
	); err != nil {
		t.Fatalf("seed legacy RSS 1.0 article: %v", err)
	}

	enqueuer := &pollerTestEnqueuer{}
	poller := NewPoller(d, srv.Client(), enqueuer, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("PollFeedNow: %v", err)
	}

	if got := pollerTestCountArticles(t, d, feedID); got != 1 {
		t.Fatalf("article count after RSS 1.0 poll = %d, want 1", got)
	}
	if jobs := enqueuer.snapshot(); len(jobs) != 0 {
		t.Errorf("jobs enqueued = %d, want 0", len(jobs))
	}
	var isRead, isSaved bool
	var guid string
	if err := d.QueryRow(ctx,
		`SELECT guid, is_read, is_saved FROM articles WHERE feed_id = ?`, feedID,
	).Scan(&guid, &isRead, &isSaved); err != nil {
		t.Fatalf("load RSS 1.0 article: %v", err)
	}
	if guid != "https://news.example/story/42" {
		t.Errorf("guid = %q, want %q", guid, "https://news.example/story/42")
	}
	if !isRead || !isSaved {
		t.Errorf("is_read = %v, is_saved = %v; want both true", isRead, isSaved)
	}
}

func TestPollerAtomNonASCIILegacyGUIDPreservesExistingArticle(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	const feedXML = `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Non-ASCII Atom Feed</title>
  <id>https://news.example/feed</id>
  <updated>2026-12-21T00:00:00Z</updated>
  <link rel="alternate" href="https://news.example/"/>
  <entry>
    <id>https://news.example/café/42</id>
    <title>Cafe 42</title>
    <updated>2026-12-21T00:00:00Z</updated>
    <link rel="alternate" href="https://news.example/posts/42"/>
    <content type="html"><![CDATA[<p>Atom non-ASCII id story.</p>]]></content>
  </entry>
</feed>`

	parser := gofeed.NewParser()
	parser.AtomTranslator = &atomRelatedTranslator{&gofeed.DefaultAtomTranslator{}}
	parsed, err := parser.ParseString(feedXML)
	if err != nil {
		t.Fatalf("parse Atom fixture: %v", err)
	}
	if len(parsed.Items) != 1 {
		t.Fatalf("parsed Atom item count = %d, want 1", len(parsed.Items))
	}
	t.Logf("gofeed v1.7.0 parsed Atom <id> as %q", parsed.Items[0].GUID)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
		fmt.Fprint(w, feedXML)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('atom', ?, 'Non-ASCII Atom Feed') RETURNING id`,
		srv.URL+"/atom.xml",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}

	now := db.FormatTime(time.Now().UTC())
	if _, err := d.Exec(ctx, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, linked_urls, title, content_html, content_text, published_at, fetched_at, state_updated_at, is_read, read_at, is_saved, saved_at)
		VALUES (?, 'https://news.example/caf%C3%A9/42', 'https://news.example/caf%C3%A9/42', 'https://news.example/caf%C3%A9/42', '[]', 'Cafe 42', '<p>Atom non-ASCII id story.</p>', 'Atom non-ASCII id story.', ?, ?, ?, 1, ?, 1, ?)`,
		feedID, now, now, now, now, now,
	); err != nil {
		t.Fatalf("seed legacy Atom article: %v", err)
	}

	enqueuer := &pollerTestEnqueuer{}
	poller := NewPoller(d, srv.Client(), enqueuer, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("PollFeedNow: %v", err)
	}

	if got := pollerTestCountArticles(t, d, feedID); got != 1 {
		t.Fatalf("article count after Atom poll = %d, want 1", got)
	}
	if jobs := enqueuer.snapshot(); len(jobs) != 0 {
		t.Errorf("jobs enqueued = %d, want 0", len(jobs))
	}
	var isRead, isSaved bool
	var guid string
	if err := d.QueryRow(ctx,
		`SELECT guid, is_read, is_saved FROM articles WHERE feed_id = ?`, feedID,
	).Scan(&guid, &isRead, &isSaved); err != nil {
		t.Fatalf("load Atom article: %v", err)
	}
	if guid != "https://news.example/caf%C3%A9/42" {
		t.Errorf("guid = %q, want %q", guid, "https://news.example/caf%C3%A9/42")
	}
	if !isRead || !isSaved {
		t.Errorf("is_read = %v, is_saved = %v; want both true", isRead, isSaved)
	}
}

// Two entries can share a link while having different IDs, for example an
// article and a later update to it. Only RSS 1.0 entries ever used the link as
// their ID, so other feeds must keep both.
func TestPollerKeepsNewEntryThatLinksToAnOlderEntry(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	const original = `<item><title>Original</title><link>https://news.example/story</link><guid>https://news.example/story</guid><description>First version.</description></item>`
	const followUp = `<item><title>Follow-up</title><link>https://news.example/story</link><guid isPermaLink="false">https://news.example/story#update-1</guid><description>New details.</description></item>`
	items := original
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		fmt.Fprint(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>News</title><link>https://news.example/</link><description>d</description>`+items+`</channel></rss>`)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('rss', ?, 'News') RETURNING id`, srv.URL+"/rss.xml",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	for _, next := range []string{original, followUp + original} {
		items = next
		if err := poller.PollFeedNow(ctx, feedID); err != nil {
			t.Fatalf("PollFeedNow: %v", err)
		}
	}
	if got := pollerTestCountArticles(t, d, feedID); got != 2 {
		t.Fatalf("article count = %d, want 2: the follow-up was dropped", got)
	}
}

// pollLegacyFixture serves feedXML, seeds one read and saved article stored
// under seedGUID (as gofeed v1.5.0 identified it), polls once, and returns how
// many articles the feed has afterwards.
func pollLegacyFixture(t *testing.T, contentType, feedXML, seedGUID string) int {
	t.Helper()
	d := db.NewTestDB(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		fmt.Fprint(w, feedXML)
	}))
	defer srv.Close()

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('rss', ?, 'Legacy Feed') RETURNING id`,
		srv.URL+"/feed.xml",
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	now := db.FormatTime(time.Now().UTC())
	if _, err := d.Exec(ctx, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, linked_urls, title, content_html, content_text, published_at, fetched_at, state_updated_at, is_read, read_at, is_saved, saved_at)
		VALUES (?, ?, 'https://news.example/old', 'https://news.example/old', '[]', 'Old', '<p>Old.</p>', 'Old.', ?, ?, ?, 1, ?, 1, ?)`,
		feedID, seedGUID, now, now, now, now, now,
	); err != nil {
		t.Fatalf("seed legacy article: %v", err)
	}

	poller := NewPoller(d, srv.Client(), &pollerTestEnqueuer{}, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("PollFeedNow: %v", err)
	}
	return pollerTestCountArticles(t, d, feedID)
}

// gofeed v1.7.0 fills an empty RSS item link from an embedded atom:link, so an
// RSS 2.0 entry with no <guid> and no <link> no longer gets the content hash
// v1.5.0 stored it under.
func TestPollerRSS2AtomLinkKeepsLegacyContentHashArticle(t *testing.T) {
	const feedXML = `<?xml version="1.0"?>
<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom"><channel>
  <title>News</title><link>https://news.example/</link><description>d</description>
  <item>
    <title>Story 1</title>
    <atom:link rel="alternate" href="https://news.example/story/1"/>
    <description>Body of story 1.</description>
  </item>
</channel></rss>`
	parsed, err := gofeed.NewParser().ParseString(feedXML)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	item := parsed.Items[0]
	if item.GUID != "" || item.Link != "https://news.example/story/1" {
		t.Fatalf("parsed item GUID=%q Link=%q, want no GUID and the atom:link href", item.GUID, item.Link)
	}

	if got := pollLegacyFixture(t, "application/rss+xml", feedXML, contentGUID(item.Title, "", item.Description)); got != 1 {
		t.Fatalf("article count = %d, want 1 (the legacy article, not a duplicate)", got)
	}
}

// An RSS 1.0 entry with rdf:about and an atom:link but no <link> was stored by
// v1.5.0 under the content hash, computed without a link.
func TestPollerRSS1AtomLinkKeepsLegacyContentHashArticle(t *testing.T) {
	const feedXML = `<?xml version="1.0" encoding="UTF-8"?>
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:atom="http://www.w3.org/2005/Atom">
  <channel rdf:about="https://news.example/rss1">
    <title>RSS 1.0 Feed</title><link>https://news.example/</link><description>d</description>
  </channel>
  <item rdf:about="urn:example:article:7">
    <title>Story 7</title>
    <atom:link rel="alternate" href="https://news.example/story/7"/>
    <description>Body of story 7.</description>
  </item>
</rdf:RDF>`
	parsed, err := gofeed.NewParser().ParseString(feedXML)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	item := parsed.Items[0]
	if item.GUID != "urn:example:article:7" || item.Link != "https://news.example/story/7" {
		t.Fatalf("parsed item GUID=%q Link=%q, want rdf:about and the atom:link href", item.GUID, item.Link)
	}

	if got := pollLegacyFixture(t, "application/rss+xml", feedXML, contentGUID(item.Title, "", item.Description)); got != 1 {
		t.Fatalf("article count = %d, want 1 (the legacy article, not a duplicate)", got)
	}
}

// gofeed v1.5.0 never percent-escaped an RSS <guid>, so a new RSS entry whose
// GUID differs from an older one only by escaping is a different entry.
func TestPollerRSSDoesNotMatchEscapedGUIDToOlderEntry(t *testing.T) {
	const feedXML = `<?xml version="1.0"?>
<rss version="2.0"><channel>
  <title>News</title><link>https://news.example/</link><description>d</description>
  <item>
    <title>Cafe</title>
    <link>https://news.example/café</link>
    <guid>https://news.example/café</guid>
    <description>A different story.</description>
  </item>
</channel></rss>`

	if got := pollLegacyFixture(t, "application/rss+xml", feedXML, "https://news.example/caf%C3%A9"); got != 2 {
		t.Fatalf("article count = %d, want 2 (the new entry must not be folded into the older one)", got)
	}
}
