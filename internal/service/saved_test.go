package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

// savedJob records one model.JobEnqueuer call.
type savedJob struct {
	kind      string
	dedupeKey string
	payload   []byte
}

// savedEnqueuer captures jobs without touching a real queue.
type savedEnqueuer struct {
	mu   sync.Mutex
	jobs []savedJob
}

func (e *savedEnqueuer) Enqueue(_ context.Context, kind, dedupeKey string, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.jobs = append(e.jobs, savedJob{kind: kind, dedupeKey: dedupeKey, payload: encoded})
	return nil
}

func (e *savedEnqueuer) snapshot() []savedJob {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]savedJob(nil), e.jobs...)
}

func (e *savedEnqueuer) find(kind, dedupeKey string) *savedJob {
	for _, job := range e.snapshot() {
		if job.kind == kind && job.dedupeKey == dedupeKey {
			copied := job
			return &copied
		}
	}
	return nil
}

// readableSavedPage renders a realistic article page around sentinel text.
func readableSavedPage(title, sentinel string) string {
	const paragraph = "The workshop shelves are crowded with half-finished radios, brass fittings, and glass tubes that glow with a warm orange light. Every clock on the bench tells a slightly different story about the passage of time."
	var body strings.Builder
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&body, "<p>%s</p>\n", paragraph)
	}
	fmt.Fprintf(&body, "<p>The project on the bench is called %s.</p>\n", sentinel)
	return "<!doctype html><html><head><title>" + title + "</title></head><body><nav>Menu</nav><article>" +
		"<h1>" + title + "</h1>" + body.String() + "</article></body></html>"
}

// staticSavedServer serves one fixed HTML body and counts hits.
type staticSavedServer struct {
	mu    sync.Mutex
	body  string
	code  int
	hits  int
	delay time.Duration
}

func (s *staticSavedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.hits++
	body, code, delay := s.body, s.code, s.delay
	s.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if code != 0 && code != http.StatusOK {
		w.WriteHeader(code)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(body))
}

func (s *staticSavedServer) hitCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits
}

// savedServerClient routes every request to the fake upstream, so tests can
// use realistic bookmark URLs while still exercising real extraction.
func savedServerClient(upstream *httptest.Server) *http.Client {
	base, _ := url.Parse(upstream.URL)
	return &http.Client{Transport: savedRewriteTransport{base: base}}
}

type savedRewriteTransport struct {
	base *url.URL
}

func (t savedRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = t.base.Scheme
	clone.URL.Host = t.base.Host
	return http.DefaultTransport.RoundTrip(clone)
}

func newSavedTestService(t *testing.T, d *db.DB, client *http.Client, queue model.JobEnqueuer, aiReady bool) (*service.SavedService, *service.StreamService) {
	t.Helper()
	stream := service.NewStreamService(d)
	return service.NewSavedService(d, client, queue, stream, aiReady), stream
}

func savedSourceMeta(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	meta := map[string]any{}
	if len(raw) == 0 || string(raw) == "null" {
		return meta
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("decode source_meta %q: %v", raw, err)
	}
	return meta
}

func boolPtr(value bool) *bool { return &value }

