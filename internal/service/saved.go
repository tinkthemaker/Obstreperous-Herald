package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/model"
)

const (
	savedURLMaxBytes    = 2048
	savedTitleMaxRunes  = 500
	savedNoteMaxRunes   = 4000
	savedExtractTimeout = 15 * time.Second
	manualFeedURL       = "edition://saved-urls"
	manualFeedTitle     = "Saved URLs"
)

// allowedSavedVia lists the client identifiers accepted in saved_via.
var allowedSavedVia = map[string]struct{}{
	"web": {}, "shortcut": {}, "share": {}, "bookmarklet": {}, "api": {}, "cli": {},
}

// SavedService implements the read-it-later queue: saving arbitrary web URLs
// into the manual system feed, editing bookmark metadata, refetching pages,
// and removing bookmarks.
type SavedService struct {
	db         *db.DB
	httpClient *http.Client
	queue      model.JobEnqueuer
	stream     *StreamService
	webhooks   *WebhookService
	aiReady    bool
}

// NewSavedService returns a SavedService backed by d. A nil httpClient uses
// http.DefaultClient; a nil stream builds a StreamService over d.
func NewSavedService(d *db.DB, httpClient *http.Client, queue model.JobEnqueuer, stream *StreamService, aiReady bool) *SavedService {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if stream == nil {
		stream = NewStreamService(d)
	}
	return &SavedService{db: d, httpClient: httpClient, queue: queue, stream: stream, aiReady: aiReady}
}

// WithWebhooks attaches outbound webhook emission on saved articles.
func (s *SavedService) WithWebhooks(webhooks *WebhookService) *SavedService {
	s.webhooks = webhooks
	return s
}

