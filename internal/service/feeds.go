package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/version"
)

// FeedService manages feed subscriptions, site feed discovery, OPML
// portability, and server health reporting.
type FeedService struct {
	db         *db.DB
	discoverer model.FeedDiscoverer
	poller     model.FeedPollerTrigger
	opml       model.OPMLCodec
	embedModel string
}

// NewFeedService builds a FeedService backed by d. discoverer, poller, and opml may be
// nil; operations that need a missing collaborator report ErrInvalidInput.
func NewFeedService(d *db.DB, discoverer model.FeedDiscoverer, poller model.FeedPollerTrigger, opml model.OPMLCodec) *FeedService {
	return &FeedService{
		db:         d,
		discoverer: discoverer,
		poller:     poller,
		opml:       opml,
	}
}

// WithEmbedModel makes GetHealth count embeddings stored for modelName. When
// no model is set, GetHealth counts distinct embedded articles instead.
func (s *FeedService) WithEmbedModel(modelName string) *FeedService {
	s.embedModel = modelName
	return s
}

// feedSelect lists the feed fields shared by every full-feed read. Nullable
// text columns are coalesced to empty strings because model.Feed stores them
// as plain strings, and the unread count is computed per feed.
const feedSelect = `
	SELECT f.id, f.kind, f.url, f.title,
	       coalesce(f.site_url, ''), coalesce(f.description, ''),
	       f.category_id, coalesce(c.name, ''),
	       coalesce(f.etag, ''), coalesce(f.last_modified, ''),
	       f.poll_interval_sec, f.next_poll_at, f.last_polled_at,
	       coalesce(f.last_error, ''), f.error_count, f.paused, f.freshrss_id,
	       (SELECT count(*) FROM articles a WHERE a.feed_id = f.id AND NOT a.is_read)
	FROM feeds f
	LEFT JOIN categories c ON c.id = f.category_id`

// rowScanner is satisfied by both *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanFeed scans one feedSelect row into a model.Feed.
func scanFeed(row rowScanner) (*model.Feed, error) {
	feed := &model.Feed{}
	if err := row.Scan(
		&feed.ID, &feed.Kind, &feed.URL, &feed.Title,
		&feed.SiteURL, &feed.Description,
		&feed.CategoryID, &feed.CategoryName,
		&feed.ETag, &feed.LastModified,
		&feed.PollIntervalSec, db.ScanNullTime(&feed.NextPollAt), db.ScanNullTime(&feed.LastPolledAt),
		&feed.LastError, &feed.ErrorCount, &feed.Paused, &feed.FreshRSSID,
		&feed.UnreadCount,
	); err != nil {
		return nil, err
	}
	return feed, nil
}

// ListFeeds returns every subscribed feed ordered by title (case-insensitive)
// and id. System container feeds (manual and social) stay hidden.
func (s *FeedService) ListFeeds(ctx context.Context) ([]model.Feed, error) {
	rows, err := s.db.Query(ctx, feedSelect+`
		WHERE f.kind NOT IN ('manual', 'social') AND f.unsubscribed_at IS NULL
		ORDER BY lower(f.title), f.id`)
	if err != nil {
		return nil, fmt.Errorf("list feeds: %w", err)
	}
	defer rows.Close()

	feeds := make([]model.Feed, 0)
	for rows.Next() {
		feed, err := scanFeed(rows)
		if err != nil {
			return nil, fmt.Errorf("scan feed: %w", err)
		}
		feeds = append(feeds, *feed)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list feeds: %w", err)
	}
	return feeds, nil
}