func TestSavedServiceCreateFromContentHTML(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	server := &staticSavedServer{body: readableSavedPage("Server Title", "serveronly")}
	upstream := httptest.NewServer(server)
	defer upstream.Close()
	queue := &savedEnqueuer{}
	svc, _ := newSavedTestService(t, d, savedServerClient(upstream), queue, true)

	result, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:         "https://example.com/article?utm_source=newsletter#section",
		Title:       "My bookmark title",
		Note:        "  read this on the train  ",
		ContentHTML: readableSavedPage("Page Title", "zorblax"),
		SavedVia:    "  WEB  ",
	})
	if err != nil {
		t.Fatalf("SaveURL: %v", err)
	}
	if !result.Created || result.Deduplicated {
		t.Fatalf("SaveURL created/deduplicated = %v/%v, want true/false", result.Created, result.Deduplicated)
	}
	article := result.Article
	if article.ID == 0 || article.FeedKind != "manual" {
		t.Fatalf("article id/feed_kind = %d/%q, want positive/manual", article.ID, article.FeedKind)
	}
	if article.FeedTitle == "Saved URLs" || article.FeedTitle == "" {
		t.Errorf("article FeedTitle = %q, want the site display name", article.FeedTitle)
	}
	if article.Title != "My bookmark title" {
		t.Errorf("article Title = %q, want caller title", article.Title)
	}
	if article.Note != "read this on the train" {
		t.Errorf("article Note = %q, want trimmed note", article.Note)
	}
	if !article.IsSaved || article.IsRead || article.SavedAt == nil {
		t.Errorf("article saved/read/savedAt = %v/%v/%v, want true/false/non-nil", article.IsSaved, article.IsRead, article.SavedAt)
	}
	if article.ExtractionStatus != "ok" || !strings.Contains(article.ExtractedHTML, "zorblax") {
		t.Errorf("article extraction = %q/%q, want ok containing zorblax", article.ExtractionStatus, article.ExtractedHTML)
	}
	meta := savedSourceMeta(t, article.SourceMeta)
	if meta["title_source"] != "user" || meta["saved_via"] != "web" || meta["note"] != "read this on the train" {
		t.Errorf("source_meta = %+v, want user title_source, web saved_via, and note", meta)
	}
	if server.hitCount() != 0 {
		t.Errorf("content_html save made %d outbound requests, want 0", server.hitCount())
	}

	canonical := feeds.CanonicalizeURL("https://example.com/article?utm_source=newsletter#section")
	var guid, canonicalURL string
	var feedKind string
	if err := d.QueryRow(ctx, `
		SELECT a.guid, COALESCE(a.canonical_url, ''), f.kind
		FROM articles a JOIN feeds f ON f.id = a.feed_id
		WHERE a.id = ?`, article.ID).Scan(&guid, &canonicalURL, &feedKind); err != nil {
		t.Fatalf("load saved row: %v", err)
	}
	if guid != canonical || canonicalURL != canonical || feedKind != "manual" {
		t.Errorf("row guid/canonical/kind = %q/%q/%q, want %q/manual", guid, canonicalURL, feedKind, canonical)
	}
	var ftsCount int
	if err := d.QueryRow(ctx,
		`SELECT count(*) FROM articles_fts WHERE articles_fts MATCH 'zorblax'`).Scan(&ftsCount); err != nil {
		t.Fatalf("query FTS: %v", err)
	}
	if ftsCount != 1 {
		t.Errorf("FTS matches for zorblax = %d, want 1", ftsCount)
	}
	if job := queue.find("embed", fmt.Sprintf("embed:%d", article.ID)); job == nil {
		t.Errorf("aiReady content_html save did not enqueue embed; jobs = %+v", queue.snapshot())
	}
}

func TestSavedServiceWaitFalseHydrateEnqueuesAndPopulates(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	server := &staticSavedServer{body: readableSavedPage("Hydrated Title", "hydrateword")}
	upstream := httptest.NewServer(server)
	defer upstream.Close()
	queue := &savedEnqueuer{}
	client := savedServerClient(upstream)
	svc, stream := newSavedTestService(t, d, client, queue, false)

	result, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:      "https://slow.example/articles/one",
		SavedVia: "shortcut",
		Wait:     boolPtr(false),
	})
	if err != nil {
		t.Fatalf("SaveURL wait=false: %v", err)
	}
	if !result.Created {
		t.Fatal("SaveURL wait=false Created = false, want true")
	}
	article := result.Article
	if article.ExtractionStatus != "none" {
		t.Errorf("wait=false extraction_status = %q, want none", article.ExtractionStatus)
	}
	if article.Title != "slow.example/articles/one" {
		t.Errorf("wait=false title = %q, want fallback title", article.Title)
	}
	if article.SavedAt == nil {
		t.Error("wait=false SavedAt is nil")
	}
	job := queue.find("hydrate", fmt.Sprintf("hydrate:%d", article.ID))
	if job == nil {
		t.Fatalf("wait=false did not enqueue hydrate; jobs = %+v", queue.snapshot())
	}
	if queue.find("embed", fmt.Sprintf("embed:%d", article.ID)) != nil {
		t.Error("wait=false enqueued embed before hydration")
	}
	if server.hitCount() != 0 {
		t.Errorf("wait=false made %d outbound requests, want 0", server.hitCount())
	}

	before := time.Now().UTC()
	hydrator := feeds.NewHydrator(d, client)
	if err := hydrator.HydrateArticle(ctx, article.ID); err != nil {
		t.Fatalf("HydrateArticle: %v", err)
	}
	hydrated, err := stream.GetArticle(ctx, article.ID)
	if err != nil {
		t.Fatalf("GetArticle after hydrate: %v", err)
	}
	if hydrated.ExtractionStatus != "ok" || !strings.Contains(hydrated.ExtractedHTML, "hydrateword") {
		t.Errorf("hydrated extraction = %q/%q, want ok containing hydrateword", hydrated.ExtractionStatus, hydrated.ExtractedHTML)
	}
	if hydrated.Title != "Hydrated Title" {
		t.Errorf("hydrated title = %q, want Hydrated Title", hydrated.Title)
	}
	meta := savedSourceMeta(t, hydrated.SourceMeta)
	if meta["title_source"] != "extracted" {
		t.Errorf("hydrated title_source = %v, want extracted", meta["title_source"])
	}
	if !hydrated.StateUpdatedAt.After(before) && !hydrated.StateUpdatedAt.Equal(before) {
		t.Errorf("hydrated StateUpdatedAt = %v, want >= %v", hydrated.StateUpdatedAt, before)
	}
	if server.hitCount() == 0 {
		t.Error("hydrator made no outbound request")
	}
}