// SaveURLInput is the request for saving one web URL.
type SaveURLInput struct {
	URL         string   `json:"url"`
	Title       string   `json:"title,omitempty"`
	Note        string   `json:"note,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	ContentHTML string   `json:"content_html,omitempty"`
	SavedVia    string   `json:"saved_via,omitempty"`
	Wait        *bool    `json:"wait,omitempty"`
}

// SaveURLResult reports the stored article plus whether the URL was new.
type SaveURLResult struct {
	Article      model.Article `json:"article"`
	Created      bool          `json:"created"`
	Deduplicated bool          `json:"deduplicated"`
}

// savedTarget is one existing article that a saved URL deduplicates against.
type savedTarget struct {
	ID               int64
	FeedKind         string
	URL              string
	CanonicalURL     string
	ExtractionStatus string
	SourceMeta       string
	LinkedURLs       []string
	Title            string
}

const savedTargetSelectSQL = `
SELECT a.id, f.kind, a.url, COALESCE(a.canonical_url, ''), a.extraction_status,
	COALESCE(a.source_meta, 'null'), a.linked_urls, a.title
FROM articles a
JOIN feeds f ON f.id = a.feed_id`

// SaveURL stores a web URL as a bookmark. Returning an article always reflects
// the fully hydrated row, including source_meta-derived note and display
// fields.
func (s *SavedService) SaveURL(ctx context.Context, input SaveURLInput) (SaveURLResult, error) {
	safeURL, title, note, err := validateSaveURLInput(input)
	if err != nil {
		return SaveURLResult{}, err
	}
	input.Tags = normalizeSavedTags(input.Tags)
	input.SavedVia = strings.ToLower(strings.TrimSpace(input.SavedVia))
	if input.SavedVia != "" {
		if _, ok := allowedSavedVia[input.SavedVia]; !ok {
			return SaveURLResult{}, ErrInvalidInput
		}
	}
	canonical := feeds.CanonicalizeURL(safeURL)
	if canonical == "" {
		return SaveURLResult{}, ErrInvalidInput
	}

	match, found, err := s.findSavedTarget(ctx, canonical, safeURL)
	if err != nil {
		return SaveURLResult{}, err
	}
	if found {
		res, err := s.saveExistingTarget(ctx, match, input, title, note)
		if err == nil && s.webhooks != nil {
			_ = s.webhooks.Emit(ctx, WebhookEventArticleSaved, fmt.Sprintf("saved:%d", res.Article.ID), map[string]any{
				"article_id": res.Article.ID, "title": res.Article.Title, "url": res.Article.URL,
			}, WebhookEmitOptions{})
		}
		return res, err
	}
	res, err := s.saveNewTarget(ctx, input, safeURL, canonical, title, note)
	if err == nil && s.webhooks != nil {
		_ = s.webhooks.Emit(ctx, WebhookEventArticleSaved, fmt.Sprintf("saved:%d", res.Article.ID), map[string]any{
			"article_id": res.Article.ID, "title": res.Article.Title, "url": res.Article.URL,
		}, WebhookEmitOptions{})
	}
	return res, err
}

// UpdateSaved edits the title and/or note of any saved article.
func (s *SavedService) UpdateSaved(ctx context.Context, id int64, title *string, note *string) (model.Article, error) {
	var titleValue, noteValue string
	if title != nil {
		titleValue = strings.TrimSpace(*title)
		if titleValue == "" || utf8.RuneCountInString(titleValue) > savedTitleMaxRunes {
			return model.Article{}, ErrInvalidInput
		}
	}
	if note != nil {
		noteValue = strings.TrimSpace(*note)
		if utf8.RuneCountInString(noteValue) > savedNoteMaxRunes {
			return model.Article{}, ErrInvalidInput
		}
	}

	if err := s.withSavedTx(ctx, id, true, func(tx *db.Tx, meta map[string]any) error {
		if title != nil {
			meta["title_source"] = "user"
		}
		if note != nil {
			if noteValue == "" {
				delete(meta, "note")
			} else {
				meta["note"] = noteValue
			}
		}
		_, err := tx.Exec(ctx, `
			UPDATE articles SET title = COALESCE(NULLIF(?, ''), title),
				source_meta = ?, state_updated_at = ? WHERE id = ?`,
			titleValue, encodeSavedMeta(meta), db.Now(), id)
		if err != nil {
			return fmt.Errorf("update saved article %d: %w", id, err)
		}
		return nil
	}); err != nil {
		return model.Article{}, err
	}
	return s.loadArticle(ctx, id)
}

// RefetchSaved re-downloads and re-extracts the readable content behind a
// saved article.
func (s *SavedService) RefetchSaved(ctx context.Context, id int64) (model.Article, error) {
	target, err := s.loadSavedTarget(ctx, id)
	if err != nil {
		return model.Article{}, err
	}

	extractCtx, cancel := context.WithTimeout(ctx, savedExtractTimeout)
	page := feeds.ExtractFromURL(extractCtx, s.httpClient, target.URL)
	cancel()

	if err := s.withSavedTx(ctx, id, true, func(tx *db.Tx, meta map[string]any) error {
		if err := s.applyExtractedPage(ctx, tx, target, page, meta); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE articles SET source_meta = ?, state_updated_at = ? WHERE id = ?`,
			encodeSavedMeta(meta), db.Now(), id); err != nil {
			return fmt.Errorf("update refetched article %d: %w", id, err)
		}
		return nil
	}); err != nil {
		return model.Article{}, err
	}
	if page.Status == "ok" && s.aiReady {
		s.enqueueArticleJobFresh(ctx, jobs.KindEmbed, id)
	}
	return s.loadArticle(ctx, id)
}

