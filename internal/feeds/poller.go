package feeds

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"
	"github.com/mmcdole/gofeed/atom"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/rules"
)

const (
	pollRequestTimeout     = 30 * time.Second
	pollMaxBodyBytes       = 10 << 20
	pollUserAgent          = "Edition/1.0"
	pollRunInterval        = 30 * time.Second
	pollActiveIntervalSec  = 900
	pollMinIdleIntervalSec = 1800
	pollMaxIdleIntervalSec = 7200
	pollErrorBaseSeconds   = 15 * 60
	pollErrorMaxSeconds    = 24 * 60 * 60
)

// Poller fetches due feeds, stores new articles, and enqueues the hydration or
// embedding jobs that follow an insert.
type Poller struct {
	db         *db.DB
	client     *http.Client
	enqueuer   model.JobEnqueuer
	discoverer model.FeedDiscoverer
	workers    int
}

// NewPoller builds a Poller that stores state in d and fetches feeds with
// httpClient. A nil httpClient uses http.DefaultClient, a nil enqueuer skips
// job enqueueing, and workers <= 0 is treated as 1.
func NewPoller(d *db.DB, httpClient *http.Client, enqueuer model.JobEnqueuer, workers int) *Poller {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if workers <= 0 {
		workers = 1
	}
	return &Poller{db: d, client: httpClient, enqueuer: enqueuer, workers: workers}
}

// WithDiscoverer enables unambiguous 404 feed auto-rediscovery.
func (p *Poller) WithDiscoverer(discoverer model.FeedDiscoverer) *Poller {
	p.discoverer = discoverer
	return p
}

var _ model.FeedPollerTrigger = (*Poller)(nil)

// pollFeed is the feed state one poll needs before making a request.
type pollFeed struct {
	kind            string
	url             string
	siteURL         string
	etag            string
	lastModified    string
	pollIntervalSec int
	errorCount      int
	lastError       string
	unsubscribedAt  string
}