func TestSavedServiceInlineExtractionUsesExtractedTitle(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	server := &staticSavedServer{body: readableSavedPage("Inline Saved Title", "inlineword")}
	upstream := httptest.NewServer(server)
	defer upstream.Close()
	queue := &savedEnqueuer{}
	svc, _ := newSavedTestService(t, d, savedServerClient(upstream), queue, true)

	result, err := svc.SaveURL(ctx, service.SaveURLInput{URL: "https://inline.example/story"})
	if err != nil {
		t.Fatalf("SaveURL inline: %v", err)
	}
	if !result.Created {
		t.Fatal("inline save Created = false, want true")
	}
	article := result.Article
	if article.ExtractionStatus != "ok" || !strings.Contains(article.ExtractedText, "inlineword") {
		t.Errorf("inline extraction = %q/%q, want ok with inlineword", article.ExtractionStatus, article.ExtractedText)
	}
	if !article.IsSaved || article.IsRead || article.SavedAt == nil {
		t.Errorf("inline saved/read/savedAt = %v/%v/%v, want true/false/non-nil",
			article.IsSaved, article.IsRead, article.SavedAt)
	}
	if !strings.Contains(article.ExtractedHTML, "inlineword") {
		t.Errorf("inline extracted_html = %q, want readable body", article.ExtractedHTML)
	}
	var ftsCount int
	if err := d.QueryRow(ctx,
		`SELECT count(*) FROM articles_fts WHERE articles_fts MATCH 'inlineword'`).Scan(&ftsCount); err != nil {
		t.Fatalf("query FTS: %v", err)
	}
	if ftsCount != 1 {
		t.Errorf("FTS matches for inlineword = %d, want 1", ftsCount)
	}
	if article.Title != "Inline Saved Title" {
		t.Errorf("inline title = %q, want extracted title", article.Title)
	}
	meta := savedSourceMeta(t, article.SourceMeta)
	if meta["title_source"] != "extracted" {
		t.Errorf("inline title_source = %v, want extracted", meta["title_source"])
	}
	if queue.find("embed", fmt.Sprintf("embed:%d", article.ID)) == nil {
		t.Errorf("inline save did not enqueue embed; jobs = %+v", queue.snapshot())
	}
}