// withSavedTx runs fn in a short write transaction after re-reading the
// article's current source_meta. Callers finish network fetches before calling
// it, so a note saved during a slow fetch is merged instead of overwritten.
// When requireSaved is set, a missing or unsaved row returns ErrNotFound.
func (s *SavedService) withSavedTx(ctx context.Context, id int64, requireSaved bool, fn func(tx *db.Tx, meta map[string]any) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin saved article %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	var sourceMeta string
	var isSaved bool
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(source_meta, 'null'), is_saved FROM articles WHERE id = ?`, id).Scan(&sourceMeta, &isSaved); err != nil {
		if errors.Is(err, db.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("reload saved article %d: %w", id, err)
	}
	if requireSaved && !isSaved {
		return ErrNotFound
	}
	if err := fn(tx, decodeSavedMeta(sourceMeta)); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteSaved removes an article from the saved queue. Manual bookmarks are
// deleted outright; articles from subscribed feeds only lose their saved state.
func (s *SavedService) DeleteSaved(ctx context.Context, id int64) error {
	target, err := s.loadSavedTarget(ctx, id)
	if err != nil {
		return err
	}
	if target.FeedKind == "manual" {
		if _, err := s.db.Exec(ctx, `DELETE FROM articles WHERE id = ?`, id); err != nil {
			return fmt.Errorf("delete saved article %d: %w", id, err)
		}
		return nil
	}
	if _, err := s.db.Exec(ctx, `
		UPDATE articles SET is_saved = 0, saved_at = NULL, state_updated_at = ? WHERE id = ?`,
		db.Now(), id); err != nil {
		return fmt.Errorf("unsave article %d: %w", id, err)
	}
	return nil
}

// validateSaveURLInput trims and bounds the save request, returning the safe
// URL plus normalized title and note.
func validateSaveURLInput(input SaveURLInput) (string, string, string, error) {
	safeURL := feeds.SafeHTTPURL(input.URL)
	if safeURL == "" || len(safeURL) > savedURLMaxBytes {
		return "", "", "", ErrInvalidInput
	}
	title := strings.TrimSpace(input.Title)
	if utf8.RuneCountInString(title) > savedTitleMaxRunes {
		return "", "", "", ErrInvalidInput
	}
	note := strings.TrimSpace(input.Note)
	if utf8.RuneCountInString(note) > savedNoteMaxRunes {
		return "", "", "", ErrInvalidInput
	}
	return safeURL, title, note, nil
}

// findSavedTarget looks up an article by canonical URL or raw URL. Subscribed
// feed articles win over manual bookmarks.
func (s *SavedService) findSavedTarget(ctx context.Context, canonical string, rawURL string) (savedTarget, bool, error) {
	row := s.db.QueryRow(ctx, savedTargetSelectSQL+`
		WHERE (a.canonical_url IS NOT NULL AND a.canonical_url IN (?, ?))
			OR a.url IN (?, ?)
		ORDER BY CASE f.kind WHEN 'manual' THEN 2 WHEN 'social' THEN 1 ELSE 0 END, a.id ASC
		LIMIT 1`,
		canonical, rawURL, canonical, rawURL)
	target, err := scanSavedTarget(row)
	if errors.Is(err, db.ErrNoRows) {
		return savedTarget{}, false, nil
	}
	if err != nil {
		return savedTarget{}, false, fmt.Errorf("look up saved url: %w", err)
	}
	return target, true, nil
}

// loadSavedTarget fetches one article that must currently be saved.
func (s *SavedService) loadSavedTarget(ctx context.Context, id int64) (savedTarget, error) {
	row := s.db.QueryRow(ctx, savedTargetSelectSQL+` WHERE a.id = ? AND a.is_saved = 1`, id)
	target, err := scanSavedTarget(row)
	if errors.Is(err, db.ErrNoRows) {
		return savedTarget{}, ErrNotFound
	}
	if err != nil {
		return savedTarget{}, fmt.Errorf("load saved article %d: %w", id, err)
	}
	return target, nil
}

type savedTargetScanner interface {
	Scan(dest ...any) error
}

func scanSavedTarget(row savedTargetScanner) (savedTarget, error) {
	var target savedTarget
	var linkedURLs []string
	err := row.Scan(&target.ID, &target.FeedKind, &target.URL, &target.CanonicalURL,
		&target.ExtractionStatus, &target.SourceMeta, db.ScanStringSlice(&linkedURLs), &target.Title)
	target.LinkedURLs = linkedURLs
	return target, err
}

// saveExistingTarget refreshes user state and any supplied metadata/content on
// an article that already matched the canonical URL.
func (s *SavedService) saveExistingTarget(ctx context.Context, target savedTarget, input SaveURLInput, title, note string) (SaveURLResult, error) {
	manual := target.FeedKind == "manual"
	extractInline := false
	extractFromHTML := false
	enqueueHydrate := false
	if input.ContentHTML != "" {
		if manual || target.ExtractionStatus != "ok" {
			extractInline = true
			extractFromHTML = true
		}
	} else if target.ExtractionStatus != "ok" && target.FeedKind != "manual" {
		if input.Wait == nil || *input.Wait {
			extractInline = true
		} else {
			enqueueHydrate = true
		}
	}

	page := feeds.ExtractedPage{}
	if extractInline {
		if extractFromHTML {
			parsed, err := url.Parse(input.URL)
			if err != nil {
				return SaveURLResult{}, ErrInvalidInput
			}
			page = feeds.ExtractFromHTML(parsed, input.ContentHTML)
		} else {
			extractCtx, cancel := context.WithTimeout(ctx, savedExtractTimeout)
			page = feeds.ExtractFromURL(extractCtx, s.httpClient, target.URL)
			cancel()
		}
	}

	if err := s.withSavedTx(ctx, target.ID, false, func(tx *db.Tx, meta map[string]any) error {
		if note != "" {
			meta["note"] = note
		}
		if via := strings.TrimSpace(input.SavedVia); via != "" {
			meta["saved_via"] = via
		}
		if len(input.Tags) > 0 {
			meta["tags"] = input.Tags
		}
		titleUpdate := ""
		if manual && title != "" {
			titleUpdate = title
			meta["title_source"] = "user"
		}
		if extractInline {
			if err := s.applyExtractedPage(ctx, tx, target, page, meta); err != nil {
				return err
			}
		}
		now := db.Now()
		if _, err := tx.Exec(ctx, `
			UPDATE articles
			SET is_saved = 1, is_read = 0, read_at = NULL, saved_at = ?, state_updated_at = ?,
				title = COALESCE(NULLIF(?, ''), title), source_meta = ?
			WHERE id = ?`,
			now, now, titleUpdate, encodeSavedMeta(meta), target.ID); err != nil {
			return fmt.Errorf("resave article %d: %w", target.ID, err)
		}
		return nil
	}); err != nil {
		return SaveURLResult{}, err
	}

	if enqueueHydrate {
		s.enqueueArticleJobFresh(ctx, jobs.KindHydrate, target.ID)
	} else if s.aiReady && page.Status == "ok" {
		s.enqueueArticleJobFresh(ctx, jobs.KindEmbed, target.ID)
	}

	article, err := s.loadArticle(ctx, target.ID)
	if err != nil {
		return SaveURLResult{}, err
	}
	return SaveURLResult{Article: article, Created: false, Deduplicated: true}, nil
}

// saveNewTarget inserts a brand-new bookmark under the manual system feed.
func (s *SavedService) saveNewTarget(ctx context.Context, input SaveURLInput, safeURL, canonical, title, note string) (SaveURLResult, error) {
	parsed, err := url.Parse(safeURL)
	if err != nil {
		return SaveURLResult{}, ErrInvalidInput
	}

	wait := input.Wait == nil || *input.Wait
	page := feeds.ExtractedPage{}
	status := "none"
	finalURL := safeURL
	insertCanonical := canonical
	if input.ContentHTML != "" {
		page = feeds.ExtractFromHTML(parsed, input.ContentHTML)
		status = page.Status
	} else if wait {
		extractCtx, cancel := context.WithTimeout(ctx, savedExtractTimeout)
		page = feeds.ExtractFromURL(extractCtx, s.httpClient, safeURL)
		cancel()
		status = page.Status
	}
	if page.FinalURL != "" {
		finalURL = page.FinalURL
		if final := feeds.CanonicalizeURL(page.FinalURL); final != "" {
			insertCanonical = final
		}
	}

	// An inline fetch may reveal a redirect target that is already stored.
	if (insertCanonical != canonical || finalURL != safeURL) && input.ContentHTML == "" {
		match, found, err := s.findSavedTarget(ctx, insertCanonical, finalURL)
		if err != nil {
			return SaveURLResult{}, err
		}
		if found {
			return s.saveExistingTarget(ctx, match, input, title, note)
		}
	}

	meta := map[string]any{}
	if page.SiteName != "" {
		meta["site_name"] = page.SiteName
	} else if page.Domain != "" {
		meta["site_name"] = page.Domain
	}
	if page.Domain != "" {
		meta["domain"] = page.Domain
	}
	if page.ImageURL != "" {
		meta["image_url"] = page.ImageURL
	}
	if note != "" {
		meta["note"] = note
	}
	if via := strings.TrimSpace(input.SavedVia); via != "" {
		meta["saved_via"] = via
	}
	if len(input.Tags) > 0 {
		meta["tags"] = input.Tags
	}
	rowTitle := title
	titleSource := "fallback"
	switch {
	case title != "":
		titleSource = "user"
	case page.TitleSource != "":
		titleSource = page.TitleSource
	}
	if rowTitle == "" && page.Title != "" {
		rowTitle = page.Title
	}
	if rowTitle == "" {
		rowTitle = feeds.FallbackTitleForURL(safeURL)
	}
	meta["title_source"] = titleSource
	if page.Status != "ok" && page.ErrorMessage != "" {
		meta["extraction_error"] = page.ErrorMessage
	}

	publishedAt := db.Now()
	if page.Status == "ok" && page.PublishedAt != nil {
		publishedAt = db.FormatTime(*page.PublishedAt)
	}
	feedID, err := s.manualFeedID(ctx)
	if err != nil {
		return SaveURLResult{}, err
	}
	now := db.Now()
	id, err := s.insertManualArticle(ctx, feedID, finalURL, insertCanonical, rowTitle, page, status, meta, publishedAt, now)
	if errors.Is(err, db.ErrNoRows) {
		match, found, findErr := s.findSavedTarget(ctx, insertCanonical, finalURL)
		if findErr != nil {
			return SaveURLResult{}, findErr
		}
		if !found {
			return SaveURLResult{}, fmt.Errorf("save url %q: conflicting row disappeared", safeURL)
		}
		return s.saveExistingTarget(ctx, match, input, title, note)
	}
	if err != nil {
		return SaveURLResult{}, fmt.Errorf("save url %q: %w", safeURL, err)
	}

	if !wait && input.ContentHTML == "" {
		s.enqueueArticleJob(ctx, jobs.KindHydrate, id)
	} else if s.aiReady && status == "ok" {
		s.enqueueArticleJob(ctx, jobs.KindEmbed, id)
	}

	article, err := s.loadArticle(ctx, id)
	if err != nil {
		return SaveURLResult{}, err
	}
	return SaveURLResult{Article: article, Created: true, Deduplicated: false}, nil
}

// insertManualArticle inserts one manual bookmark. A concurrent duplicate save
// conflicts on (feed_id, guid) and returns db.ErrNoRows so the caller can
// refresh the winner instead of failing.
func (s *SavedService) insertManualArticle(ctx context.Context, feedID int64, finalURL, canonical, title string, page feeds.ExtractedPage, status string, meta map[string]any, publishedAt, now string) (int64, error) {
	var id int64
	err := s.db.WriteQueryRow(ctx, `
		INSERT INTO articles (
			feed_id, guid, url, canonical_url, linked_urls, title, author,
			extracted_html, extracted_text, extraction_status, source_meta,
			published_at, fetched_at, is_read, is_saved, saved_at, state_updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 1, ?, ?)
		ON CONFLICT (feed_id, guid) DO NOTHING
		RETURNING id`,
		feedID, canonical, finalURL, canonical, db.JSONStrings(page.LinkedURLs), title, page.Author,
		page.ExtractedHTML, page.ExtractedText, status, encodeSavedMeta(meta),
		publishedAt, now, now, now).Scan(&id)
	return id, err
}

// applyExtractedPage folds one extraction result into meta and stores the
// extracted body through exec, which is the caller's write transaction. Failed
// pages keep any previously extracted body.
func (s *SavedService) applyExtractedPage(ctx context.Context, exec db.Execer, target savedTarget, page feeds.ExtractedPage, meta map[string]any) error {
	if page.Status == "ok" {
		delete(meta, "extraction_error")
		if page.SiteName != "" {
			meta["site_name"] = page.SiteName
		}
		if page.Domain != "" {
			meta["domain"] = page.Domain
		}
		if page.ImageURL != "" {
			meta["image_url"] = page.ImageURL
		}
		title, author := "", ""
		if target.FeedKind == "manual" {
			source, _ := meta["title_source"].(string)
			if source == "" {
				source = "fallback"
				meta["title_source"] = source
			}
			if source == "fallback" && page.TitleSource == "extracted" && page.Title != "" {
				meta["title_source"] = "extracted"
				title, author = page.Title, page.Author
			}
		}
		// The story sweep compares sources by text, so have it look again.
		if _, err := exec.Exec(ctx, `
			UPDATE story_cluster_articles
			SET source_group_id = NULL, source_group_reason = NULL
			WHERE article_id = ?`, target.ID); err != nil {
			return err
		}
		// A feed article keeps the links its feed sent. They say what a short
		// post points to, which the links on the full page do not.
		var linkedURLs any
		if target.FeedKind == "manual" {
			linkedURLs = db.JSONStrings(page.LinkedURLs)
		}
		_, err := exec.Exec(ctx, `
			UPDATE articles
			SET extracted_html = ?, extracted_text = ?, extraction_status = 'ok',
				linked_urls = COALESCE(?, linked_urls), title = COALESCE(NULLIF(?, ''), title),
				author = COALESCE(NULLIF(?, ''), author), state_updated_at = ?
			WHERE id = ?`,
			page.ExtractedHTML, page.ExtractedText, linkedURLs,
			title, author, db.Now(), target.ID)
		return err
	}
	meta["extraction_error"] = page.ErrorMessage
	_, err := exec.Exec(ctx, `
		UPDATE articles SET extraction_status = ?, state_updated_at = ? WHERE id = ?`,
		page.Status, db.Now(), target.ID)
	return err
}

// manualFeedID returns the container feed for manually saved URLs, creating it
// if a database predates the migration seed.
func (s *SavedService) manualFeedID(ctx context.Context) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'manual' ORDER BY id LIMIT 1`).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, db.ErrNoRows) {
		return 0, fmt.Errorf("load manual feed: %w", err)
	}
	if _, err := s.db.Exec(ctx, `
		INSERT OR IGNORE INTO feeds (kind, url, title, paused, poll_interval_sec)
		VALUES ('manual', ?, ?, 1, 86400)`, manualFeedURL, manualFeedTitle); err != nil {
		return 0, fmt.Errorf("create manual feed: %w", err)
	}
	if err := s.db.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'manual' ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		return 0, fmt.Errorf("load manual feed after insert: %w", err)
	}
	return id, nil
}