// PollFeedNow polls one feed once. Manual, social-links, and unsubscribed feeds
// return without a request or any state change. Fetch, HTTP
// status, parse, and enqueue failures are recorded in the feeds row; only
// database errors are returned.
func (p *Poller) PollFeedNow(ctx context.Context, feedID int64) error {
	var feed pollFeed
	err := p.db.QueryRow(ctx, `
		SELECT kind, url, COALESCE(site_url, ''), COALESCE(etag, ''), COALESCE(last_modified, ''), poll_interval_sec, error_count,
		       COALESCE(last_error, ''), COALESCE(unsubscribed_at, '')
		FROM feeds
		WHERE id = ?`, feedID,
	).Scan(&feed.kind, &feed.url, &feed.siteURL, &feed.etag, &feed.lastModified, &feed.pollIntervalSec, &feed.errorCount, &feed.lastError, &feed.unsubscribedAt)
	if err != nil {
		return fmt.Errorf("load feed %d: %w", feedID, err)
	}
	if feed.kind == "manual" || feed.kind == "social" || feed.unsubscribedAt != "" {
		return nil
	}

	requestCtx, cancel := context.WithTimeout(ctx, pollRequestTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, feed.url, nil)
	if err != nil {
		return p.recordPollFailure(ctx, feedID, feed.errorCount, pollerShortError(err))
	}
	request.Header.Set("User-Agent", pollUserAgent)
	if feed.etag != "" {
		request.Header.Set("If-None-Match", feed.etag)
	}
	if feed.lastModified != "" {
		request.Header.Set("If-Modified-Since", feed.lastModified)
	}

	// Track whether every redirect hop was permanent (301/308) while
	// delegating all SSRF and hop-limit checks to p.client.CheckRedirect.
	clientCopy := *p.client
	hadRedirect := false
	allPermanent := true
	origCheckRedirect := p.client.CheckRedirect
	clientCopy.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if origCheckRedirect != nil {
			if err := origCheckRedirect(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		hadRedirect = true
		if req.Response == nil || (req.Response.StatusCode != http.StatusMovedPermanently && req.Response.StatusCode != http.StatusPermanentRedirect) {
			allPermanent = false
		}
		return nil
	}

	response, err := clientCopy.Do(request)
	if err != nil {
		return p.recordPollFailure(ctx, feedID, feed.errorCount,
			pollerShortError(fmt.Errorf("fetch feed: %w", err)))
	}
	defer response.Body.Close()

	permanentURL := ""
	if hadRedirect && allPermanent && response.Request != nil && response.Request.URL != nil {
		if candidate := SafeHTTPURL(response.Request.URL.String()); candidate != "" && candidate != feed.url {
			permanentURL = candidate
		}
	}

	switch response.StatusCode {
	case http.StatusNotModified:
		now := time.Now().UTC()
		nextPollAt := now.Add(time.Duration(feed.pollIntervalSec) * time.Second)
		if permanentURL != "" {
			if updated, err := p.updateFeedURLIfUnused(ctx, p.db, feedID, feed.url, permanentURL); err != nil {
				return fmt.Errorf("update redirected feed %d url: %w", feedID, err)
			} else if updated {
				slog.Info("feed url updated after permanent redirect", "feed_id", feedID)
			}
		}
		_, err := p.db.Exec(ctx, `
			UPDATE feeds
			SET last_polled_at = ?,
			    next_poll_at = ?,
			    error_count = 0,
			    last_error = NULL
			WHERE id = ? AND unsubscribed_at IS NULL`,
			db.FormatTime(now), db.FormatTime(nextPollAt), feedID)
		if err != nil {
			return fmt.Errorf("record not-modified feed %d: %w", feedID, err)
		}
		return nil
	case http.StatusOK:
	case http.StatusNotFound:
		if p.discoverer != nil && feed.errorCount >= 2 && feed.lastError == "HTTP 404" {
			p.tryRediscoverFeed(ctx, feedID, feed.url, feed.siteURL)
		}
		return p.recordPollFailure(ctx, feedID, feed.errorCount,
			fmt.Sprintf("HTTP %d", response.StatusCode))
	default:
		return p.recordPollFailure(ctx, feedID, feed.errorCount,
			fmt.Sprintf("HTTP %d", response.StatusCode))
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, pollMaxBodyBytes))
	if err != nil {
		return p.recordPollFailure(ctx, feedID, feed.errorCount,
			pollerShortError(fmt.Errorf("read feed: %w", err)))
	}

	parser := gofeed.NewParser()
	parser.AtomTranslator = &atomRelatedTranslator{&gofeed.DefaultAtomTranslator{}}
	parsed, err := parser.Parse(bytes.NewReader(body))
	if err != nil {
		return p.recordPollFailure(ctx, feedID, feed.errorCount,
			pollerShortError(fmt.Errorf("parse feed: %w", err)))
	}

	tx, err := p.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin poll transaction for feed %d: %w", feedID, err)
	}
	defer func() { _ = tx.Rollback() }()

	// The feed may have been unsubscribed while the request was in flight.
	// Re-read it inside the write transaction so no article or poll metadata
	// lands in a feed the user has since hidden.
	var kind, unsubscribedAt string
	err = tx.QueryRow(ctx,
		`SELECT kind, COALESCE(unsubscribed_at, '') FROM feeds WHERE id = ?`, feedID,
	).Scan(&kind, &unsubscribedAt)
	if errors.Is(err, db.ErrNoRows) {
		_ = tx.Rollback()
		return nil
	}
	if err != nil {
		return fmt.Errorf("reload feed %d: %w", feedID, err)
	}
	if kind == "manual" || kind == "social" || unsubscribedAt != "" {
		_ = tx.Rollback()
		return nil
	}

	var compiledRules []*rules.CompiledRule
	if len(parsed.Items) > 0 {
		compiledRules, err = p.loadFeedRules(ctx, tx, feedID)
		if err != nil {
			return err
		}
	}

	newArticles := make([]pollNewArticle, 0, len(parsed.Items))
	for _, item := range parsed.Items {
		article, inserted, err := p.insertArticle(ctx, tx, feedID, feed.url, parsed.Link, legacyIDRulesFor(parsed), compiledRules, item)
		if err != nil {
			return err
		}
		if inserted {
			newArticles = append(newArticles, article)
		}
	}

	if permanentURL != "" {
		if updated, err := p.updateFeedURLIfUnused(ctx, tx, feedID, feed.url, permanentURL); err != nil {
			return fmt.Errorf("update redirected feed %d url: %w", feedID, err)
		} else if updated {
			slog.Info("feed url updated after permanent redirect", "feed_id", feedID)
		}
	}

	now := time.Now().UTC()
	newInterval := pollerNextInterval(feed.pollIntervalSec, len(newArticles) > 0)
	_, err = tx.Exec(ctx, `
		UPDATE feeds
		SET etag = NULLIF(?, ''),
		    last_modified = NULLIF(?, ''),
		    title = CASE
		        WHEN ? <> ''
		         AND COALESCE(NULLIF(TRIM(title), ''), url) = url
		        THEN ?
		        ELSE title
		    END,
		    site_url = CASE WHEN ? <> '' THEN ? ELSE site_url END,
		    poll_interval_sec = ?,
		    next_poll_at = ?,
		    last_polled_at = ?,
		    error_count = 0,
		    last_error = NULL
		WHERE id = ?`,
		response.Header.Get("ETag"),
		response.Header.Get("Last-Modified"),
		parsed.Title,
		parsed.Title,
		parsed.Link,
		parsed.Link,
		newInterval,
		db.FormatTime(now.Add(time.Duration(newInterval)*time.Second)),
		db.FormatTime(now),
		feedID,
	)
	if err != nil {
		return fmt.Errorf("update feed %d: %w", feedID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit poll for feed %d: %w", feedID, err)
	}

	if p.enqueuer != nil {
		for _, article := range newArticles {
			if article.skipAI {
				continue
			}
			kind := "embed"
			if ShouldHydrateText(article.contentText) {
				kind = "hydrate"
			}
			dedupeKey := fmt.Sprintf("%s:%d", kind, article.id)
			payload := map[string]int64{"article_id": article.id}
			if err := p.enqueuer.Enqueue(ctx, kind, dedupeKey, payload); err != nil {
				return fmt.Errorf("enqueue %s job for article %d: %w", kind, article.id, err)
			}
		}
	}

	return nil
}