func TestSavedServiceDeduplicatesSubscribedFeedArticle(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	queue := &savedEnqueuer{}
	svc, stream := newSavedTestService(t, d, http.DefaultClient, queue, false)

	feedID := seedFeed(t, d, "Dedupe Feed")
	url := "https://dedupe.example/story?utm_campaign=x"
	canonical := feeds.CanonicalizeURL(url)
	rssID := insertID(t, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, extraction_status, source_meta, published_at, is_read)
		VALUES (?, 'dedupe-guid', ?, ?, 'Feed story', 'none', '{"custom":"keep"}', ?, true)
		RETURNING id`,
		feedID, url, canonical, db.FormatTime(time.Now().UTC().Add(-time.Hour)))

	result, err := svc.SaveURL(ctx, service.SaveURLInput{URL: url, Note: "queue this", Wait: boolPtr(false)})
	if err != nil {
		t.Fatalf("SaveURL dedupe: %v", err)
	}
	if result.Created || !result.Deduplicated {
		t.Fatalf("dedupe created/deduplicated = %v/%v, want false/true", result.Created, result.Deduplicated)
	}
	if result.Article.ID != rssID {
		t.Errorf("dedupe article id = %d, want RSS article %d", result.Article.ID, rssID)
	}
	if !result.Article.IsSaved || result.Article.IsRead {
		t.Errorf("dedupe saved/read = %v/%v, want true/false", result.Article.IsSaved, result.Article.IsRead)
	}
	meta := savedSourceMeta(t, result.Article.SourceMeta)
	if meta["custom"] != "keep" || meta["note"] != "queue this" {
		t.Errorf("dedupe source_meta = %+v, want preserved custom and merged note", meta)
	}
	var manualCount int
	if err := d.QueryRow(ctx, `
		SELECT count(*) FROM articles a JOIN feeds f ON f.id = a.feed_id
		WHERE f.kind = 'manual' AND (a.canonical_url = ? OR a.url = ?)`,
		canonical, url).Scan(&manualCount); err != nil {
		t.Fatalf("count manual duplicates: %v", err)
	}
	if manualCount != 0 {
		t.Errorf("manual duplicate rows = %d, want 0", manualCount)
	}
	if queue.find("hydrate", "") == nil {
		t.Errorf("dedupe with extraction none did not enqueue a fresh hydrate; jobs = %+v", queue.snapshot())
	}

	// Caller HTML upgrades the untouched RSS extraction inline.
	result, err = svc.SaveURL(ctx, service.SaveURLInput{
		URL:         url,
		ContentHTML: readableSavedPage("Inline Title", "inlineword"),
	})
	if err != nil {
		t.Fatalf("SaveURL dedupe with content_html: %v", err)
	}
	upgraded, err := stream.GetArticle(ctx, rssID)
	if err != nil {
		t.Fatalf("GetArticle upgraded: %v", err)
	}
	if upgraded.ExtractionStatus != "ok" || !strings.Contains(upgraded.ExtractedHTML, "inlineword") {
		t.Errorf("inline upgrade extraction = %q/%q", upgraded.ExtractionStatus, upgraded.ExtractedHTML)
	}
	if !result.Deduplicated {
		t.Error("content_html dedupe Deduplicated = false, want true")
	}
}

func TestSavedServiceDeduplicatesManualBookmark(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc, _ := newSavedTestService(t, d, http.DefaultClient, &savedEnqueuer{}, false)

	first, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:         "https://manual.example/revisit",
		Title:       "First title",
		ContentHTML: readableSavedPage("First page", "firstword"),
	})
	if err != nil {
		t.Fatalf("first SaveURL: %v", err)
	}
	if _, err := d.Exec(ctx, `UPDATE articles SET is_read = true WHERE id = ?`, first.Article.ID); err != nil {
		t.Fatalf("mark saved read: %v", err)
	}
	time.Sleep(2 * time.Millisecond)

	second, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:   "https://manual.example/revisit#again",
		Title: "Second title",
		Note:  "new note",
	})
	if err != nil {
		t.Fatalf("second SaveURL: %v", err)
	}
	if second.Created || !second.Deduplicated {
		t.Fatalf("resave created/deduplicated = %v/%v, want false/true", second.Created, second.Deduplicated)
	}
	if second.Article.ID != first.Article.ID {
		t.Errorf("resave id = %d, want %d", second.Article.ID, first.Article.ID)
	}
	if second.Article.IsRead {
		t.Error("resave left is_read = true, want false")
	}
	if second.Article.SavedAt == nil || !second.Article.SavedAt.After(*first.Article.SavedAt) {
		t.Errorf("resave SavedAt = %v, want after %v", second.Article.SavedAt, first.Article.SavedAt)
	}
	if second.Article.Title != "Second title" {
		t.Errorf("resave title = %q, want Second title", second.Article.Title)
	}
	meta := savedSourceMeta(t, second.Article.SourceMeta)
	if meta["note"] != "new note" || meta["title_source"] != "user" {
		t.Errorf("resave source_meta = %+v, want merged note and user title_source", meta)
	}
	var count int
	if err := d.QueryRow(ctx,
		`SELECT count(*) FROM articles WHERE canonical_url = ?`,
		feeds.CanonicalizeURL("https://manual.example/revisit")).Scan(&count); err != nil {
		t.Fatalf("count manual rows: %v", err)
	}
	if count != 1 {
		t.Errorf("manual rows after resave = %d, want 1", count)
	}
}

func TestSavedServiceConcurrentDuplicateSaves(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc, _ := newSavedTestService(t, d, http.DefaultClient, &savedEnqueuer{}, false)

	const workers = 8
	url := "https://race.example/duplicate"
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.SaveURL(ctx, service.SaveURLInput{URL: url, Wait: boolPtr(false)})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent SaveURL: %v", err)
		}
	}

	var count int
	if err := d.QueryRow(ctx, `
		SELECT count(*) FROM articles a JOIN feeds f ON f.id = a.feed_id
		WHERE f.kind = 'manual' AND a.canonical_url = ?`,
		feeds.CanonicalizeURL(url)).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Errorf("concurrent duplicate rows = %d, want 1", count)
	}
}

func TestSavedServiceValidation(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc, _ := newSavedTestService(t, d, http.DefaultClient, &savedEnqueuer{}, false)

	longURL := "https://example.com/" + strings.Repeat("a", 2048)
	cases := []struct {
		name  string
		input service.SaveURLInput
	}{
		{"empty url", service.SaveURLInput{URL: "  "}},
		{"relative url", service.SaveURLInput{URL: "example.com/no-scheme"}},
		{"javascript url", service.SaveURLInput{URL: "javascript:alert(1)"}},
		{"oversized url", service.SaveURLInput{URL: longURL}},
		{"oversized title", service.SaveURLInput{URL: "https://example.com/t", Title: strings.Repeat("t", 501)}},
		{"oversized note", service.SaveURLInput{URL: "https://example.com/n", Note: strings.Repeat("n", 4001)}},
		{"invalid saved_via", service.SaveURLInput{URL: "https://example.com/via", SavedVia: "email", Wait: boolPtr(false)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.SaveURL(ctx, tc.input); !errors.Is(err, service.ErrInvalidInput) {
				t.Errorf("SaveURL error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

// TestSavedUpdateSavedConcurrentTitleAndNote proves concurrent title and note
// edits merge into the latest source_meta instead of overwriting each other.
func TestSavedUpdateSavedConcurrentTitleAndNote(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc, stream := newSavedTestService(t, d, http.DefaultClient, &savedEnqueuer{}, false)

	created, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:         "https://race-update.example/story",
		ContentHTML: readableSavedPage("Race update page", "raceupdateword"),
	})
	if err != nil {
		t.Fatalf("SaveURL: %v", err)
	}

	// Hold the single write connection so both edits read source_meta before
	// either one can write.
	blocker, err := d.Begin(ctx)
	if err != nil {
		t.Fatalf("begin write blocker: %v", err)
	}
	title := "Concurrent title"
	note := "Concurrent note"
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := svc.UpdateSaved(ctx, created.Article.ID, &title, nil)
		errs <- err
	}()
	go func() {
		defer wg.Done()
		_, err := svc.UpdateSaved(ctx, created.Article.ID, nil, &note)
		errs <- err
	}()
	time.Sleep(250 * time.Millisecond)
	if err := blocker.Rollback(); err != nil {
		t.Fatalf("release write blocker: %v", err)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent UpdateSaved calls did not finish")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent UpdateSaved: %v", err)
		}
	}

	article, err := stream.GetArticle(ctx, created.Article.ID)
	if err != nil {
		t.Fatalf("GetArticle: %v", err)
	}
	if article.Title != title {
		t.Errorf("Title = %q, want %q", article.Title, title)
	}
	if article.Note != note {
		t.Errorf("Note = %q, want %q", article.Note, note)
	}
	meta := savedSourceMeta(t, article.SourceMeta)
	if meta["title_source"] != "user" || meta["note"] != note {
		t.Errorf("source_meta = %+v, want user title_source and note %q", meta, note)
	}
}

// TestSavedFallbackTitleSourceRefetchUpgrade proves a bare content_html
// fragment is stored with a fallback title source, and refetching a page with
// an HTML title upgrades the title and flips the provenance.
func TestSavedFallbackTitleSourceRefetchUpgrade(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	server := &staticSavedServer{body: readableSavedPage("Titled after refetch", "refetchupgradeword")}
	upstream := httptest.NewServer(server)
	defer upstream.Close()
	svc, _ := newSavedTestService(t, d, savedServerClient(upstream), &savedEnqueuer{}, false)

	fragment := "<h2>Saved fragment heading</h2><p>" +
		strings.Repeat("Bare fragment prose without a document title. ", 20) + "</p>"
	created, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:         "https://fragment.example/story?utm_source=x",
		ContentHTML: fragment,
	})
	if err != nil {
		t.Fatalf("SaveURL fragment: %v", err)
	}
	if created.Article.ExtractionStatus != "ok" {
		t.Fatalf("fragment extraction_status = %q, want ok", created.Article.ExtractionStatus)
	}
	if created.Article.Title != "fragment.example/story" {
		t.Errorf("fragment title = %q, want the URL fallback title", created.Article.Title)
	}
	meta := savedSourceMeta(t, created.Article.SourceMeta)
	if meta["title_source"] != "fallback" {
		t.Errorf("fragment title_source = %v, want fallback", meta["title_source"])
	}

	refetched, err := svc.RefetchSaved(ctx, created.Article.ID)
	if err != nil {
		t.Fatalf("RefetchSaved: %v", err)
	}
	if refetched.Title != "Titled after refetch" {
		t.Errorf("refetched title = %q, want Titled after refetch", refetched.Title)
	}
	meta = savedSourceMeta(t, refetched.SourceMeta)
	if meta["title_source"] != "extracted" {
		t.Errorf("refetched title_source = %v, want extracted", meta["title_source"])
	}
}

func TestSavedServiceUpdateSaved(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc, _ := newSavedTestService(t, d, http.DefaultClient, &savedEnqueuer{}, false)

	created, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:         "https://update.example/story",
		ContentHTML: readableSavedPage("Update page", "updateword"),
	})
	if err != nil {
		t.Fatalf("SaveURL: %v", err)
	}
	if _, err := d.Exec(ctx, `UPDATE articles SET source_meta = json_set(source_meta, '$.custom', 'keep') WHERE id = ?`,
		created.Article.ID); err != nil {
		t.Fatalf("add custom meta: %v", err)
	}

	title := "  Edited title  "
	note := "  edited note  "
	updated, err := svc.UpdateSaved(ctx, created.Article.ID, &title, &note)
	if err != nil {
		t.Fatalf("UpdateSaved: %v", err)
	}
	if updated.Title != "Edited title" || updated.Note != "edited note" {
		t.Errorf("updated title/note = %q/%q", updated.Title, updated.Note)
	}
	meta := savedSourceMeta(t, updated.SourceMeta)
	if meta["title_source"] != "user" || meta["custom"] != "keep" {
		t.Errorf("updated source_meta = %+v, want user title_source and preserved custom", meta)
	}

	empty := ""
	cleared, err := svc.UpdateSaved(ctx, created.Article.ID, nil, &empty)
	if err != nil {
		t.Fatalf("UpdateSaved clear note: %v", err)
	}
	if cleared.Note != "" {
		t.Errorf("cleared Note = %q, want empty", cleared.Note)
	}
	if _, present := savedSourceMeta(t, cleared.SourceMeta)["note"]; present {
		t.Error("cleared source_meta still carries note")
	}

	blank := "   "
	if _, err := svc.UpdateSaved(ctx, created.Article.ID, &blank, nil); !errors.Is(err, service.ErrInvalidInput) {
		t.Errorf("UpdateSaved blank title error = %v, want ErrInvalidInput", err)
	}
	longTitle := strings.Repeat("x", 501)
	if _, err := svc.UpdateSaved(ctx, created.Article.ID, &longTitle, nil); !errors.Is(err, service.ErrInvalidInput) {
		t.Errorf("UpdateSaved long title error = %v, want ErrInvalidInput", err)
	}
	longNote := strings.Repeat("y", 4001)
	if _, err := svc.UpdateSaved(ctx, created.Article.ID, nil, &longNote); !errors.Is(err, service.ErrInvalidInput) {
		t.Errorf("UpdateSaved long note error = %v, want ErrInvalidInput", err)
	}
	if _, err := svc.UpdateSaved(ctx, 99999999, &title, nil); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("UpdateSaved missing error = %v, want ErrNotFound", err)
	}

	feedID := seedFeed(t, d, "Unsaved Feed")
	unsaved := seedArticle(t, d, feedID, articleSpec{Title: "Unsaved", PublishedAt: time.Now().UTC()})
	if _, err := svc.UpdateSaved(ctx, unsaved, &title, nil); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("UpdateSaved unsaved article error = %v, want ErrNotFound", err)
	}
}

func TestSavedServiceRefetchAndErrors(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	server := &staticSavedServer{body: readableSavedPage("Refetched Title", "refetchword")}
	upstream := httptest.NewServer(server)
	defer upstream.Close()
	queue := &savedEnqueuer{}
	svc, _ := newSavedTestService(t, d, savedServerClient(upstream), queue, true)

	created, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:      "https://refetch.example/story",
		Note:     "keep me",
		SavedVia: "shortcut",
		Wait:     boolPtr(false),
	})
	if err != nil {
		t.Fatalf("SaveURL: %v", err)
	}
	if _, err := d.Exec(ctx, `
		UPDATE articles
		SET source_meta = json_set(source_meta, '$.extraction_error', 'old failure')
		WHERE id = ?`, created.Article.ID); err != nil {
		t.Fatalf("seed prior extraction_error: %v", err)
	}
	refetched, err := svc.RefetchSaved(ctx, created.Article.ID)
	if err != nil {
		t.Fatalf("RefetchSaved: %v", err)
	}
	if refetched.ExtractionStatus != "ok" || !strings.Contains(refetched.ExtractedHTML, "refetchword") {
		t.Errorf("refetch extraction = %q/%q", refetched.ExtractionStatus, refetched.ExtractedHTML)
	}
	if refetched.Title != "Refetched Title" {
		t.Errorf("refetch title = %q, want Refetched Title", refetched.Title)
	}
	meta := savedSourceMeta(t, refetched.SourceMeta)
	if meta["title_source"] != "extracted" || meta["note"] != "keep me" || meta["saved_via"] != "shortcut" {
		t.Errorf("refetch source_meta = %+v, want extracted title_source and preserved note/saved_via", meta)
	}
	if _, present := meta["extraction_error"]; present {
		t.Errorf("refetch left extraction_error in source_meta: %v", meta["extraction_error"])
	}
	if queue.find("embed", "") == nil {
		t.Errorf("refetch success did not enqueue a fresh embed; jobs = %+v", queue.snapshot())
	}

	server.mu.Lock()
	server.code = http.StatusInternalServerError
	server.mu.Unlock()
	failed, err := svc.RefetchSaved(ctx, created.Article.ID)
	if err != nil {
		t.Fatalf("RefetchSaved failing page: %v", err)
	}
	if failed.ExtractionStatus != "failed" {
		t.Errorf("failed refetch status = %q, want failed", failed.ExtractionStatus)
	}
	if failed.ExtractionError == "" {
		t.Error("failed refetch ExtractionError is empty")
	}
	if !strings.Contains(failed.ExtractedHTML, "refetchword") {
		t.Error("failed refetch clobbered the previously extracted body")
	}

	if _, err := svc.RefetchSaved(ctx, 99999999); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("RefetchSaved missing error = %v, want ErrNotFound", err)
	}
	feedID := seedFeed(t, d, "Refetch Feed")
	unsaved := seedArticle(t, d, feedID, articleSpec{Title: "Unsaved refetch", PublishedAt: time.Now().UTC()})
	if _, err := svc.RefetchSaved(ctx, unsaved); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("RefetchSaved unsaved error = %v, want ErrNotFound", err)
	}
}

// TestSavedRefetchPreservesConcurrentNote proves RefetchSaved merges its
// extraction into the article's latest source_meta instead of overwriting a
// note saved while the page fetch was still in flight.
func TestSavedRefetchPreservesConcurrentNote(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	fetchStarted := make(chan struct{})
	releaseFetch := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(fetchStarted)
		<-releaseFetch
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readableSavedPage("Fetched after note", "latefetchword")))
	}))
	defer upstream.Close()

	svc, stream := newSavedTestService(t, d, savedServerClient(upstream), &savedEnqueuer{}, false)
	created, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:         "https://race-refetch.example/story",
		ContentHTML: readableSavedPage("Before refetch", "beforeword"),
	})
	if err != nil {
		t.Fatalf("SaveURL: %v", err)
	}

	refetched := make(chan error, 1)
	go func() {
		_, err := svc.RefetchSaved(ctx, created.Article.ID)
		refetched <- err
	}()
	select {
	case <-fetchStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("RefetchSaved never started its page fetch")
	}

	note := "saved while fetching"
	if _, err := svc.UpdateSaved(ctx, created.Article.ID, nil, &note); err != nil {
		t.Fatalf("UpdateSaved during refetch: %v", err)
	}
	close(releaseFetch)
	if err := <-refetched; err != nil {
		t.Fatalf("RefetchSaved: %v", err)
	}

	article, err := stream.GetArticle(ctx, created.Article.ID)
	if err != nil {
		t.Fatalf("GetArticle: %v", err)
	}
	if article.Note != note {
		t.Errorf("Note = %q, want concurrent note %q preserved", article.Note, note)
	}
	if meta := savedSourceMeta(t, article.SourceMeta); meta["note"] != note {
		t.Errorf("source_meta.note = %v, want %q", meta["note"], note)
	}
	if article.ExtractionStatus != "ok" || !strings.Contains(article.ExtractedText, "latefetchword") {
		t.Errorf("refetch extraction = %q/%q, want ok with latefetchword",
			article.ExtractionStatus, article.ExtractedText)
	}
}

func TestSavedServiceDeleteSaved(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc, _ := newSavedTestService(t, d, http.DefaultClient, &savedEnqueuer{}, false)

	manual, err := svc.SaveURL(ctx, service.SaveURLInput{
		URL:         "https://delete.example/manual",
		ContentHTML: readableSavedPage("Delete page", "deleteword"),
	})
	if err != nil {
		t.Fatalf("SaveURL manual: %v", err)
	}
	if err := svc.DeleteSaved(ctx, manual.Article.ID); err != nil {
		t.Fatalf("DeleteSaved manual: %v", err)
	}
	var count int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE id = ?`, manual.Article.ID).Scan(&count); err != nil {
		t.Fatalf("count manual: %v", err)
	}
	if count != 0 {
		t.Errorf("manual row count = %d, want 0 after delete", count)
	}
	if err := svc.DeleteSaved(ctx, manual.Article.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("DeleteSaved deleted manual error = %v, want ErrNotFound", err)
	}

	feedID := seedFeed(t, d, "Delete Feed")
	rss := seedArticle(t, d, feedID, articleSpec{Title: "RSS saved", PublishedAt: time.Now().UTC(), IsSaved: true})
	if err := svc.DeleteSaved(ctx, rss); err != nil {
		t.Fatalf("DeleteSaved rss: %v", err)
	}
	var isSaved bool
	var savedAt *time.Time
	if err := d.QueryRow(ctx, `SELECT is_saved, saved_at FROM articles WHERE id = ?`, rss).
		Scan(&isSaved, db.ScanNullTime(&savedAt)); err != nil {
		t.Fatalf("load rss row: %v", err)
	}
	if isSaved || savedAt != nil {
		t.Errorf("rss delete left saved=%v savedAt=%v, want false/nil", isSaved, savedAt)
	}
	if err := svc.DeleteSaved(ctx, rss); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("DeleteSaved unsaved rss error = %v, want ErrNotFound", err)
	}
}