func (s *SavedService) loadArticle(ctx context.Context, id int64) (model.Article, error) {
	article, err := s.stream.GetArticle(ctx, id)
	if err != nil {
		return model.Article{}, err
	}
	if article == nil {
		return model.Article{}, ErrNotFound
	}
	return *article, nil
}

func (s *SavedService) enqueueArticleJob(ctx context.Context, kind string, articleID int64) {
	s.enqueueArticleJobWithKey(ctx, kind, articleID, fmt.Sprintf("%s:%d", kind, articleID))
}

// enqueueArticleJobFresh enqueues an article job without a dedupe key. Re-saves
// and refetches must run again after an earlier job of the same kind completed,
// and completed jobs keep their dedupe keys.
func (s *SavedService) enqueueArticleJobFresh(ctx context.Context, kind string, articleID int64) {
	s.enqueueArticleJobWithKey(ctx, kind, articleID, "")
}

func (s *SavedService) enqueueArticleJobWithKey(ctx context.Context, kind string, articleID int64, dedupeKey string) {
	if s.queue == nil {
		return
	}
	_ = s.queue.Enqueue(ctx, kind, dedupeKey, struct {
		ArticleID int64 `json:"article_id"`
	}{ArticleID: articleID})
}

// decodeSavedMeta parses source_meta into a mutable map, rejecting invalid or
// non-object documents.
func decodeSavedMeta(raw string) map[string]any {
	meta := map[string]any{}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return meta
	}
	if err := json.Unmarshal([]byte(trimmed), &meta); err != nil || meta == nil {
		return map[string]any{}
	}
	return meta
}

// encodeSavedMeta renders the metadata map for storage, returning nil for an
// empty document.
func encodeSavedMeta(meta map[string]any) any {
	if len(meta) == 0 {
		return nil
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return nil
	}
	return string(raw)
}

// normalizeSavedTags trims, drops empty entries, and deduplicates tags while
// preserving their first-seen order.
func normalizeSavedTags(tags []string) []string {
	normalized := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		trimmed := strings.TrimSpace(tag)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		normalized = append(normalized, trimmed)
	}
	return normalized
}