// Run polls due feeds immediately and then every 30 seconds, spreading each
// round across the configured workers. It returns ctx.Err() after cancellation.
func (p *Poller) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	ticker := time.NewTicker(pollRunInterval)
	defer ticker.Stop()

	p.pollDueFeeds(ctx)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			p.pollDueFeeds(ctx)
		}
	}
}

// pollDueFeeds polls every unpaused, subscribed non-system feed that is due now
// and waits for the round to finish before returning.
func (p *Poller) pollDueFeeds(ctx context.Context) {
	rows, err := p.db.Query(ctx, `
		SELECT id FROM feeds
		WHERE paused = 0 AND kind NOT IN ('manual', 'social') AND unsubscribed_at IS NULL
		  AND (next_poll_at IS NULL OR next_poll_at <= ?)
		ORDER BY id`, db.Now())
	if err != nil {
		pollerLogError(ctx, "select due feeds", err)
		return
	}
	defer rows.Close()

	feedIDs := []int64{}
	for rows.Next() {
		var feedID int64
		if err := rows.Scan(&feedID); err != nil {
			pollerLogError(ctx, "scan due feed id", err)
			return
		}
		feedIDs = append(feedIDs, feedID)
	}
	if err := rows.Err(); err != nil {
		pollerLogError(ctx, "read due feed ids", err)
		return
	}

	semaphore := make(chan struct{}, p.workers)
	var wg sync.WaitGroup
	for _, feedID := range feedIDs {
		select {
		case semaphore <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func(feedID int64) {
			defer wg.Done()
			defer func() { <-semaphore }()
			defer func() {
				if r := recover(); r != nil {
					p.recordPollPanic(ctx, feedID, r)
				}
			}()
			if err := p.PollFeedNow(ctx, feedID); err != nil {
				pollerLogError(ctx, "poll feed", err, "feed_id", feedID)
			}
		}(feedID)
	}
	wg.Wait()
}

// recordPollPanic logs a panic from a background feed poll and records a poll
// failure using the feed's current error count so exponential backoff applies.
func (p *Poller) recordPollPanic(ctx context.Context, feedID int64, r any) {
	slog.Error("poll feed panicked", "feed_id", feedID, "panic", r, "stack", string(debug.Stack()))
	if ctx.Err() != nil {
		return
	}
	bookkeepingCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var errorCount int
	if err := p.db.QueryRow(bookkeepingCtx, `SELECT error_count FROM feeds WHERE id = ?`, feedID).Scan(&errorCount); err != nil {
		if !errors.Is(err, db.ErrNoRows) {
			pollerLogError(ctx, "load feed error count after panic", err, "feed_id", feedID)
		}
		return
	}
	if err := p.recordPollFailure(bookkeepingCtx, feedID, errorCount, pollerShortError(fmt.Errorf("poll panic: %v", r))); err != nil {
		pollerLogError(ctx, "record feed panic failure", err, "feed_id", feedID)
	}
}

// pollNewArticle is one inserted article that still needs a follow-up job.
type pollNewArticle struct {
	id          int64
	contentText string
	skipAI      bool
}

func (p *Poller) loadFeedRules(ctx context.Context, q db.Querier, feedID int64) ([]*rules.CompiledRule, error) {
	rows, err := q.Query(ctx, `
		SELECT id, name, feed_id, priority, enabled, title_regex, url_regex,
		       author_regex, min_words, max_words, action, action_topic_id
		FROM feed_rules
		WHERE enabled = 1 AND (feed_id IS NULL OR feed_id = ?)
		ORDER BY priority ASC, id ASC`, feedID)
	if err != nil {
		return nil, fmt.Errorf("load feed rules for feed %d: %w", feedID, err)
	}
	defer rows.Close()

	compiled := make([]*rules.CompiledRule, 0)
	for rows.Next() {
		var r model.FeedRule
		if err := rows.Scan(
			&r.ID, &r.Name, &r.FeedID, &r.Priority, &r.Enabled,
			&r.TitleRegex, &r.URLRegex, &r.AuthorRegex,
			&r.MinWords, &r.MaxWords, &r.Action, &r.ActionTopicID,
		); err != nil {
			return nil, fmt.Errorf("scan feed rule: %w", err)
		}
		cr, err := rules.Compile(r)
		if err != nil {
			slog.Warn("skipping invalid feed rule", "rule_id", r.ID, "error", err)
			continue
		}
		compiled = append(compiled, cr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate feed rules: %w", err)
	}
	return compiled, nil
}

func (p *Poller) updateFeedURLIfUnused(ctx context.Context, q db.DBTX, feedID int64, oldURL, newURL string) (bool, error) {
	res, err := q.Exec(ctx, `
		UPDATE feeds
		SET url = ?
		WHERE id = ?
		  AND url = ?
		  AND unsubscribed_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM feeds WHERE url = ? AND id <> ?)`,
		newURL, feedID, oldURL, newURL, feedID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (p *Poller) tryRediscoverFeed(ctx context.Context, feedID int64, oldURL, siteURL string) {
	target := SafeHTTPURL(siteURL)
	if target == "" {
		parsed, err := url.Parse(oldURL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return
		}
		target = parsed.Scheme + "://" + parsed.Host + "/"
	}
	discCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	found, err := p.discoverer.Discover(discCtx, target)
	if err != nil {
		return
	}
	unique := make([]string, 0, len(found))
	seen := make(map[string]struct{})
	for _, cand := range found {
		u := SafeHTTPURL(cand.URL)
		if u == "" || u == oldURL {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		unique = append(unique, u)
	}
	if len(unique) != 1 {
		return
	}
	newURL := unique[0]
	if !p.verifyFeedCandidate(discCtx, newURL) {
		return
	}
	res, err := p.db.Exec(ctx, `
		UPDATE feeds
		SET url = ?, etag = NULL, last_modified = NULL
		WHERE id = ?
		  AND url = ?
		  AND unsubscribed_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM feeds WHERE url = ? AND id <> ?)`,
		newURL, feedID, oldURL, newURL, feedID)
	if err != nil {
		pollerLogError(ctx, "self-heal feed url", err, "feed_id", feedID)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		slog.Info("feed url self-healed via rediscovery", "feed_id", feedID)
	}
}

func (p *Poller) verifyFeedCandidate(ctx context.Context, candidateURL string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, candidateURL, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", pollUserAgent)
	resp, err := p.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, pollMaxBodyBytes))
	if err != nil {
		return false
	}
	parser := gofeed.NewParser()
	parser.AtomTranslator = &atomRelatedTranslator{&gofeed.DefaultAtomTranslator{}}
	_, err = parser.Parse(bytes.NewReader(body))
	return err == nil
}

// insertArticle maps one feed item to an article row, inserting it unless the
// feed already has an article with the same GUID.
func (p *Poller) insertArticle(ctx context.Context, tx db.DBTX, feedID int64, feedURL string, feedLink string, legacyRules legacyIDRules, compiledRules []*rules.CompiledRule, item *gofeed.Item) (pollNewArticle, bool, error) {
	contentRaw := item.Content
	if contentRaw == "" {
		contentRaw = item.Description
	}
	contentHTML, contentText := SanitizeHTML(contentRaw)

	articleURL := SafeHTTPURL(item.Link)
	if articleURL == "" {
		articleURL = SafeHTTPURL(feedLink)
	}
	if articleURL == "" {
		articleURL = SafeHTTPURL(feedURL)
	}

	guid := item.GUID
	if guid == "" {
		guid = item.Link
	}
	if guid == "" {
		guid = contentGUID(item.Title, item.Link, contentRaw)
	}

	title := item.Title
	if title == "" {
		title = "(untitled)"
	}

	var publishedAt *time.Time
	switch {
	case item.PublishedParsed != nil:
		publishedAt = item.PublishedParsed
	case item.UpdatedParsed != nil:
		publishedAt = item.UpdatedParsed
	}

	var author any
	if name := pollerAuthorName(item); name != "" {
		author = name
	}

	now := time.Now().UTC()
	publishedAtValue := db.FormatNullTime(publishedAt)
	if publishedAtValue == nil {
		publishedAtValue = db.FormatTime(now)
	}
	linkedJSON := db.JSONStrings(extractItemLinkedURLs(articleURL, item, contentHTML))

	if legacyGUIDs := legacyArticleGUIDs(item, guid, contentRaw, legacyRules); len(legacyGUIDs) > 0 {
		var exists int
		err := tx.QueryRow(ctx,
			`SELECT 1 FROM articles WHERE feed_id = ? AND guid = ?`,
			feedID, guid,
		).Scan(&exists)
		if errors.Is(err, db.ErrNoRows) {
			var existingGUID string
			err = tx.QueryRow(ctx, `
				SELECT guid FROM articles
				WHERE feed_id = ? AND guid IN (SELECT value FROM json_each(?))
				ORDER BY id
				LIMIT 1`,
				feedID, db.JSONStrings(legacyGUIDs),
			).Scan(&existingGUID)
			if err == nil {
				return pollNewArticle{}, false, p.updateExistingArticle(ctx, tx, feedID, existingGUID, title, contentHTML, contentText, linkedJSON, item.UpdatedParsed, now)
			}
			if !errors.Is(err, db.ErrNoRows) {
				return pollNewArticle{}, false, fmt.Errorf("lookup legacy article %q: %w", guid, err)
			}
		} else if err != nil {
			return pollNewArticle{}, false, fmt.Errorf("check article %q: %w", guid, err)
		}
	}

	var outcome rules.Outcome
	if len(compiledRules) > 0 {
		authorStr := ""
		if s, ok := author.(string); ok {
			authorStr = s
		}
		outcome = rules.Evaluate(compiledRules, rules.Candidate{
			FeedID:      feedID,
			Title:       title,
			URL:         articleURL,
			Author:      authorStr,
			ContentText: contentText,
		})
	}
	isRead := outcome.MarkRead
	isSaved := outcome.AutoSave
	var readAt, savedAt any
	if isRead {
		readAt = db.FormatTime(now)
	}
	if isSaved {
		savedAt = db.FormatTime(now)
	}

	var articleID int64
	err := tx.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, linked_urls, title, author, content_html, content_text, published_at, fetched_at, is_read, read_at, is_saved, saved_at, ai_excluded, state_updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (feed_id, guid) DO NOTHING
		RETURNING id`,
		feedID,
		guid,
		articleURL,
		CanonicalizeURL(articleURL),
		linkedJSON,
		title,
		author,
		contentHTML,
		contentText,
		publishedAtValue,
		db.FormatTime(now),
		isRead,
		readAt,
		isSaved,
		savedAt,
		outcome.SkipAI,
		db.FormatTime(now),
	).Scan(&articleID)
	if errors.Is(err, db.ErrNoRows) {
		return pollNewArticle{}, false, p.updateExistingArticle(ctx, tx, feedID, guid, title, contentHTML, contentText, linkedJSON, item.UpdatedParsed, now)
	}
	if err != nil {
		return pollNewArticle{}, false, fmt.Errorf("insert article %q: %w", guid, err)
	}
	for _, topicID := range outcome.TopicIDs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO article_topics (article_id, topic_id, confidence, source)
			VALUES (?, ?, 1.0, 'rule')
			ON CONFLICT (article_id, topic_id) DO UPDATE SET confidence = 1.0, source = 'rule'`, articleID, topicID); err != nil {
			return pollNewArticle{}, false, fmt.Errorf("assign rule topic %d to article %d: %w", topicID, articleID, err)
		}
	}
	return pollNewArticle{id: articleID, contentText: contentText, skipAI: outcome.SkipAI}, true, nil
}

func (p *Poller) updateExistingArticle(ctx context.Context, tx db.DBTX, feedID int64, guid, title, contentHTML, contentText, linkedJSON string, updatedParsed *time.Time, now time.Time) error {
	if updatedParsed == nil {
		return nil
	}
	var (
		existingID                             int64
		existingTitle, existingContent, links  string
		existingPublishedAt, existingFetchedAt time.Time
	)
	err := tx.QueryRow(ctx, `
		SELECT id, title, COALESCE(content_html, ''), linked_urls, published_at, fetched_at
		FROM articles
		WHERE feed_id = ? AND guid = ?`,
		feedID, guid,
	).Scan(&existingID, &existingTitle, &existingContent, &links,
		db.ScanTime(&existingPublishedAt), db.ScanTime(&existingFetchedAt))
	if err != nil {
		return fmt.Errorf("load existing article %q: %w", guid, err)
	}
	baseline := existingFetchedAt
	if existingPublishedAt.After(baseline) {
		baseline = existingPublishedAt
	}
	if !updatedParsed.UTC().After(baseline) ||
		(title == existingTitle && contentHTML == existingContent && linkedJSON == links) {
		return nil
	}
	nowText := db.FormatTime(now)
	if _, err := tx.Exec(ctx, `
		UPDATE articles
		SET title = ?, content_html = ?, content_text = ?, linked_urls = ?, fetched_at = ?, state_updated_at = ?
		WHERE id = ?`,
		title, contentHTML, contentText, linkedJSON, nowText, nowText, existingID,
	); err != nil {
		return fmt.Errorf("update article %q: %w", guid, err)
	}
	// The new text may match other sources differently, so have the source
	// group sweep look at this article's story again.
	if _, err := tx.Exec(ctx, `
		UPDATE story_cluster_articles
		SET source_group_id = NULL, source_group_reason = NULL
		WHERE article_id = ?`, existingID); err != nil {
		return fmt.Errorf("reset source group of article %q: %w", guid, err)
	}
	return nil
}

// legacyIDRules records how gofeed v1.5.0 identified a feed's entries where
// v1.7.0 differs, so legacyArticleGUIDs only offers keys v1.5.0 could have
// produced for this kind of feed.
type legacyIDRules struct {
	// rss is set for RSS of any version. v1.5.0 never filled an empty item
	// link from an embedded atom:link, so an entry with no ID and no <link>
	// was stored under its content hash.
	rss bool
	// rdfItemIDs is set for RSS 1.0, whose entries v1.7.0 identifies by
	// rdf:about. v1.5.0 gave them no GUID.
	rdfItemIDs bool
	// atom is set for Atom, whose entry IDs and link hrefs v1.5.0 always
	// round-tripped through url.Parse, percent-escaping them.
	atom bool
}

// legacyIDRulesFor returns the legacy ID rules that apply to feed.
func legacyIDRulesFor(feed *gofeed.Feed) legacyIDRules {
	return legacyIDRules{
		rss:        feed.FeedType == "rss",
		rdfItemIDs: feed.FeedType == "rss" && feed.FeedVersion == "1.0",
		atom:       feed.FeedType == "atom",
	}
}

// contentGUID is the GUID of an entry that has neither an ID nor a link.
func contentGUID(title, link, contentRaw string) string {
	sum := sha256.Sum256([]byte(title + "\x00" + link + "\x00" + contentRaw))
	return hex.EncodeToString(sum[:])
}

// legacyArticleGUIDs returns the keys gofeed v1.5.0 gave this entry when they
// differ from guid, so upgraded feeds keep existing rows instead of inserting
// duplicates. Each key is offered only for the feed types where v1.5.0
// produced it. In particular the link is offered only for RSS 1.0: elsewhere
// an entry may link to an older entry whose GUID is that link, and matching
// them would drop the new one. The content hash covers the title and content,
// so it only matches the same entry.
func legacyArticleGUIDs(item *gofeed.Item, guid, contentRaw string, rules legacyIDRules) []string {
	var candidates []string
	add := func(candidate string) {
		if candidate == "" || candidate == guid {
			return
		}
		for _, existing := range candidates {
			if existing == candidate {
				return
			}
		}
		candidates = append(candidates, candidate)
	}

	if rules.rdfItemIDs && item.GUID != "" && item.Link != "" {
		add(item.Link)
	}
	if rules.atom {
		if parsed, err := url.Parse(guid); err == nil {
			if escaped := parsed.String(); escaped != "" && escaped != guid {
				add(escaped)
			}
		}
	}
	// An RSS entry v1.5.0 hashed had no usable ID and no <link>. v1.7.0 may now
	// give it an ID from rdf:about or a link from atom:link, either of which
	// changes guid, so offer the hash it was stored under, computed without a
	// link.
	if rules.rss && (item.GUID == "" || rules.rdfItemIDs) {
		add(contentGUID(item.Title, "", contentRaw))
	}
	return candidates
}

// atomRelatedTranslator preserves Atom entry <link rel="related"> hrefs on Item.Links.
type atomRelatedTranslator struct{ *gofeed.DefaultAtomTranslator }

func (t *atomRelatedTranslator) Translate(feed any) (*gofeed.Feed, error) {
	gf, err := t.DefaultAtomTranslator.Translate(feed)
	if err != nil {
		return gf, err
	}
	if atomFeed, ok := feed.(*atom.Feed); ok && gf != nil {
		for i, entry := range atomFeed.Entries {
			if i >= len(gf.Items) || entry == nil || gf.Items[i] == nil {
				continue
			}
			var related []string
			for _, l := range entry.Links {
				if l != nil && strings.EqualFold(l.Rel, "related") && l.Href != "" {
					related = append(related, l.Href)
				}
			}
			if len(related) > 0 {
				// Keep rel="related" links ahead of any other item.Links (such as alternate/self).
				gf.Items[i].Links = append(related, gf.Items[i].Links...)
			}
		}
	}
	return gf, nil
}

// extractItemLinkedURLs collects external article links, placing specific
// different-host URLs from item.Links (such as Atom rel="related" and JSON
// Feed external_url) ahead of HTML body links without duplicates.
func extractItemLinkedURLs(articleURL string, item *gofeed.Item, contentHTML string) []string {
	base, err := url.Parse(articleURL)
	if err != nil {
		base = nil
	}
	links := []string{}
	seen := make(map[string]bool)
	if canonicalArticle := CanonicalizeURL(articleURL); canonicalArticle != "" {
		seen[canonicalArticle] = true
	}
	if item != nil && base != nil {
		for _, raw := range item.Links {
			if canonical, ok := externalLink(base, raw); ok && !seen[canonical] {
				seen[canonical] = true
				links = append(links, canonical)
			}
		}
	}
	for _, link := range ExtractLinkedURLs(articleURL, contentHTML) {
		if !seen[link] {
			seen[link] = true
			links = append(links, link)
		}
	}
	return links
}

// recordPollFailure increments the feed's error count and schedules the next
// poll after an exponential backoff capped at 24 hours.
func (p *Poller) recordPollFailure(ctx context.Context, feedID int64, errorCount int, message string) error {
	backoffSeconds := pollerErrorBackoffSeconds(errorCount + 1)
	now := time.Now().UTC()
	_, err := p.db.Exec(ctx, `
		UPDATE feeds
		SET last_polled_at = ?,
		    error_count = error_count + 1,
		    last_error = ?,
		    next_poll_at = ?
		WHERE id = ? AND unsubscribed_at IS NULL`,
		db.FormatTime(now),
		message,
		db.FormatTime(now.Add(time.Duration(backoffSeconds)*time.Second)),
		feedID)
	if err != nil {
		return fmt.Errorf("record feed %d poll failure: %w", feedID, err)
	}
	return nil
}

// pollerErrorBackoffSeconds returns the delay before the next poll after the
// given number of consecutive errors: 15 minutes doubled per error, capped at
// 24 hours.
func pollerErrorBackoffSeconds(errorCount int) int {
	if errorCount < 1 {
		errorCount = 1
	}
	backoff := pollErrorBaseSeconds
	for i := 1; i < errorCount && backoff < pollErrorMaxSeconds; i++ {
		backoff *= 2
	}
	if backoff > pollErrorMaxSeconds {
		backoff = pollErrorMaxSeconds
	}
	return backoff
}

// pollerNextInterval picks the next poll interval: 15 minutes after a poll
// that inserted articles, otherwise the current interval doubled and clamped
// between 30 minutes and 2 hours.
func pollerNextInterval(currentSec int, inserted bool) int {
	if inserted {
		return pollActiveIntervalSec
	}
	next := currentSec * 2
	if next < pollMinIdleIntervalSec {
		next = pollMinIdleIntervalSec
	}
	if next > pollMaxIdleIntervalSec {
		next = pollMaxIdleIntervalSec
	}
	return next
}

// pollerAuthorName returns the first author name carried by an item.
func pollerAuthorName(item *gofeed.Item) string {
	for _, author := range item.Authors {
		if author != nil && author.Name != "" {
			return author.Name
		}
	}
	if item.Author != nil {
		return item.Author.Name
	}
	return ""
}

// pollerShortError flattens an error into one line capped at 200 bytes so
// feeds.last_error stays readable. ToValidUTF8 avoids cutting a rune in half.
func pollerShortError(err error) string {
	const limit = 200
	message := err.Error()
	if len(message) <= limit {
		return message
	}
	return strings.ToValidUTF8(message[:limit], "") + "..."
}

// pollerLogError reports a background poll failure unless it was caused by
// shutdown.
func pollerLogError(ctx context.Context, message string, err error, args ...any) {
	if ctx.Err() != nil {
		return
	}
	slog.Error(message, append([]any{"error", err}, args...)...)
}