func TestSavedServiceSSRFBookmarkPersists(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	client := feeds.NewSafeHTTPClient(5*time.Second, false)
	svc, _ := newSavedTestService(t, d, client, &savedEnqueuer{}, false)

	result, err := svc.SaveURL(ctx, service.SaveURLInput{URL: "http://127.0.0.1:9/private"})
	if err != nil {
		t.Fatalf("SaveURL SSRF: %v", err)
	}
	if !result.Created {
		t.Fatal("SSRF save Created = false, want bookmark persisted")
	}
	if result.Article.ExtractionStatus != "failed" {
		t.Errorf("SSRF extraction_status = %q, want failed", result.Article.ExtractionStatus)
	}
	meta := savedSourceMeta(t, result.Article.SourceMeta)
	if meta["extraction_error"] != "request blocked" {
		t.Errorf("SSRF extraction_error = %v, want request blocked", meta["extraction_error"])
	}
}

// TestSavedServicePersistsBookmarkWhenExtractionFails proves an HTTP error or
// non-HTML response still stores the bookmark, with the failure recorded as a
// concise extraction status and error.
func TestSavedServicePersistsBookmarkWhenExtractionFails(t *testing.T) {
	cases := []struct {
		name        string
		code        int
		contentType string
		wantStatus  string
		wantError   string
	}{
		{"forbidden", http.StatusForbidden, "text/html", "failed", "HTTP 403 Forbidden"},
		{"not found", http.StatusNotFound, "text/html", "failed", "HTTP 404 Not Found"},
		{"server error", http.StatusInternalServerError, "text/html", "failed", "HTTP 500 Internal Server Error"},
		{"pdf", http.StatusOK, "application/pdf", "skipped", `unsupported content type "application/pdf"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := db.NewTestDB(t)
			ctx := context.Background()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte("<html><body><p>not the article</p></body></html>"))
			}))
			defer upstream.Close()

			svc, stream := newSavedTestService(t, d, upstream.Client(), &savedEnqueuer{}, false)
			result, err := svc.SaveURL(ctx, service.SaveURLInput{URL: upstream.URL + "/story"})
			if err != nil {
				t.Fatalf("SaveURL: %v", err)
			}
			if !result.Created {
				t.Fatal("SaveURL Created = false, want the bookmark persisted")
			}
			if result.Article.ExtractionStatus != tc.wantStatus {
				t.Errorf("extraction_status = %q, want %q", result.Article.ExtractionStatus, tc.wantStatus)
			}
			meta := savedSourceMeta(t, result.Article.SourceMeta)
			if meta["extraction_error"] != tc.wantError {
				t.Errorf("source_meta extraction_error = %v, want %q", meta["extraction_error"], tc.wantError)
			}

			stored, err := stream.GetArticle(ctx, result.Article.ID)
			if err != nil {
				t.Fatalf("GetArticle persisted bookmark: %v", err)
			}
			if !stored.IsSaved || stored.FeedKind != "manual" || stored.ExtractionStatus != tc.wantStatus {
				t.Errorf("stored saved/kind/status = %v/%q/%q, want true/manual/%q",
					stored.IsSaved, stored.FeedKind, stored.ExtractionStatus, tc.wantStatus)
			}
		})
	}
}

// Saving a feed article fetches its full page. The page's own links must not
// replace the feed's, or an excerpt that cites another report would look like
// a post that only links to it.
func TestSavedFeedArticleKeepsFeedLinksAndRegroupsSources(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc, _ := newSavedTestService(t, d, http.DefaultClient, &savedEnqueuer{}, false)
	articleID := seedArticle(t, d, seedFeed(t, d, "Outlet"), articleSpec{Title: "Report", ContentText: "Short excerpt.", PublishedAt: time.Now()})
	seedCluster(t, d, "Story", time.Now(), articleID)
	execSeed(t, d, `UPDATE story_cluster_articles SET source_group_id = article_id`)
	execSeed(t, d, `UPDATE articles SET canonical_url = url, linked_urls = '["https://feed.example.com/story/1"]' WHERE id = ?`, articleID)

	page := strings.Replace(readableSavedPage("Report", "reportword"), "<p>",
		`<p><a href="https://rival.example.com/story/2">Rival report</a> `, 1)
	result, err := svc.SaveURL(ctx, service.SaveURLInput{URL: "https://example.com/articles/report", ContentHTML: page})
	if err != nil {
		t.Fatalf("SaveURL: %v", err)
	}
	if result.Article.ID != articleID || !strings.Contains(result.Article.ExtractedHTML, "rival.example.com") {
		t.Fatalf("saved article %d without the fetched page", result.Article.ID)
	}
	var links string
	var ungrouped bool
	if err := d.QueryRow(ctx, `SELECT a.linked_urls, sca.source_group_id IS NULL
		FROM articles a JOIN story_cluster_articles sca ON sca.article_id = a.id WHERE a.id = ?`, articleID).Scan(&links, &ungrouped); err != nil {
		t.Fatal(err)
	}
	if links != `["https://feed.example.com/story/1"]` {
		t.Errorf("linked_urls = %s, want the feed's link", links)
	}
	if !ungrouped {
		t.Error("fetched text kept its old source group")
	}
}