// feedByID returns one full feed, or ErrNotFound when no row matches.
func (s *FeedService) feedByID(ctx context.Context, id int64) (*model.Feed, error) {
	feed, err := scanFeed(s.db.QueryRow(ctx, feedSelect+` WHERE f.id = ?`, id))
	if err != nil {
		if errors.Is(err, db.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get feed %d: %w", id, err)
	}
	return feed, nil
}

// DiscoverFeeds asks the configured discoverer for the feeds served by rawURL.
func (s *FeedService) DiscoverFeeds(ctx context.Context, rawURL string) ([]model.DiscoveredFeed, error) {
	if strings.TrimSpace(rawURL) == "" || s.discoverer == nil {
		return nil, ErrInvalidInput
	}
	feeds, err := s.discoverer.Discover(ctx, rawURL)
	if err != nil {
		return nil, discoveryError{cause: err}
	}
	return feeds, nil
}

// discoveryError preserves errors.Is/As while keeping private URLs and other
// upstream error text out of logs.
type discoveryError struct {
	cause error
}

func (e discoveryError) Unwrap() error { return e.cause }

func (e discoveryError) Error() string {
	if errors.Is(e.cause, context.Canceled) {
		return "feed discovery: request canceled"
	}
	if errors.Is(e.cause, context.DeadlineExceeded) {
		return "feed discovery: request timed out"
	}
	var networkError net.Error
	if errors.As(e.cause, &networkError) {
		if networkError.Timeout() {
			return "feed discovery: request timed out"
		}
		return "feed discovery: request failed"
	}
	return "feed discovery failed"
}

// CreateFeed subscribes to url, reactivating an unsubscribed feed with that
// URL instead of failing. A blank title falls back to the URL itself, and a
// successful create triggers an immediate background poll when a poller is
// configured.
func (s *FeedService) CreateFeed(ctx context.Context, url string, title string, categoryID *int64) (*model.Feed, error) {
	url = strings.TrimSpace(url)
	if url == "" || feeds.SafeHTTPURL(url) == "" {
		return nil, ErrInvalidInput
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = url
	}

	var id int64
	err := s.db.WriteQueryRow(ctx, `
		UPDATE feeds
		SET unsubscribed_at = NULL, paused = 0, title = ?,
		    category_id = COALESCE(?, category_id),
		    error_count = 0, last_error = NULL, next_poll_at = NULL,
		    etag = NULL, last_modified = NULL
		WHERE url = ? AND kind NOT IN ('manual', 'social') AND unsubscribed_at IS NOT NULL
		RETURNING id`, title, categoryID, url).Scan(&id)
	if errors.Is(err, db.ErrNoRows) {
		err = s.db.WriteQueryRow(ctx, `
			INSERT INTO feeds (kind, url, title, category_id)
			VALUES ('rss', ?, ?, ?)
			RETURNING id`, url, title, categoryID).Scan(&id)
	}
	if err != nil {
		return nil, feedWriteError("create feed", err)
	}

	feed, err := s.feedByID(ctx, id)
	if err != nil {
		return nil, err
	}

	s.triggerBackgroundPoll(ctx, feed.ID)
	return feed, nil
}

// FeedUpdate carries the optional fields to apply in UpdateFeed. Nil fields
// stay unchanged; ClearCategory takes precedence over CategoryID and CategoryName.
type FeedUpdate struct {
	Title         *string
	URL           *string
	CategoryID    *int64
	CategoryName  *string
	ClearCategory bool
	Paused        *bool
}

// UpdateFeed applies only the supplied fields to feed id. Changing the URL
// resets HTTP cache/error state and triggers a fresh background poll when the
// feed is active.
func (s *FeedService) UpdateFeed(ctx context.Context, id int64, patch FeedUpdate) (*model.Feed, error) {
	var newTitle string
	titleSet := patch.Title != nil
	if titleSet {
		newTitle = strings.TrimSpace(*patch.Title)
		if newTitle == "" {
			return nil, ErrInvalidInput
		}
	}

	var newURL string
	urlSet := patch.URL != nil
	if urlSet {
		newURL = strings.TrimSpace(*patch.URL)
		if newURL == "" || feeds.SafeHTTPURL(newURL) == "" {
			return nil, ErrInvalidInput
		}
	}

	var newCategoryName string
	categoryNameSet := !patch.ClearCategory && patch.CategoryName != nil
	if categoryNameSet {
		newCategoryName = strings.TrimSpace(*patch.CategoryName)
		if newCategoryName == "" {
			return nil, ErrInvalidInput
		}
	}

	var pausedValue bool
	pausedSet := patch.Paused != nil
	if pausedSet {
		pausedValue = *patch.Paused
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin feed update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var currentURL string
	if err := tx.QueryRow(ctx, `
		SELECT url FROM feeds
		WHERE id = ? AND kind NOT IN ('manual', 'social') AND unsubscribed_at IS NULL`, id).Scan(&currentURL); err != nil {
		if errors.Is(err, db.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("lock feed %d: %w", id, err)
	}

	urlChanged := urlSet && newURL != currentURL

	categorySet := patch.ClearCategory || patch.CategoryID != nil || categoryNameSet
	var newCategoryID *int64
	if categorySet && !patch.ClearCategory {
		if categoryNameSet {
			var resolvedID int64
			err := tx.QueryRow(ctx, `
				SELECT id FROM categories
				WHERE lower(name) = lower(?)
				ORDER BY id
				LIMIT 1`, newCategoryName).Scan(&resolvedID)
			if errors.Is(err, db.ErrNoRows) {
				err = tx.WriteQueryRow(ctx, `
					INSERT INTO categories (name)
					VALUES (?)
					ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
					RETURNING id`, newCategoryName).Scan(&resolvedID)
			}
			if err != nil {
				return nil, feedWriteError("upsert category", err)
			}
			newCategoryID = &resolvedID
		} else {
			newCategoryID = patch.CategoryID
		}
	}

	var updatedID int64
	if err := tx.WriteQueryRow(ctx, `
		UPDATE feeds SET
			title = CASE WHEN ? THEN ? ELSE title END,
			url = CASE WHEN ? THEN ? ELSE url END,
			etag = CASE WHEN ? THEN '' ELSE etag END,
			last_modified = CASE WHEN ? THEN '' ELSE last_modified END,
			last_error = CASE WHEN ? THEN '' ELSE last_error END,
			error_count = CASE WHEN ? THEN 0 ELSE error_count END,
			next_poll_at = CASE WHEN ? THEN ? ELSE next_poll_at END,
			category_id = CASE WHEN ? THEN ? ELSE category_id END,
			paused = CASE WHEN ? THEN ? ELSE paused END
		WHERE id = ?
		RETURNING id`,
		titleSet, newTitle,
		urlChanged, newURL,
		urlChanged,
		urlChanged,
		urlChanged,
		urlChanged,
		urlChanged, db.Now(),
		categorySet, newCategoryID,
		pausedSet, pausedValue,
		id).Scan(&updatedID); err != nil {
		if errors.Is(err, db.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, feedWriteError("update feed", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit feed update: %w", err)
	}

	feed, err := s.feedByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if urlChanged && !feed.Paused {
		s.triggerBackgroundPoll(ctx, feed.ID)
	}
	return feed, nil
}

func (s *FeedService) triggerBackgroundPoll(ctx context.Context, feedID int64) {
	if s.poller == nil {
		return
	}
	// Detach from the request context so a client disconnect cannot cancel the
	// poll, while bounding the work so it cannot run forever.
	go func() {
		bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = s.poller.PollFeedNow(bgCtx, feedID)
	}()
}

// DeleteFeed soft-unsubscribes a feed: the row and every historical article,
// FTS entry, embedding, and saved item stay put, while unsaved unread articles
// are marked read so they leave unread triage. The read-it-later system feed
// and already-unsubscribed feeds report ErrNotFound.
func (s *FeedService) DeleteFeed(ctx context.Context, id int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin feed deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := db.Now()
	tag, err := tx.Exec(ctx, `
		UPDATE feeds
		SET unsubscribed_at = ?, paused = 1
		WHERE id = ? AND kind NOT IN ('manual', 'social') AND unsubscribed_at IS NULL`, now, id)
	if err != nil {
		return fmt.Errorf("unsubscribe feed %d: %w", id, err)
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return fmt.Errorf("unsubscribe feed %d: %w", id, err)
	}
	if n == 0 {
		return ErrNotFound
	}

	if _, err := tx.Exec(ctx, `
		UPDATE articles
		SET is_read = 1, read_at = ?, state_updated_at = ?
		WHERE feed_id = ? AND is_read = 0 AND is_saved = 0`, now, now, id); err != nil {
		return fmt.Errorf("clear unread articles for feed %d: %w", id, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit feed deletion: %w", err)
	}
	return nil
}

// ImportOPML delegates OPML import to the configured codec.
func (s *FeedService) ImportOPML(ctx context.Context, r io.Reader) (int, error) {
	if s.opml == nil {
		return 0, ErrInvalidInput
	}
	return s.opml.ImportOPML(ctx, r)
}

// ExportOPML delegates OPML export to the configured codec.
func (s *FeedService) ExportOPML(ctx context.Context, w io.Writer) error {
	if s.opml == nil {
		return ErrInvalidInput
	}
	return s.opml.ExportOPML(ctx, w)
}

// GetHealth reports database reachability and pipeline counts. A failed ping
// degrades Status but does not abort the report; a failed count query does.
func (s *FeedService) GetHealth(ctx context.Context) (*model.HealthStatus, error) {
	status := &model.HealthStatus{Version: version.Version}
	if err := s.db.Ping(ctx); err == nil {
		status.DBOK = true
		status.Status = "ok"
	} else {
		status.Status = "degraded"
	}

	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM jobs WHERE status = 'pending'`).Scan(&status.PendingJobs); err != nil {
		return nil, fmt.Errorf("count pending jobs: %w", err)
	}
	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM jobs WHERE status = 'failed'`).Scan(&status.FailedJobs); err != nil {
		return nil, fmt.Errorf("count failed jobs: %w", err)
	}
	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM jobs WHERE status = 'pending' AND run_after > ?`, db.Now()).Scan(&status.DelayedJobs); err != nil {
		return nil, fmt.Errorf("count delayed jobs: %w", err)
	}
	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM feeds WHERE kind NOT IN ('manual', 'social') AND unsubscribed_at IS NULL`).Scan(&status.FeedCount); err != nil {
		return nil, fmt.Errorf("count feeds: %w", err)
	}
	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM articles`).Scan(&status.ArticleCount); err != nil {
		return nil, fmt.Errorf("count articles: %w", err)
	}
	if s.embedModel != "" {
		if err := s.db.QueryRow(ctx,
			`SELECT count(*) FROM article_embeddings WHERE model = ?`,
			s.embedModel).Scan(&status.EmbeddedArticleCount); err != nil {
			return nil, fmt.Errorf("count embedded articles for model %q: %w", s.embedModel, err)
		}
	} else {
		if err := s.db.QueryRow(ctx,
			`SELECT count(DISTINCT article_id) FROM article_embeddings`).Scan(&status.EmbeddedArticleCount); err != nil {
			return nil, fmt.Errorf("count embedded articles: %w", err)
		}
	}

	var lastClusterRun *time.Time
	if err := s.db.QueryRow(ctx,
		`SELECT max(updated_at) FROM story_clusters`).Scan(db.ScanNullTime(&lastClusterRun)); err != nil {
		return nil, fmt.Errorf("read last cluster run: %w", err)
	}
	status.LastClusterRun = lastClusterRun

	return status, nil
}

// GetFeedsHealth classifies every subscribed non-system feed as healthy,
// failing, stale, or paused. staleDays defaults to 90 and is clamped to
// [1, 3650].
func (s *FeedService) GetFeedsHealth(ctx context.Context, staleDays int) (*model.FeedHealthResponse, error) {
	if staleDays <= 0 {
		staleDays = 90
	} else if staleDays > 3650 {
		staleDays = 3650
	}
	now := time.Now().UTC()
	cutoff30d := db.FormatTime(now.Add(-30 * 24 * time.Hour))
	staleCutoff := now.Add(-time.Duration(staleDays) * 24 * time.Hour)

	rows, err := s.db.Query(ctx, `
		SELECT f.id, f.title, f.url, COALESCE(f.site_url, ''), f.kind,
		       f.paused, f.error_count, COALESCE(f.last_error, ''),
		       f.last_polled_at, f.next_poll_at,
		       (SELECT MAX(a.published_at) FROM articles a WHERE a.feed_id = f.id),
		       (SELECT COUNT(*) FROM articles a WHERE a.feed_id = f.id AND a.published_at >= ?)
		FROM feeds f
		WHERE f.kind NOT IN ('manual', 'social') AND f.unsubscribed_at IS NULL
		ORDER BY f.error_count DESC, lower(f.title), f.id`, cutoff30d)
	if err != nil {
		return nil, fmt.Errorf("query feed health: %w", err)
	}
	defer rows.Close()

	resp := &model.FeedHealthResponse{
		StaleDays: staleDays,
		Feeds:     make([]model.FeedHealthItem, 0),
	}
	for rows.Next() {
		var item model.FeedHealthItem
		if err := rows.Scan(
			&item.ID, &item.Title, &item.URL, &item.SiteURL, &item.Kind,
			&item.Paused, &item.ErrorCount, &item.LastError,
			db.ScanNullTime(&item.LastPolledAt), db.ScanNullTime(&item.NextPollAt),
			db.ScanNullTime(&item.LatestArticleAt), &item.ArticleCount30d,
		); err != nil {
			return nil, fmt.Errorf("scan feed health row: %w", err)
		}
		if item.LatestArticleAt != nil {
			days := int(now.Sub(item.LatestArticleAt.UTC()).Hours() / 24)
			if days < 0 {
				days = 0
			}
			item.DaysSincePost = &days
		}
		resp.Summary.Total++
		switch {
		case item.Paused:
			item.Status = "paused"
			resp.Summary.Paused++
		case item.ErrorCount > 0:
			item.Status = "failing"
			resp.Summary.Failing++
		case item.LatestArticleAt != nil && item.LatestArticleAt.Before(staleCutoff):
			item.Status = "stale"
			resp.Summary.Stale++
		case item.LatestArticleAt == nil && item.LastPolledAt != nil:
			item.Status = "stale"
			resp.Summary.Stale++
		default:
			item.Status = "healthy"
			resp.Summary.Healthy++
		}
		resp.Feeds = append(resp.Feeds, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate feed health rows: %w", err)
	}
	return resp, nil
}

// feedWriteError maps SQLite constraint violations to the service
// sentinels callers expect: a duplicate feed URL is a conflict, and an
// unknown category id is invalid input.
func feedWriteError(op string, err error) error {
	if db.IsUniqueViolation(err) {
		return ErrConflict
	}
	if db.IsForeignKeyViolation(err) {
		return ErrInvalidInput
	}
	return fmt.Errorf("%s: %w", op, err)
}
