package cli_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/cli"
	"github.com/obra/edition/internal/db"
)

func TestCLISearchArticleStreamClusterFeedbackCoverage(t *testing.T) {
	c := newCLITest(t, true)
	feedID := seedCLIFeed(t, c.db, "Tech Feed", "https://tech.example/feed.xml")
	now := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)
	richHTML := `<h2>Section</h2><p>Hello <strong>world</strong> and <a href="https://example.com/link">link text</a>.</p><ul><li>First item</li><li>Second item</li></ul><p>rust memory safety</p>`
	rustID := seedCLIArticle(t, c.db, feedID, cliArticleSpec{
		Title:         "Rust ownership",
		ContentText:   "rust memory safety",
		ContentHTML:   richHTML,
		ExtractedHTML: richHTML,
		ExtractedText: "rust memory safety",
		PublishedAt:   now,
		SourceMeta:    `{"site_name":"Tech Site"}`,
	})
	sqliteID := seedCLIArticle(t, c.db, feedID, cliArticleSpec{
		Title:       "SQLite WAL",
		ContentText: "sqlite database tuning",
		ContentHTML: "<p>sqlite database tuning</p>",
		PublishedAt: now.Add(-time.Hour),
	})
	seedEmbedding(t, c.db, rustID, []float32{1, 0})
	seedEmbedding(t, c.db, sqliteID, []float32{0.1, 0.9})

	// Hybrid search (default) with semantic availability.
	res := c.runAPI("search", "rust")
	if res.code != cli.ExitOK {
		t.Fatalf("search exit = %d, stderr = %s", res.code, res.stderr)
	}
	searchResp := decodeJSONMap(t, res.stdout)
	if searchResp["mode"] != "hybrid" || searchResp["effective_mode"] != "hybrid" || searchResp["semantic_available"] != true {
		t.Fatalf("search metadata = %v", searchResp)
	}
	hits := searchResp["items"].([]any)
	if len(hits) != 1 {
		t.Fatalf("search hits = %v", hits)
	}
	hit := hits[0].(map[string]any)
	if hit["match_type"] != "both" || hit["similarity"] == nil {
		t.Fatalf("hybrid hit = %v", hit)
	}
	if hit["article"].(map[string]any)["title"] != "Rust ownership" {
		t.Fatalf("hybrid hit article = %v", hit["article"])
	}

	// Explicit FTS and semantic modes.
	res = c.runAPI("search", "rust", "--mode", "fts")
	fts := decodeJSONMap(t, res.stdout)
	if fts["effective_mode"] != "fts" {
		t.Fatalf("fts metadata = %v", fts)
	}
	ftsHit := fts["items"].([]any)[0].(map[string]any)
	if ftsHit["match_type"] != "fts" || ftsHit["similarity"] != nil {
		t.Fatalf("fts hit = %v", ftsHit)
	}
	res = c.runAPI("search", "rust", "--mode", "semantic")
	sem := decodeJSONMap(t, res.stdout)
	if sem["effective_mode"] != "semantic" {
		t.Fatalf("semantic metadata = %v", sem)
	}
	semHit := sem["items"].([]any)[0].(map[string]any)
	if semHit["match_type"] != "semantic" || semHit["similarity"] == nil {
		t.Fatalf("semantic hit = %v", semHit)
	}
	// Scope and filter flags are forwarded.
	res = c.runAPI("search", "rust", "--scope", "feed", "--id", fmtInt(feedID), "--filter", "unread", "--limit", "5")
	scoped := decodeJSONMap(t, res.stdout)
	if scoped["scope"] != "feed" || scoped["filter"] != "unread" || int(scoped["scope_id"].(float64)) != int(feedID) {
		t.Fatalf("scoped search = %v", scoped)
	}
	res = c.runAPI("search", "rust", "--scope", "topic")
	if res.code != cli.ExitUsage {
		t.Fatalf("topic scope without id exit = %d, want %d; stderr = %s", res.code, cli.ExitUsage, res.stderr)
	}

	// article get formats.
	res = c.runAPI("article", "get", fmtInt(rustID), "--format", "markdown")
	if res.code != cli.ExitOK {
		t.Fatalf("article markdown exit = %d, stderr = %s", res.code, res.stderr)
	}
	md := res.stdout
	if !strings.Contains(md, "# Rust ownership") || !strings.Contains(md, "## Section") ||
		!strings.Contains(md, "**world**") || !strings.Contains(md, "[link text](https://example.com/link)") ||
		!strings.Contains(md, "- First item") || strings.Contains(md, "<h2>") {
		t.Fatalf("markdown render = %q", md)
	}
	res = c.runAPI("article", "get", fmtInt(rustID), "--format", "text")
	if res.code != cli.ExitOK {
		t.Fatalf("article text exit = %d, stderr = %s", res.code, res.stderr)
	}
	text := res.stdout
	if !strings.Contains(text, "Section") || !strings.Contains(text, "Hello world and link text") ||
		!strings.Contains(text, "First item") || strings.Contains(text, "<") {
		t.Fatalf("text render = %q", text)
	}
	res = c.runAPI("article", "get", fmtInt(rustID), "--format", "html")
	if res.code != cli.ExitOK || !strings.Contains(res.stdout, "<h2>Section</h2>") {
		t.Fatalf("html render code=%d stdout=%q stderr=%s", res.code, res.stdout, res.stderr)
	}
	res = c.runAPI("article", "get", fmtInt(rustID), "--format", "json")
	if res.code != cli.ExitOK {
		t.Fatalf("article json exit = %d, stderr = %s", res.code, res.stderr)
	}
	if obj := decodeJSONMap(t, res.stdout); obj["content_html"] != richHTML {
		t.Fatalf("article json = %v", obj)
	}
	c.tty = true
	res = c.runAPI("article", "get", fmtInt(rustID))
	if res.code != cli.ExitOK || !strings.Contains(res.stdout, "# Rust ownership") || strings.HasPrefix(strings.TrimSpace(res.stdout), "{") {
		t.Fatalf("tty article default = code %d stdout=%q", res.code, res.stdout)
	}
	c.tty = false

	// Single read/unread uses per-article endpoints; batch uses read-bulk and stdin.
	res = c.runAPI("article", "read", fmtInt(rustID))
	if res.code != cli.ExitOK {
		t.Fatalf("article read exit = %d, stderr = %s", res.code, res.stderr)
	}
	var isRead bool
	if err := c.db.QueryRow(c.ctx, `SELECT is_read FROM articles WHERE id = ?`, rustID).Scan(&isRead); err != nil || !isRead {
		t.Fatalf("single read is_read=%v err=%v", isRead, err)
	}
	res = c.runAPI("article", "unread", fmtInt(rustID))
	if res.code != cli.ExitOK {
		t.Fatalf("article unread exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT is_read FROM articles WHERE id = ?`, rustID).Scan(&isRead); err != nil || isRead {
		t.Fatalf("single unread is_read=%v err=%v", isRead, err)
	}
	res = c.runAPI("article", "read", fmtInt(rustID), fmtInt(sqliteID))
	if res.code != cli.ExitOK {
		t.Fatalf("batch read exit = %d, stderr = %s", res.code, res.stderr)
	}
	var unreadCount int
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM articles WHERE id IN (?, ?) AND NOT is_read`, rustID, sqliteID).Scan(&unreadCount); err != nil || unreadCount != 0 {
		t.Fatalf("batch read unread=%d err=%v", unreadCount, err)
	}
	c.stdin = strings.NewReader(fmtInt(rustID) + "\n" + fmtInt(sqliteID) + "\n")
	c.stdinTTY = false
	res = c.runAPI("article", "unread", "-")
	if res.code != cli.ExitOK {
		t.Fatalf("stdin unread exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM articles WHERE id IN (?, ?) AND NOT is_read`, rustID, sqliteID).Scan(&unreadCount); err != nil || unreadCount != 2 {
		t.Fatalf("stdin unread unread=%d err=%v", unreadCount, err)
	}

	// Save/unsave.
	res = c.runAPI("article", "save", fmtInt(rustID))
	if res.code != cli.ExitOK {
		t.Fatalf("article save exit = %d, stderr = %s", res.code, res.stderr)
	}
	var isSaved bool
	if err := c.db.QueryRow(c.ctx, `SELECT is_saved FROM articles WHERE id = ?`, rustID).Scan(&isSaved); err != nil || !isSaved {
		t.Fatalf("article save is_saved=%v err=%v", isSaved, err)
	}
	res = c.runAPI("article", "unsave", fmtInt(rustID))
	if res.code != cli.ExitOK {
		t.Fatalf("article unsave exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT is_saved FROM articles WHERE id = ?`, rustID).Scan(&isSaved); err != nil || isSaved {
		t.Fatalf("article unsave is_saved=%v err=%v", isSaved, err)
	}

	// Cluster read/unread.
	otherFeed := seedCLIFeed(t, c.db, "Cluster Feed", "https://cluster.example/feed.xml")
	c1 := seedCLIArticle(t, c.db, otherFeed, cliArticleSpec{Title: "Cluster One", PublishedAt: now})
	c2 := seedCLIArticle(t, c.db, otherFeed, cliArticleSpec{Title: "Cluster Two", PublishedAt: now})
	var clusterID int64
	if err := c.db.WriteQueryRow(c.ctx, `
		INSERT INTO story_clusters (headline, overview_html, first_published_at, last_published_at)
		VALUES ('Cluster Headline', '<p>overview</p>', ?, ?) RETURNING id`,
		db.FormatTime(now.Add(-time.Hour)), db.FormatTime(now)).Scan(&clusterID); err != nil {
		t.Fatalf("seed cluster: %v", err)
	}
	for _, id := range []int64{c1, c2} {
		if _, err := c.db.Exec(c.ctx, `INSERT INTO story_cluster_articles (cluster_id, article_id) VALUES (?, ?)`, clusterID, id); err != nil {
			t.Fatalf("seed cluster member: %v", err)
		}
	}
	res = c.runAPI("cluster", "read", fmtInt(clusterID))
	if res.code != cli.ExitOK {
		t.Fatalf("cluster read exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM articles WHERE id IN (?, ?) AND NOT is_read`, c1, c2).Scan(&unreadCount); err != nil || unreadCount != 0 {
		t.Fatalf("cluster read unread=%d err=%v", unreadCount, err)
	}
	res = c.runAPI("cluster", "unread", fmtInt(clusterID))
	if res.code != cli.ExitOK {
		t.Fatalf("cluster unread exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM articles WHERE id IN (?, ?) AND NOT is_read`, c1, c2).Scan(&unreadCount); err != nil || unreadCount != 2 {
		t.Fatalf("cluster unread unread=%d err=%v", unreadCount, err)
	}

	// Feedback up/down/clear.
	for _, tc := range []struct {
		action string
		want   int
	}{{"up", 1}, {"down", -1}, {"clear", 0}} {
		res = c.runAPI("feedback", "article", fmtInt(rustID), tc.action)
		if res.code != cli.ExitOK {
			t.Fatalf("feedback %s exit = %d, stderr = %s", tc.action, res.code, res.stderr)
		}
		var value int
		if err := c.db.QueryRow(c.ctx, `SELECT COALESCE((SELECT value FROM feedback WHERE target_type = 'article' AND target_id = ?), 0)`, rustID).Scan(&value); err != nil || value != tc.want {
			t.Fatalf("feedback %s value=%d err=%v", tc.action, value, err)
		}
	}

	// Coverage endpoints.
	for _, args := range [][]string{
		{"coverage", "article", fmtInt(rustID)},
		{"coverage", "cluster", fmtInt(clusterID), "--refresh"},
	} {
		res = c.runAPI(args...)
		if res.code != cli.ExitOK {
			t.Fatalf("%v exit = %d, stderr = %s", args, res.code, res.stderr)
		}
		cov := decodeJSONMap(t, res.stdout)
		if _, ok := cov["items"]; !ok {
			t.Fatalf("%v output = %v", args, cov)
		}
	}

	res = c.runAPI("compare", fmtInt(clusterID))
	if res.code != cli.ExitOK {
		t.Fatalf("compare exit = %d, stderr = %s", res.code, res.stderr)
	}
	if got := decodeJSONMap(t, res.stdout); got["status"] != "none" || got["ai_available"] != true {
		t.Fatalf("compare output = %v", got)
	}
	// Only a request to compare groups the sources first, and these turn out
	// to be one source.
	res = c.runAPI("compare", fmtInt(clusterID), "--generate")
	if res.code != cli.ExitOK {
		t.Fatalf("compare --generate exit = %d, stderr = %s", res.code, res.stderr)
	}
	if got := decodeJSONMap(t, res.stdout); got["status"] != "same_text" {
		t.Fatalf("compare --generate output = %v", got)
	}

	// Stream filters.
	res = c.runAPI("stream", "--scope", "feed", "--id", fmtInt(feedID), "--filter", "unread", "--sort", "chrono", "--limit", "5", "--q", "rust")
	if res.code != cli.ExitOK {
		t.Fatalf("stream filters exit = %d, stderr = %s", res.code, res.stderr)
	}
	page := decodeJSONMap(t, res.stdout)
	if len(page["items"].([]any)) != 1 {
		t.Fatalf("filtered stream items = %v", page["items"])
	}

	// stream mark-all-read dry-run fetches sidebar but does not POST.
	dryFeed := seedCLIFeed(t, c.db, "Dry Feed", "https://dry.example/feed.xml")
	dryArticle := seedCLIArticle(t, c.db, dryFeed, cliArticleSpec{Title: "Dry Unread", PublishedAt: now})
	res = c.runAPI("stream", "mark-all-read", "--scope", "feed", "--id", fmtInt(dryFeed), "--dry-run")
	if res.code != cli.ExitOK {
		t.Fatalf("mark-all-read dry-run exit = %d, stderr = %s", res.code, res.stderr)
	}
	dry := decodeJSONMap(t, res.stdout)
	if dry["dry_run"] != true || dry["scope"] != "feed" || int(dry["id"].(float64)) != int(dryFeed) {
		t.Fatalf("dry-run output = %v", dry)
	}
	if _, ok := dry["sidebar"]; !ok {
		t.Fatalf("dry-run output missing sidebar preview: %v", dry)
	}
	var dryRead bool
	if err := c.db.QueryRow(c.ctx, `SELECT is_read FROM articles WHERE id = ?`, dryArticle).Scan(&dryRead); err != nil || dryRead {
		t.Fatalf("dry-run marked article read: %v err=%v", dryRead, err)
	}

	// Real mark-all-read.
	res = c.runAPI("stream", "mark-all-read", "--scope", "feed", "--id", fmtInt(dryFeed), "--all")
	if res.code != cli.ExitOK {
		t.Fatalf("mark-all-read exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT is_read FROM articles WHERE id = ?`, dryArticle).Scan(&dryRead); err != nil || !dryRead {
		t.Fatalf("mark-all-read did not mark read: %v err=%v", dryRead, err)
	}
	res = c.runAPI("stream", "mark-all-read", "--before", "not-a-time")
	if res.code != cli.ExitUsage {
		t.Fatalf("bad --before exit = %d, want %d; stderr = %s", res.code, cli.ExitUsage, res.stderr)
	}
}

func newCLIFeedSite(t *testing.T) *httptest.Server {
	t.Helper()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><link rel="alternate" type="application/rss+xml" title="Site Feed" href="/feed.xml"></head><body>site</body></html>`))
		case strings.HasSuffix(r.URL.Path, ".xml"):
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>Site Feed</title><link>` + "http://example.com" + `</link><description>feed</description></channel></rss>`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	return site
}

func TestCLIFeedsTopicsPromptsEditionsSchemaGuideHelp(t *testing.T) {
	c := newCLITest(t, true)
	site := newCLIFeedSite(t)

	// feeds discover.
	res := c.runAPI("feeds", "discover", site.URL+"/")
	if res.code != cli.ExitOK {
		t.Fatalf("feeds discover exit = %d, stderr = %s", res.code, res.stderr)
	}
	discovered := decodeJSONArray(t, res.stdout)
	if len(discovered) == 0 || !strings.Contains(discovered[0].(map[string]any)["url"].(string), "/feed.xml") {
		t.Fatalf("discovered feeds = %v", discovered)
	}

	// feeds add + category.
	var categoryID int64
	if err := c.db.WriteQueryRow(c.ctx, `INSERT INTO categories (name) VALUES ('Tech') RETURNING id`).Scan(&categoryID); err != nil {
		t.Fatalf("seed category: %v", err)
	}
	res = c.runAPI("feeds", "add", site.URL+"/feed.xml", "--title", "Added Feed", "--category-id", fmtInt(categoryID))
	if res.code != cli.ExitOK {
		t.Fatalf("feeds add exit = %d, stderr = %s", res.code, res.stderr)
	}
	feedObj := decodeJSONMap(t, res.stdout)
	feedID := int64(feedObj["id"].(float64))
	if feedObj["title"] != "Added Feed" || int64(feedObj["category_id"].(float64)) != categoryID {
		t.Fatalf("added feed = %v", feedObj)
	}
	res = c.runAPI("feeds")
	if res.code != cli.ExitOK {
		t.Fatalf("feeds list exit = %d, stderr = %s", res.code, res.stderr)
	}
	feeds := decodeJSONArray(t, res.stdout)
	found := false
	for _, raw := range feeds {
		if int64(raw.(map[string]any)["id"].(float64)) == feedID {
			found = true
		}
	}
	if !found {
		t.Fatalf("feeds list missing added feed: %v", feeds)
	}

	// feeds update: title, url, category name, paused.
	res = c.runAPI("feeds", "update", fmtInt(feedID), "--title", "Renamed Feed", "--url", site.URL+"/feed2.xml", "--category-name", "NewCat", "--paused", "true")
	if res.code != cli.ExitOK {
		t.Fatalf("feeds update exit = %d, stderr = %s", res.code, res.stderr)
	}
	updated := decodeJSONMap(t, res.stdout)
	if updated["title"] != "Renamed Feed" || updated["url"] != site.URL+"/feed2.xml" || updated["category_name"] != "NewCat" || updated["paused"] != true {
		t.Fatalf("updated feed = %v", updated)
	}
	res = c.runAPI("feeds", "update", fmtInt(feedID), "--clear-category", "--paused", "false")
	if res.code != cli.ExitOK {
		t.Fatalf("feeds clear category exit = %d, stderr = %s", res.code, res.stderr)
	}
	updated = decodeJSONMap(t, res.stdout)
	if _, hasCat := updated["category_id"]; hasCat || updated["paused"] != false {
		t.Fatalf("cleared category feed = %v", updated)
	}

	// feeds delete --dry-run and real delete.
	res = c.runAPI("feeds", "delete", fmtInt(feedID), "--dry-run")
	if res.code != cli.ExitOK {
		t.Fatalf("feeds delete dry-run exit = %d, stderr = %s", res.code, res.stderr)
	}
	dryFeed := decodeJSONMap(t, res.stdout)
	if dryFeed["dry_run"] != true {
		t.Fatalf("feeds delete dry-run = %v", dryFeed)
	}
	var unsub int64
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM feeds WHERE id = ? AND unsubscribed_at IS NULL`, feedID).Scan(&unsub); err != nil || unsub != 1 {
		t.Fatalf("dry-run unsubscribed feed: count=%d err=%v", unsub, err)
	}
	res = c.runAPI("feeds", "delete", fmtInt(feedID))
	if res.code != cli.ExitOK {
		t.Fatalf("feeds delete exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM feeds WHERE id = ? AND unsubscribed_at IS NULL`, feedID).Scan(&unsub); err != nil || unsub != 0 {
		t.Fatalf("deleted feed still active: count=%d err=%v", unsub, err)
	}

	// feeds opml-export honors raw XML format even on non-TTY; --out writes a file.
	res = c.runAPI("feeds", "opml-export")
	if res.code != cli.ExitOK {
		t.Fatalf("opml export exit = %d, stderr = %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stdout, "<opml") {
		t.Fatalf("opml export output = %q", res.stdout)
	}
	outPath := filepath.Join(t.TempDir(), "feeds.opml")
	res = c.runAPI("feeds", "opml-export", "--out", outPath)
	if res.code != cli.ExitOK {
		t.Fatalf("opml export --out exit = %d, stderr = %s", res.code, res.stderr)
	}
	written, err := os.ReadFile(outPath)
	if err != nil || !strings.Contains(string(written), "<opml") {
		t.Fatalf("opml out file err=%v content=%q", err, written)
	}

	// feeds opml-import sends raw OPML over HTTP (file and stdin).
	opmlPath := filepath.Join(t.TempDir(), "import.opml")
	opmlBody := `<?xml version="1.0"?><opml version="2.0"><head><title>Import</title></head><body><outline text="Imported Feed" title="Imported Feed" type="rss" xmlUrl="https://import.example/one.xml"/></body></opml>`
	if err := os.WriteFile(opmlPath, []byte(opmlBody), 0o600); err != nil {
		t.Fatal(err)
	}
	res = c.runAPI("feeds", "opml-import", opmlPath)
	if res.code != cli.ExitOK {
		t.Fatalf("opml import exit = %d, stderr = %s", res.code, res.stderr)
	}
	if imp := decodeJSONMap(t, res.stdout); int(imp["imported"].(float64)) != 1 {
		t.Fatalf("opml import output = %v", imp)
	}
	c.stdin = strings.NewReader(`<?xml version="1.0"?><opml version="2.0"><head><title>Import</title></head><body><outline text="Stdin Feed" title="Stdin Feed" type="rss" xmlUrl="https://import.example/two.xml"/></body></opml>`)
	c.stdinTTY = false
	res = c.runAPI("feeds", "opml-import", "-")
	if res.code != cli.ExitOK {
		t.Fatalf("opml import stdin exit = %d, stderr = %s", res.code, res.stderr)
	}
	var importedFeeds int
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM feeds WHERE url IN ('https://import.example/one.xml', 'https://import.example/two.xml')`).Scan(&importedFeeds); err != nil || importedFeeds != 2 {
		t.Fatalf("imported feeds = %d err=%v", importedFeeds, err)
	}

	// topics list/create/preview/update/delete.
	res = c.runAPI("topics")
	if res.code != cli.ExitOK {
		t.Fatalf("topics list exit = %d, stderr = %s", res.code, res.stderr)
	}
	if arr := decodeJSONArray(t, res.stdout); len(arr) != 0 {
		t.Fatalf("initial topics = %v", arr)
	}
	res = c.runAPI("topics", "create", "--name", "Databases", "--prompt", "Track databases")
	if res.code != cli.ExitOK {
		t.Fatalf("topics create exit = %d, stderr = %s", res.code, res.stderr)
	}
	topic := decodeJSONMap(t, res.stdout)
	topicID := int64(topic["id"].(float64))
	if topic["name"] != "Databases" || topic["prompt"] != "Track databases" {
		t.Fatalf("created topic = %v", topic)
	}
	res = c.runAPI("topics", "preview", "--name", "Databases", "--prompt", "Track databases")
	if res.code != cli.ExitOK {
		t.Fatalf("topics preview exit = %d, stderr = %s", res.code, res.stderr)
	}
	preview := decodeJSONMap(t, res.stdout)
	if _, ok := preview["matches"]; !ok {
		t.Fatalf("topics preview = %v", preview)
	}
	res = c.runAPI("topics", "update", fmtInt(topicID), "--name", "DBs", "--prompt", "Track DBs")
	if res.code != cli.ExitOK {
		t.Fatalf("topics update exit = %d, stderr = %s", res.code, res.stderr)
	}
	if updatedTopic := decodeJSONMap(t, res.stdout); updatedTopic["name"] != "DBs" || updatedTopic["prompt"] != "Track DBs" {
		t.Fatalf("updated topic = %v", updatedTopic)
	}
	res = c.runAPI("topics", "delete", fmtInt(topicID), "--dry-run")
	if res.code != cli.ExitOK {
		t.Fatalf("topics delete dry-run exit = %d, stderr = %s", res.code, res.stderr)
	}
	res = c.runAPI("topics", "delete", fmtInt(topicID))
	if res.code != cli.ExitOK {
		t.Fatalf("topics delete exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM topics WHERE id = ?`, topicID).Scan(&importedFeeds); err != nil || importedFeeds != 0 {
		t.Fatalf("topic not deleted: count=%d err=%v", importedFeeds, err)
	}

	// prompts list/get/set/reset.
	res = c.runAPI("prompts")
	if res.code != cli.ExitOK {
		t.Fatalf("prompts list exit = %d, stderr = %s", res.code, res.stderr)
	}
	promptList := decodeJSONMap(t, res.stdout)
	prompts := promptList["prompts"].([]any)
	if len(prompts) == 0 {
		t.Fatal("prompts list empty")
	}
	promptKey := prompts[0].(map[string]any)["key"].(string)
	res = c.runAPI("prompts", "get", promptKey)
	if res.code != cli.ExitOK {
		t.Fatalf("prompts get exit = %d, stderr = %s", res.code, res.stderr)
	}
	if got := decodeJSONMap(t, res.stdout); got["key"] != promptKey {
		t.Fatalf("prompt get = %v", got)
	}
	res = c.runAPI("prompts", "get", "no_such_prompt")
	if res.code != cli.ExitNotFound {
		t.Fatalf("prompts missing get exit = %d, want %d; stderr = %s", res.code, cli.ExitNotFound, res.stderr)
	}
	res = c.runAPI("prompts", "set", promptKey, "--prompt", "custom inline prompt")
	if res.code != cli.ExitOK {
		t.Fatalf("prompts set exit = %d, stderr = %s", res.code, res.stderr)
	}
	if got := decodeJSONMap(t, res.stdout); got["prompt"] != "custom inline prompt" || got["is_custom"] != true {
		t.Fatalf("prompt set = %v", got)
	}
	c.stdin = strings.NewReader("custom file prompt")
	c.stdinTTY = false
	res = c.runAPI("prompts", "set", promptKey, "--file", "-")
	if res.code != cli.ExitOK {
		t.Fatalf("prompts set file exit = %d, stderr = %s", res.code, res.stderr)
	}
	if got := decodeJSONMap(t, res.stdout); got["prompt"] != "custom file prompt" {
		t.Fatalf("prompt set file = %v", got)
	}
	res = c.runAPI("prompts", "reset", promptKey)
	if res.code != cli.ExitOK {
		t.Fatalf("prompts reset exit = %d, stderr = %s", res.code, res.stderr)
	}
	if got := decodeJSONMap(t, res.stdout); got["prompt"] == "custom file prompt" || got["is_custom"] != false {
		t.Fatalf("prompt reset = %v", got)
	}

	// editions latest/list/show/refresh.
	start := db.FormatTime(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))
	end := db.FormatTime(time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC))
	var editionID int64
	if err := c.db.WriteQueryRow(c.ctx, `
		INSERT INTO editions (cadence, title, period_start, period_end, summary_md, summary_html, source_article_count)
		VALUES ('edition', 'Test Edition', ?, ?, 'summary md', '<p>summary html</p>', 3) RETURNING id`,
		start, end).Scan(&editionID); err != nil {
		t.Fatalf("seed edition: %v", err)
	}
	for _, args := range [][]string{
		{"edition"},
		{"edition", "latest"},
		{"latest"},
	} {
		res = c.runAPI(args...)
		if res.code != cli.ExitOK {
			t.Fatalf("%v exit = %d, stderr = %s", args, res.code, res.stderr)
		}
		latest := decodeJSONMap(t, res.stdout)
		edition, ok := latest["edition"].(map[string]any)
		if !ok || int64(edition["id"].(float64)) != editionID {
			t.Fatalf("%v latest = %v", args, latest)
		}
	}
	res = c.runAPI("edition", "list")
	if res.code != cli.ExitOK {
		t.Fatalf("edition list exit = %d, stderr = %s", res.code, res.stderr)
	}
	if list := decodeJSONArray(t, res.stdout); len(list) != 1 {
		t.Fatalf("edition list = %v", list)
	}
	res = c.runAPI("edition", "show", fmtInt(editionID))
	if res.code != cli.ExitOK {
		t.Fatalf("edition show exit = %d, stderr = %s", res.code, res.stderr)
	}
	if shown := decodeJSONMap(t, res.stdout); shown["title"] != "Test Edition" {
		t.Fatalf("edition show = %v", shown)
	}
	res = c.runAPI("edition", "refresh")
	if res.code != cli.ExitOK {
		t.Fatalf("edition refresh exit = %d, stderr = %s", res.code, res.stderr)
	}
	if refreshed := decodeJSONMap(t, res.stdout); refreshed["status"] == "" {
		t.Fatalf("edition refresh = %v", refreshed)
	}

	// schema describes commands, flags, exit codes, and conventions.
	res = c.runAPI("schema")
	if res.code != cli.ExitOK {
		t.Fatalf("schema exit = %d, stderr = %s", res.code, res.stderr)
	}
	schema := decodeJSONMap(t, res.stdout)
	for _, key := range []string{"commands", "global_flags", "exit_codes", "conventions"} {
		if _, ok := schema[key]; !ok {
			t.Fatalf("schema missing %q: %v", key, schema)
		}
	}
	exitCodes := schema["exit_codes"].(map[string]any)
	for _, code := range []string{"0", "1", "2", "3", "4", "5"} {
		if _, ok := exitCodes[code]; !ok {
			t.Fatalf("schema exit_codes missing %s: %v", code, exitCodes)
		}
	}
	commandNames := map[string]map[string]any{}
	for _, raw := range schema["commands"].([]any) {
		cmd := raw.(map[string]any)
		commandNames[cmd["name"].(string)] = cmd
		if cmd["usage"] == nil || cmd["summary"] == nil {
			t.Fatalf("schema command incomplete: %v", cmd)
		}
		examples := cmd["examples"].([]any)
		if len(examples) == 0 {
			t.Fatalf("schema command %s has no examples", cmd["name"])
		}
		if subs, ok := cmd["subcommands"].([]any); ok {
			for _, sraw := range subs {
				sub := sraw.(map[string]any)
				if sub["usage"] == nil || len(sub["examples"].([]any)) == 0 {
					t.Fatalf("schema subcommand incomplete: %v", sub)
				}
			}
		}
	}
	for _, name := range []string{"auth", "health", "save", "saved", "edition", "stream", "search", "article", "cluster", "feedback", "coverage", "compare", "feeds", "topics", "prompts", "schema", "agent-guide"} {
		if _, ok := commandNames[name]; !ok {
			t.Fatalf("schema missing command %q", name)
		}
	}

	// agent-guide emits plain text even on non-TTY.
	res = c.runAPI("agent-guide")
	if res.code != cli.ExitOK {
		t.Fatalf("agent-guide exit = %d, stderr = %s", res.code, res.stderr)
	}
	if strings.HasPrefix(strings.TrimSpace(res.stdout), "{") || !strings.Contains(res.stdout, "auth configure") ||
		!strings.Contains(res.stdout, "--token") || !strings.Contains(res.stdout, "--fields") ||
		!strings.Contains(res.stdout, "--ndjson") || !strings.Contains(res.stdout, "schema") || !strings.Contains(res.stdout, "agent-guide") {
		t.Fatalf("agent-guide output = %q", res.stdout)
	}

	// Help works for every command and subcommand with concrete examples.
	helpPaths := [][]string{
		{"auth"}, {"auth", "status"}, {"auth", "configure"}, {"auth", "login"},
		{"health"}, {"save"},
		{"saved"}, {"saved", "list"}, {"saved", "update"}, {"saved", "archive"}, {"saved", "delete"}, {"saved", "refetch"},
		{"edition"}, {"edition", "latest"}, {"edition", "list"}, {"edition", "show"}, {"edition", "refresh"},
		{"stream"}, {"stream", "mark-all-read"}, {"search"},
		{"article"}, {"article", "get"}, {"article", "read"}, {"article", "unread"}, {"article", "save"}, {"article", "unsave"},
		{"cluster"}, {"cluster", "read"}, {"cluster", "unread"}, {"feedback"},
		{"coverage"}, {"coverage", "article"}, {"coverage", "cluster"}, {"compare"},
		{"feeds"}, {"feeds", "list"}, {"feeds", "discover"}, {"feeds", "add"}, {"feeds", "update"}, {"feeds", "delete"}, {"feeds", "opml-export"}, {"feeds", "opml-import"},
		{"topics"}, {"topics", "list"}, {"topics", "create"}, {"topics", "preview"}, {"topics", "update"}, {"topics", "delete"},
		{"prompts"}, {"prompts", "list"}, {"prompts", "get"}, {"prompts", "set"}, {"prompts", "reset"},
		{"schema"}, {"agent-guide"},
	}
	for _, path := range helpPaths {
		args := append(append([]string{}, path...), "--help")
		res = c.run(args...)
		if res.code != cli.ExitOK {
			t.Fatalf("help %v exit = %d, stderr = %s", path, res.code, res.stderr)
		}
		if !strings.Contains(res.stdout, "Usage:") || !strings.Contains(res.stdout, "Example") {
			t.Fatalf("help %v output = %q", path, res.stdout)
		}
		if res.stderr != "" {
			t.Fatalf("help %v wrote stderr = %q", path, res.stderr)
		}
	}
	res = c.run("help", "search")
	if res.code != cli.ExitOK || !strings.Contains(res.stdout, "Usage:") || !strings.Contains(res.stdout, "Example") {
		t.Fatalf("help search = code %d stdout=%q stderr=%s", res.code, res.stdout, res.stderr)
	}
}

var _ = json.Marshal
var _ = context.Background
