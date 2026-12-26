package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/ranking"
)

// StreamService reads the sidebar, cursor-paginated reading streams, and
// individual articles. A story cluster is one triage unit: it appears once in
// a stream and contributes at most one unread count per topic.
type StreamService struct {
	db       *db.DB
	editions *EditionService
	social   *SocialService
}

// NewStreamService returns a StreamService backed by d.
func NewStreamService(d *db.DB) *StreamService {
	return &StreamService{db: d}
}

// WithEditions makes GetSync carry the latest dated edition. A nil service
// leaves LatestEdition out of every snapshot.
func (s *StreamService) WithEditions(editions *EditionService) *StreamService {
	s.editions = editions
	return s
}

// WithSocial enables batch voice hydration on GetStream pages.
func (s *StreamService) WithSocial(social *SocialService) *StreamService {
	s.social = social
	return s
}

const sidebarAllUnreadSQL = `
SELECT (
	(SELECT count(*) FROM story_clusters sc
	 WHERE EXISTS (
		SELECT 1
		FROM story_cluster_articles sca
		JOIN articles a ON a.id = sca.article_id
		WHERE sca.cluster_id = sc.id AND NOT a.is_read
	 ))
	+ (SELECT count(*) FROM articles a
	   WHERE NOT a.is_read
	     AND a.feed_id NOT IN (SELECT id FROM feeds WHERE kind = 'manual')
	     AND NOT EXISTS (SELECT 1 FROM story_cluster_articles sca WHERE sca.article_id = a.id))
)`

const (
	socialLinkFeedURLPrefix = "edition://social-links/"
)

// SocialLinkPlatform returns the normalized platform slug when feedURL names a
// per-platform social link feed (edition://social-links/<platform>). Legacy
// edition://social-links and ordinary feed URLs return "", false.
func SocialLinkPlatform(feedURL string) (string, bool) {
	trimmed := strings.TrimSpace(feedURL)
	if !strings.HasPrefix(trimmed, socialLinkFeedURLPrefix) {
		return "", false
	}
	plat := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, socialLinkFeedURLPrefix)))
	if plat == "" || strings.Contains(plat, "/") {
		return "", false
	}
	return plat, true
}

func platformLinkFeedPredicateSQL(articleAlias string) string {
	return fmt.Sprintf(`(%[1]s.feed_id = ? OR EXISTS (
		SELECT 1
		FROM social_post_attachments spa
		JOIN social_posts sp ON sp.id = spa.social_post_id
		JOIN social_accounts sa ON sa.id = sp.author_id
		WHERE spa.article_id = %[1]s.id
		  AND lower(sp.platform) = ?
		  AND spa.match_kind IN ('link', 'quote_link')
		  AND sp.ingest_origin != 'backlink'
		  AND sa.muted = 0
	))`, articleAlias)
}

const socialClusterMatchSQL = `(EXISTS (SELECT 1 FROM story_cluster_articles m JOIN articles ma ON ma.id = m.article_id JOIN feeds mf ON mf.id = ma.feed_id WHERE m.cluster_id = sc.id AND mf.kind = 'social') OR EXISTS (SELECT 1 FROM social_post_attachments spa JOIN social_posts sp ON sp.id = spa.social_post_id JOIN social_accounts sa ON sa.id = sp.author_id LEFT JOIN story_cluster_articles m ON m.article_id = spa.article_id WHERE sa.muted = 0 AND (sa.is_followed = 1 OR (spa.match_kind IN ('link', 'quote_link') AND sp.ingest_origin != 'backlink')) AND (spa.cluster_id = sc.id OR m.cluster_id = sc.id)))`

// socialArticleMatchSQLFor returns the predicate matching an article aliased
// articleAlias to the social stream. The feed kind check stays inside the
// predicate so callers can reuse it without joining feeds.
func socialArticleMatchSQLFor(articleAlias string) string {
	return fmt.Sprintf(`(%[1]s.feed_id IN (SELECT id FROM feeds WHERE kind = 'social') OR EXISTS (SELECT 1 FROM social_post_attachments spa JOIN social_posts sp ON sp.id = spa.social_post_id JOIN social_accounts sa ON sa.id = sp.author_id WHERE spa.article_id = %[1]s.id AND sa.muted = 0 AND (sa.is_followed = 1 OR (spa.match_kind IN ('link', 'quote_link') AND sp.ingest_origin != 'backlink'))))`, articleAlias)
}

var (
	socialArticleMatchSQL  = socialArticleMatchSQLFor("a")
	sidebarSocialUnreadSQL = `SELECT ((SELECT count(*) FROM story_clusters sc WHERE EXISTS (SELECT 1 FROM story_cluster_articles sca JOIN articles a ON a.id = sca.article_id WHERE sca.cluster_id = sc.id AND NOT a.is_read) AND ` + socialClusterMatchSQL + `) + (SELECT count(*) FROM articles a JOIN feeds f ON f.id = a.feed_id WHERE NOT a.is_read AND f.kind != 'manual' AND NOT EXISTS (SELECT 1 FROM story_cluster_articles sca WHERE sca.article_id = a.id) AND ` + socialArticleMatchSQL + `))`
)

const sidebarTopicsSQL = `
SELECT t.id, t.slug, t.name, t.description, t.source, t.prompt,
	COALESCE(f.value, 0) AS feedback_value,
	((
		SELECT count(*)
		FROM story_clusters sc
		WHERE EXISTS (
			SELECT 1
			FROM story_cluster_articles sca
			JOIN articles a ON a.id = sca.article_id
			WHERE sca.cluster_id = sc.id AND NOT a.is_read
		)
		AND EXISTS (
			SELECT 1
			FROM story_cluster_articles sca
			JOIN article_topics at ON at.article_id = sca.article_id
			WHERE sca.cluster_id = sc.id AND at.topic_id = t.id
		)
	) + (
		SELECT count(*)
		FROM articles a
		WHERE NOT a.is_read
			AND a.feed_id NOT IN (SELECT id FROM feeds WHERE kind = 'manual')
			AND NOT EXISTS (SELECT 1 FROM story_cluster_articles sca WHERE sca.article_id = a.id)
			AND EXISTS (SELECT 1 FROM article_topics at WHERE at.article_id = a.id AND at.topic_id = t.id)
	)) AS unread_count
FROM topics t
LEFT JOIN feedback f ON f.target_type = 'topic' AND f.target_id = t.id
WHERE t.status = 'active'`

const sidebarFeedsSQL = `
SELECT f.id, f.kind, f.title, f.url, f.category_id, COALESCE(c.name, ''),
	CASE WHEN f.kind = 'social' THEN 0 ELSE (SELECT count(*) FROM articles a WHERE a.feed_id = f.id AND NOT a.is_read) END,
	COALESCE(f.last_error, ''), f.error_count, CASE WHEN f.kind = 'social' THEN 0 ELSE f.paused END
FROM feeds f
LEFT JOIN categories c ON c.id = f.category_id
WHERE f.unsubscribed_at IS NULL
  AND (
    f.kind NOT IN ('manual', 'social')
    OR (f.kind = 'social' AND f.url LIKE 'edition://social-links/%')
  )
ORDER BY lower(f.title), f.id`

const sidebarCategoriesSQL = `
SELECT id, name, freshrss_id, created_at
FROM categories
ORDER BY lower(name), id`

// GetSidebar returns unread triage counts, the unread saved queue count, the
// total saved count, and the ordered sidebar rows.
func (s *StreamService) GetSidebar(ctx context.Context) (*model.SidebarData, error) {
	var data model.SidebarData
	if err := s.db.QueryRow(ctx, sidebarAllUnreadSQL).Scan(&data.AllUnread); err != nil {
		return nil, fmt.Errorf("count sidebar all-unread: %w", err)
	}
	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM articles WHERE is_saved = true AND is_read = false`).
		Scan(&data.SavedCount); err != nil {
		return nil, fmt.Errorf("count unread saved articles: %w", err)
	}
	if err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM articles WHERE is_saved = true`).
		Scan(&data.SavedTotal); err != nil {
		return nil, fmt.Errorf("count saved articles: %w", err)
	}
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM social_sources WHERE enabled = 1), (`+sidebarSocialUnreadSQL+`)`).
		Scan(&data.SocialConnected, &data.SocialUnread); err != nil {
		return nil, fmt.Errorf("count social sidebar: %w", err)
	}

	topics, err := s.loadSidebarTopics(ctx)
	if err != nil {
		return nil, err
	}
	feeds, err := s.loadSidebarFeeds(ctx)
	if err != nil {
		return nil, err
	}
	categories, err := s.loadSidebarCategories(ctx)
	if err != nil {
		return nil, err
	}
	data.Topics = topics
	data.Feeds = feeds
	data.Categories = categories
	return &data, nil
}

func (s *StreamService) loadSidebarTopics(ctx context.Context) ([]model.SidebarTopic, error) {
	rows, err := s.db.Query(ctx, sidebarTopicsSQL)
	if err != nil {
		return nil, fmt.Errorf("query sidebar topics: %w", err)
	}
	defer rows.Close()

	topics := make([]model.SidebarTopic, 0)
	for rows.Next() {
		var topic model.SidebarTopic
		var feedback int
		if err := rows.Scan(&topic.ID, &topic.Slug, &topic.Name, &topic.Description, &topic.Source, &topic.Prompt, &feedback, &topic.UnreadCount); err != nil {
			return nil, fmt.Errorf("scan sidebar topic: %w", err)
		}
		topic.FeedbackValue = int16(feedback)
		topic.IsDimmed = topic.FeedbackValue == -1
		topic.SortScore = 100*float64(topic.FeedbackValue) + float64(topic.UnreadCount)
		topics = append(topics, topic)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sidebar topics: %w", err)
	}

	// Non-dimmed topics first, then SortScore DESC, lower(name) ASC, id ASC.
	// Dimmed topics keep the same sub-ordering but sort last.
	sort.Slice(topics, func(i, j int) bool {
		left, right := topics[i], topics[j]
		if left.IsDimmed != right.IsDimmed {
			return !left.IsDimmed
		}
		if left.SortScore != right.SortScore {
			return left.SortScore > right.SortScore
		}
		leftName := strings.ToLower(left.Name)
		rightName := strings.ToLower(right.Name)
		if leftName != rightName {
			return leftName < rightName
		}
		return left.ID < right.ID
	})
	return topics, nil
}

func (s *StreamService) loadSidebarFeeds(ctx context.Context) ([]model.SidebarFeed, error) {
	rows, err := s.db.Query(ctx, sidebarFeedsSQL)
	if err != nil {
		return nil, fmt.Errorf("query sidebar feeds: %w", err)
	}
	defer rows.Close()

	candidates := make([]model.SidebarFeed, 0)
	hasSocialFeed := false
	for rows.Next() {
		var feed model.SidebarFeed
		var categoryID *int64
		if err := rows.Scan(
			&feed.ID, &feed.Kind, &feed.Title, &feed.URL, &categoryID, &feed.CategoryName,
			&feed.UnreadCount, &feed.LastError, &feed.ErrorCount, &feed.Paused,
		); err != nil {
			return nil, fmt.Errorf("scan sidebar feed: %w", err)
		}
		feed.CategoryID = categoryID
		if feed.Kind == "social" {
			hasSocialFeed = true
		}
		candidates = append(candidates, feed)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sidebar feeds: %w", err)
	}
	rows.Close()

	if !hasSocialFeed {
		return candidates, nil
	}

	activePlatforms, err := s.loadActiveSocialPlatforms(ctx)
	if err != nil {
		return nil, err
	}

	unreadSQL := `
		SELECT count(*)
		FROM articles a
		JOIN feeds af ON af.id = a.feed_id
		WHERE NOT a.is_read
		  AND af.kind != 'manual'
		  AND ` + platformLinkFeedPredicateSQL("a")

	feeds := make([]model.SidebarFeed, 0, len(candidates))
	for _, feed := range candidates {
		if feed.Kind != "social" {
			feeds = append(feeds, feed)
			continue
		}
		plat, ok := SocialLinkPlatform(feed.URL)
		if !ok {
			continue
		}
		if err := s.db.QueryRow(ctx, unreadSQL, feed.ID, plat).Scan(&feed.UnreadCount); err != nil {
			return nil, fmt.Errorf("count unread for social link feed %d (%s): %w", feed.ID, plat, err)
		}
		if activePlatforms[plat] || feed.UnreadCount > 0 {
			feeds = append(feeds, feed)
		}
	}
	return feeds, nil
}

func (s *StreamService) loadActiveSocialPlatforms(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT platform, config_json FROM social_sources WHERE enabled = 1`)
	if err != nil {
		return nil, fmt.Errorf("query active social platforms: %w", err)
	}
	defer rows.Close()

	active := make(map[string]bool)
	for rows.Next() {
		var rawPlat, cfgJSON string
		if err := rows.Scan(&rawPlat, &cfgJSON); err != nil {
			return nil, fmt.Errorf("scan active social platform: %w", err)
		}
		plat := strings.ToLower(strings.TrimSpace(rawPlat))
		if plat == "" {
			continue
		}
		if plat != "feedback" {
			active[plat] = true
			continue
		}
		cfg, err := mergeSocialConfig(cfgJSON, nil, nil, nil, nil)
		if err != nil {
			continue
		}
		disabledSet := make(map[string]bool, len(cfg.DisabledSources))
		for _, k := range cfg.DisabledSources {
			disabledSet[k] = true
		}
		for _, ds := range cfg.DiscoveredSources {
			dsPlat := strings.ToLower(strings.TrimSpace(ds.Platform))
			dsSlug := strings.ToLower(strings.TrimSpace(ds.Slug))
			if dsPlat == "" {
				continue
			}
			if dsSlug != "" && disabledSet[dsPlat+"/"+dsSlug] {
				continue
			}
			active[dsPlat] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active social platforms: %w", err)
	}
	return active, nil
}

func (s *StreamService) feedSocialLinkPlatform(ctx context.Context, feedID int64) (string, error) {
	var kind, feedURL string
	err := s.db.QueryRow(ctx, `SELECT kind, url FROM feeds WHERE id = ?`, feedID).Scan(&kind, &feedURL)
	if errors.Is(err, db.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load feed %d: %w", feedID, err)
	}
	if kind != "social" {
		return "", nil
	}
	plat, ok := SocialLinkPlatform(feedURL)
	if !ok {
		return "", nil
	}
	return plat, nil
}

func (s *StreamService) loadSidebarCategories(ctx context.Context) ([]model.Category, error) {
	rows, err := s.db.Query(ctx, sidebarCategoriesSQL)
	if err != nil {
		return nil, fmt.Errorf("query sidebar categories: %w", err)
	}
	defer rows.Close()

	categories := make([]model.Category, 0)
	for rows.Next() {
		var category model.Category
		var freshrssID *int64
		if err := rows.Scan(&category.ID, &category.Name, &freshrssID, db.ScanTime(&category.CreatedAt)); err != nil {
			return nil, fmt.Errorf("scan sidebar category: %w", err)
		}
		category.FreshRSSID = freshrssID
		categories = append(categories, category)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sidebar categories: %w", err)
	}
	return categories, nil
}

// streamEntry carries the sort keys that model.StreamItem does not expose.
type streamEntry struct {
	item        model.StreamItem
	publishedAt time.Time
	savedAt     *time.Time
}

const streamDefaultLimit = 50
const streamMaxLimit = 200

// GetStream returns one cursor-paginated page of a reading stream.
func (s *StreamService) GetStream(ctx context.Context, q model.StreamQuery) (*model.StreamPage, error) {
	if q.Scope != "all" && q.Scope != "topic" && q.Scope != "feed" && q.Scope != "saved" && q.Scope != "social" {
		return nil, ErrInvalidInput
	}
	if q.Sort == "" {
		if q.Scope == "saved" {
			q.Sort = "chrono"
		} else {
			q.Sort = "ranked"
		}
	}
	if q.Sort != "ranked" && q.Sort != "chrono" {
		return nil, ErrInvalidInput
	}
	if q.Filter == "" {
		if q.Scope == "saved" {
			q.Filter = "all"
		} else {
			q.Filter = "unread"
		}
	}
	if q.Filter != "unread" && q.Filter != "all" {
		return nil, ErrInvalidInput
	}
	if (q.Scope == "topic" || q.Scope == "feed") && q.ScopeID <= 0 {
		return nil, ErrInvalidInput
	}

	limit := q.Limit
	if limit < 1 {
		limit = streamDefaultLimit
	} else if limit > streamMaxLimit {
		limit = streamMaxLimit
	}

	offset, err := decodeStreamCursor(q.Cursor)
	if err != nil {
		return nil, err
	}

	var socialLinkPlat string
	if q.Scope == "feed" {
		socialLinkPlat, err = s.feedSocialLinkPlatform(ctx, q.ScopeID)
		if err != nil {
			return nil, err
		}
	}
	// Feed and saved chrono streams are one flat ordered list, so SQL applies
	// the cursor offset and limit instead of loading every match.
	if q.Sort == "chrono" && (q.Scope == "feed" || q.Scope == "saved") {
		return s.getChronoArticlePage(ctx, q, limit, offset, socialLinkPlat)
	}

	entries := make([]streamEntry, 0)
	switch q.Scope {
	case "all", "topic", "social":
		clusterEntries, err := s.loadClusterEntries(ctx, q, limit, offset)
		if err != nil {
			return nil, err
		}
		articleEntries, err := s.loadArticleEntries(ctx, q, limit, offset, "")
		if err != nil {
			return nil, err
		}
		entries = append(entries, clusterEntries...)
		entries = append(entries, articleEntries...)
	case "feed", "saved":
		articleEntries, err := s.loadArticleEntries(ctx, q, limit, offset, socialLinkPlat)
		if err != nil {
			return nil, err
		}
		entries = append(entries, articleEntries...)
	}

	if err := s.scoreStreamEntries(ctx, entries); err != nil {
		return nil, err
	}

	switch q.Sort {
	case "ranked":
		sort.Slice(entries, func(i, j int) bool {
			return rankedLess(entries[i], entries[j])
		})
	case "chrono":
		if q.Scope == "saved" {
			sort.Slice(entries, func(i, j int) bool {
				return savedChronoLess(entries[i], entries[j])
			})
		} else {
			sort.Slice(entries, func(i, j int) bool {
				return chronoLess(entries[i], entries[j])
			})
		}
	}

	start := offset
	if start > len(entries) {
		start = len(entries)
	}
	end := start + limit
	if end > len(entries) {
		end = len(entries)
	}
	page := &model.StreamPage{Items: make([]model.StreamItem, 0, end-start)}
	for _, entry := range entries[start:end] {
		page.Items = append(page.Items, entry.item)
	}
	if end < len(entries) {
		page.HasMore = true
		page.NextCursor = encodeStreamCursor(end)
	}
	if err := s.hydratePageMediaAndVoices(ctx, page.Items); err != nil {
		return nil, err
	}
	return page, nil
}

// streamCandidateMinimum is the smallest recency window a ranked or mixed
// stream scan reads.
const streamCandidateMinimum = 2000

// streamCandidateSlack pads a ranked scan so in-memory ranking still has
// candidates to promote past the requested page.
const streamCandidateSlack = 200

// streamCandidateLimit bounds how many lightweight article rows a ranked or
// mixed stream scan reads. The page itself needs at most limit rows, and the
// scan keeps a generous recency window rather than the whole archive.
func streamCandidateLimit(offset, limit int) int {
	rows := offset + limit*4 + streamCandidateSlack
	if rows < streamCandidateMinimum {
		return streamCandidateMinimum
	}
	return rows
}

func corroborationCount(item model.StreamItem) int {
	if item.IndependentSourceCount != nil && *item.IndependentSourceCount > 0 {
		return *item.IndependentSourceCount
	}
	return item.DistinctFeedCount
}

// rankScore clamps affinity to [-1, 1] and combines it with recency, feed
// diversity, and followed social sharers. Articles always pass
// distinctFeedCount 1.
func rankScore(affinity float32, publishedAt time.Time, distinctFeedCount, followedSharers int, now time.Time) float64 {
	return ranking.RankScoreAt(float64(affinity), publishedAt, distinctFeedCount, followedSharers, now)
}

func (s *StreamService) scoreStreamEntries(ctx context.Context, entries []streamEntry) error {
	if len(entries) == 0 {
		return nil
	}
	var cIDs, aIDs []int64
	for _, e := range entries {
		if e.item.Kind == "cluster" {
			cIDs = append(cIDs, e.item.ID)
		} else {
			aIDs = append(aIDs, e.item.ID)
		}
	}
	counts, cJSON, aJSON := make(map[string]int), db.JSONInt64s(cIDs), db.JSONInt64s(aIDs)
	rows, err := s.db.Query(ctx, `SELECT 'cluster', COALESCE(spa.cluster_id, sca.cluster_id), COUNT(DISTINCT sp.author_id) FROM social_post_attachments spa JOIN social_posts sp ON sp.id = spa.social_post_id JOIN social_accounts sa ON sa.id = sp.author_id LEFT JOIN story_cluster_articles sca ON sca.article_id = spa.article_id WHERE sa.is_followed = 1 AND sa.muted = 0 AND (spa.cluster_id IN (SELECT value FROM json_each(?)) OR sca.cluster_id IN (SELECT value FROM json_each(?))) GROUP BY 2
		UNION ALL
		SELECT 'article', spa.article_id, COUNT(DISTINCT sp.author_id) FROM social_post_attachments spa JOIN social_posts sp ON sp.id = spa.social_post_id JOIN social_accounts sa ON sa.id = sp.author_id WHERE sa.is_followed = 1 AND sa.muted = 0 AND spa.article_id IN (SELECT value FROM json_each(?)) GROUP BY 2`, cJSON, cJSON, aJSON)
	if err != nil {
		return fmt.Errorf("load followed sharer counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var id int64
		var n int
		if err := rows.Scan(&k, &id, &n); err != nil {
			return err
		}
		counts[fmt.Sprintf("%s:%d", k, id)] = n
	}
	if err := rows.Err(); err != nil {
		return err
	}
	now := time.Now().UTC()
	for i := range entries {
		entries[i].item.RankScore = rankScore(entries[i].item.AffinityScore, entries[i].publishedAt, corroborationCount(entries[i].item), counts[fmt.Sprintf("%s:%d", entries[i].item.Kind, entries[i].item.ID)], now)
	}
	return nil
}

func (s *StreamService) hydratePageMediaAndVoices(ctx context.Context, items []model.StreamItem) error {
	err := s.hydrateLeadImages(ctx, items)
	if err == nil && s.social != nil {
		err = s.social.LoadVoicesForStreamItems(ctx, items)
	}
	return err
}

// rankedLess orders non-dimmed items above dimmed items, then by rank score,
// published time, kind, and id.
func rankedLess(left, right streamEntry) bool {
	if left.item.IsDimmed != right.item.IsDimmed {
		return !left.item.IsDimmed
	}
	if left.item.RankScore != right.item.RankScore {
		return left.item.RankScore > right.item.RankScore
	}
	if !left.publishedAt.Equal(right.publishedAt) {
		return left.publishedAt.After(right.publishedAt)
	}
	if left.item.Kind != right.item.Kind {
		return left.item.Kind < right.item.Kind
	}
	return left.item.ID < right.item.ID
}

// chronoLess is a strict published_at DESC ordering that leaves dimmed items
// in place.
func chronoLess(left, right streamEntry) bool {
	if !left.publishedAt.Equal(right.publishedAt) {
		return left.publishedAt.After(right.publishedAt)
	}
	if left.item.Kind != right.item.Kind {
		return left.item.Kind < right.item.Kind
	}
	return left.item.ID < right.item.ID
}

// savedChronoLess orders saved articles by saved_at DESC, id DESC.
func savedChronoLess(left, right streamEntry) bool {
	var leftSaved, rightSaved time.Time
	if left.savedAt != nil {
		leftSaved = *left.savedAt
	}
	if right.savedAt != nil {
		rightSaved = *right.savedAt
	}
	if !leftSaved.Equal(rightSaved) {
		return leftSaved.After(rightSaved)
	}
	return left.item.ID > right.item.ID
}

func decodeStreamCursor(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, ErrInvalidInput
	}
	offset, err := strconv.Atoi(string(raw))
	if err != nil || offset < 0 {
		return 0, ErrInvalidInput
	}
	return offset, nil
}

func encodeStreamCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

// statementBuilder numbers positional parameters in the order they are added.
type statementBuilder struct {
	args []any
}

func (b *statementBuilder) arg(value any) string {
	b.args = append(b.args, value)
	return "?"
}

// feedTitleColumn displays the site name or domain from source_meta for manual
// and social-link articles, falling back to "Saved" or f.title.
const feedTitleColumn = `CASE WHEN f.kind IN ('manual', 'social') AND json_valid(COALESCE(a.source_meta, 'null')) THEN COALESCE(NULLIF(json_extract(a.source_meta, '$.site_name'), ''), NULLIF(json_extract(a.source_meta, '$.domain'), ''), CASE WHEN f.kind = 'social' THEN f.title ELSE 'Saved' END) ELSE f.title END`

const articleColumns = `a.id, a.feed_id, ` + feedTitleColumn + `, f.kind, a.guid, a.url, COALESCE(a.canonical_url, ''),
	a.linked_urls, a.title, COALESCE(a.author, ''),
	COALESCE(a.content_html, ''), COALESCE(a.content_text, ''),
	COALESCE(a.extracted_html, ''), COALESCE(a.extracted_text, ''),
		a.extraction_status, COALESCE(a.source_meta, 'null'),
	a.published_at, a.fetched_at, a.is_read, a.read_at, a.is_saved, a.saved_at,
	a.state_updated_at, a.freshrss_id,
		COALESCE(fb.value, 0),
		COALESCE(fb.value, s.affinity_score, 0),
	COALESCE(s.is_dimmed, false) OR COALESCE(fb.value = -1, false)`

const articleJoins = `
FROM articles a
JOIN feeds f ON f.id = a.feed_id
LEFT JOIN article_scores s ON s.article_id = a.id
LEFT JOIN feedback fb ON fb.target_type = 'article' AND fb.target_id = a.id`

const articleSelectSQL = `SELECT ` + articleColumns + articleJoins

// streamArticleColumns is the lightweight projection behind stream rows. The
// full body is fetched on demand by GetArticle, so listing never loads whole
// HTML and text columns; only a bounded snippet rides along.
const streamArticleColumns = `a.id, a.feed_id, ` + feedTitleColumn + `, f.kind, a.guid, a.url, COALESCE(a.canonical_url, ''),
	a.linked_urls, a.title, COALESCE(a.author, ''),
	substr(COALESCE(NULLIF(trim(a.content_text), ''), trim(a.extracted_text), ''), 1, 360),
	CASE WHEN length(trim(COALESCE(a.content_text, ''))) <= 500
		AND length(COALESCE(a.content_html, '')) <= 4096
	THEN COALESCE(a.content_html, '') ELSE '' END,
	a.extraction_status, COALESCE(a.source_meta, 'null'),
	a.published_at, a.fetched_at, a.is_read, a.read_at, a.is_saved, a.saved_at,
	a.state_updated_at, a.freshrss_id,
	COALESCE(fb.value, 0),
	COALESCE(fb.value, s.affinity_score, 0),
	COALESCE(s.is_dimmed, false) OR COALESCE(fb.value = -1, false)`

// articleScan holds the nullable columns that model.Article represents with
// pointer fields.
type articleScan struct {
	article    model.Article
	sourceMeta string
	readAt     *time.Time
	savedAt    *time.Time
	freshrssID *int64
	feedback   int
	affinity   float64
}

func (a *articleScan) dests() []any {
	return []any{
		&a.article.ID, &a.article.FeedID, &a.article.FeedTitle, &a.article.FeedKind, &a.article.GUID,
		&a.article.URL, &a.article.CanonicalURL, db.ScanStringSlice(&a.article.LinkedURLs),
		&a.article.Title, &a.article.Author, &a.article.ContentHTML,
		&a.article.ContentText, &a.article.ExtractedHTML, &a.article.ExtractedText,
		&a.article.ExtractionStatus, &a.sourceMeta, db.ScanTime(&a.article.PublishedAt),
		db.ScanTime(&a.article.FetchedAt), &a.article.IsRead, db.ScanNullTime(&a.readAt), &a.article.IsSaved,
		db.ScanNullTime(&a.savedAt), db.ScanTime(&a.article.StateUpdatedAt), &a.freshrssID, &a.feedback,
		&a.affinity, &a.article.IsDimmed,
	}
}

func (a *articleScan) articleValue() model.Article {
	article := a.article
	article.ReadAt = a.readAt
	article.SavedAt = a.savedAt
	article.FreshRSSID = a.freshrssID
	article.FeedbackValue = int16(a.feedback)
	article.AffinityScore = float32(a.affinity)
	applySavedMeta(&article, a.sourceMeta)
	return article
}

func scanArticle(row rowScanner) (model.Article, error) {
	var scan articleScan
	if err := row.Scan(scan.dests()...); err != nil {
		return model.Article{}, err
	}
	return scan.articleValue(), nil
}

// applySavedMeta reads the shared read-it-later fields out of an article's
// source_meta document while preserving the raw JSON for API consumers.
func applySavedMeta(article *model.Article, raw string) {
	if raw == "" || raw == "null" {
		return
	}
	article.SourceMeta = json.RawMessage(raw)
	var meta model.SavedMeta
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return
	}
	article.Note = meta.Note
	article.ExtractionError = meta.ExtractionError
}

// sourceMetaImageURL returns the validated lead image stored in source_meta.
func sourceMetaImageURL(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var meta model.SavedMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return ""
	}
	return feeds.SafeHTTPURL(meta.ImageURL)
}

// streamArticleScan holds the columns streamArticleColumns selects.
type streamArticleScan struct {
	article     model.Article
	snippet     string
	previewHTML string
	sourceMeta  string
	readAt      *time.Time
	savedAt     *time.Time
	freshrssID  *int64
	feedback    int
	affinity    float64
}

func (a *streamArticleScan) dests() []any {
	return []any{
		&a.article.ID, &a.article.FeedID, &a.article.FeedTitle, &a.article.FeedKind, &a.article.GUID,
		&a.article.URL, &a.article.CanonicalURL, db.ScanStringSlice(&a.article.LinkedURLs),
		&a.article.Title, &a.article.Author, &a.snippet, &a.previewHTML,
		&a.article.ExtractionStatus, &a.sourceMeta,
		db.ScanTime(&a.article.PublishedAt), db.ScanTime(&a.article.FetchedAt), &a.article.IsRead,
		db.ScanNullTime(&a.readAt), &a.article.IsSaved, db.ScanNullTime(&a.savedAt), db.ScanTime(&a.article.StateUpdatedAt),
		&a.freshrssID, &a.feedback, &a.affinity, &a.article.IsDimmed,
	}
}

func (a *streamArticleScan) articleValue() model.Article {
	article := a.article
	article.ReadAt = a.readAt
	article.SavedAt = a.savedAt
	article.FreshRSSID = a.freshrssID
	article.FeedbackValue = int16(a.feedback)
	article.AffinityScore = float32(a.affinity)
	article.Snippet = a.snippet
	article.PreviewHTML = a.previewHTML
	applySavedMeta(&article, a.sourceMeta)
	return article
}

// articleConditions builds the WHERE conditions and arguments shared by the
// flat-article stream queries.
func articleConditions(builder *statementBuilder, q model.StreamQuery, socialLinkPlat string) []string {
	conditions := make([]string, 0, 5)
	switch q.Scope {
	case "all", "topic":
		conditions = append(conditions,
			"f.kind != 'manual'",
			`NOT EXISTS (SELECT 1 FROM story_cluster_articles sca WHERE sca.article_id = a.id)`)
	case "social":
		conditions = append(conditions,
			"f.kind != 'manual'",
			`NOT EXISTS (SELECT 1 FROM story_cluster_articles sca WHERE sca.article_id = a.id)`, socialArticleMatchSQL)
	case "feed":
		if socialLinkPlat != "" {
			conditions = append(conditions, "f.kind != 'manual'", platformLinkFeedPredicateSQL("a"))
			builder.arg(q.ScopeID)
			builder.arg(socialLinkPlat)
		} else {
			conditions = append(conditions, "f.kind != 'manual'", "a.feed_id = "+builder.arg(q.ScopeID))
		}
	case "saved":
		conditions = append(conditions, "a.is_saved = true")
	}
	if q.Scope == "topic" {
		conditions = append(conditions,
			"EXISTS (SELECT 1 FROM article_topics at WHERE at.article_id = a.id AND at.topic_id = "+builder.arg(q.ScopeID)+")")
	}
	if q.Filter == "unread" {
		conditions = append(conditions, "NOT a.is_read")
	}
	if q.Query != "" {
		if fts := db.FormatFTSQuery(q.Query); fts != "" {
			conditions = append(conditions,
				"a.id IN (SELECT rowid FROM articles_fts WHERE articles_fts MATCH "+builder.arg(fts)+")")
		} else {
			conditions = append(conditions, "1 = 0")
		}
	}
	return conditions
}

// loadArticleEntries loads the flat article items for a stream: unclustered
// articles in the all/topic scopes, and every article in the feed/saved
// scopes. The scan is bounded by streamCandidateLimit so a large archive never
// streams whole tables into memory.
func (s *StreamService) loadArticleEntries(ctx context.Context, q model.StreamQuery, limit, offset int, socialLinkPlat string) ([]streamEntry, error) {
	builder := &statementBuilder{}
	conditions := articleConditions(builder, q, socialLinkPlat)
	sql := `SELECT ` + streamArticleColumns + articleJoins +
		"\nWHERE " + strings.Join(conditions, "\n  AND ") +
		"\nORDER BY a.published_at DESC, a.id DESC" +
		"\nLIMIT " + builder.arg(streamCandidateLimit(offset, limit))
	return s.scanStreamArticles(ctx, sql, builder.args)
}

// getChronoArticlePage returns one SQL-paginated page of a flat chronological
// feed or saved stream.
func (s *StreamService) getChronoArticlePage(ctx context.Context, q model.StreamQuery, limit, offset int, socialLinkPlat string) (*model.StreamPage, error) {
	entries, hasMore, err := s.loadChronoArticlePage(ctx, q, limit, offset, socialLinkPlat)
	if err != nil {
		return nil, err
	}
	if err := s.scoreStreamEntries(ctx, entries); err != nil {
		return nil, err
	}
	page := &model.StreamPage{Items: make([]model.StreamItem, 0, len(entries))}
	for i := range entries {
		page.Items = append(page.Items, entries[i].item)
	}
	if hasMore {
		page.HasMore = true
		page.NextCursor = encodeStreamCursor(offset + len(page.Items))
	}
	if err := s.hydratePageMediaAndVoices(ctx, page.Items); err != nil {
		return nil, err
	}
	return page, nil
}

// loadChronoArticlePage loads one SQL-paginated page of a flat chronological
// feed or saved stream. The limit+1 row reveals whether another page exists.
func (s *StreamService) loadChronoArticlePage(ctx context.Context, q model.StreamQuery, limit, offset int, socialLinkPlat string) ([]streamEntry, bool, error) {
	builder := &statementBuilder{}
	conditions := articleConditions(builder, q, socialLinkPlat)
	orderBy := "a.published_at DESC, a.id ASC"
	if q.Scope == "saved" {
		orderBy = "a.saved_at DESC NULLS LAST, a.id DESC"
	}
	sql := `SELECT ` + streamArticleColumns + articleJoins +
		"\nWHERE " + strings.Join(conditions, "\n  AND ") +
		"\nORDER BY " + orderBy +
		"\nLIMIT " + builder.arg(limit+1) +
		"\nOFFSET " + builder.arg(offset)
	entries, err := s.scanStreamArticles(ctx, sql, builder.args)
	if err != nil {
		return nil, false, err
	}
	if len(entries) > limit {
		return entries[:limit], true, nil
	}
	return entries, false, nil
}

// scanStreamArticles runs a lightweight article query and assembles the
// stream entries, loading topic badges for only the rows it scanned.
func (s *StreamService) scanStreamArticles(ctx context.Context, sql string, args []any) ([]streamEntry, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("query stream articles: %w", err)
	}
	defer rows.Close()

	articles := make([]model.Article, 0)
	articleIDs := make([]int64, 0)
	for rows.Next() {
		var scan streamArticleScan
		if err := rows.Scan(scan.dests()...); err != nil {
			return nil, fmt.Errorf("scan stream article: %w", err)
		}
		article := scan.articleValue()
		articles = append(articles, article)
		articleIDs = append(articleIDs, article.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate stream articles: %w", err)
	}

	topics, err := s.loadArticleTopics(ctx, articleIDs)
	if err != nil {
		return nil, err
	}
	entries := make([]streamEntry, 0, len(articles))
	for i := range articles {
		articles[i].Topics = topics[articles[i].ID]
		entries = append(entries, streamEntry{
			item:        articleStreamItem(articles[i]),
			publishedAt: articles[i].PublishedAt,
			savedAt:     articles[i].SavedAt,
		})
	}
	return entries, nil
}

func articleStreamItem(article model.Article) model.StreamItem {
	return model.StreamItem{
		Kind:              "article",
		ID:                article.ID,
		Headline:          article.Title,
		PublishedAt:       article.PublishedAt,
		FeedID:            article.FeedID,
		FeedTitle:         article.FeedTitle,
		FeedKind:          article.FeedKind,
		URL:               article.URL,
		Author:            article.Author,
		Snippet:           article.Snippet,
		PreviewHTML:       article.PreviewHTML,
		IsRead:            article.IsRead,
		IsSaved:           article.IsSaved,
		SavedAt:           article.SavedAt,
		Note:              article.Note,
		ExtractionStatus:  article.ExtractionStatus,
		IsDimmed:          article.IsDimmed,
		AffinityScore:     article.AffinityScore,
		FeedbackValue:     article.FeedbackValue,
		DistinctFeedCount: 1,
		Topics:            article.Topics,
	}
}

// hydrateLeadImages fills ImageURL on a finished stream page from one bounded
// query over just the page's article IDs. Cluster items take the first
// non-empty member image, so full HTML never rides in the stream listing.
func (s *StreamService) hydrateLeadImages(ctx context.Context, items []model.StreamItem) error {
	articleIDs := make([]int64, 0, len(items))
	seen := make(map[int64]bool, len(items))
	addID := func(id int64) {
		if !seen[id] {
			seen[id] = true
			articleIDs = append(articleIDs, id)
		}
	}
	for _, item := range items {
		if item.Kind == "article" {
			addID(item.ID)
			continue
		}
		for _, member := range item.Articles {
			addID(member.ID)
		}
	}
	if len(articleIDs) == 0 {
		return nil
	}

	rows, err := s.db.Query(ctx,
		`SELECT id, url, COALESCE(content_html, ''), COALESCE(extracted_html, ''), COALESCE(source_meta, 'null')
FROM articles WHERE id IN (SELECT value FROM json_each(?))`, db.JSONInt64s(articleIDs))
	if err != nil {
		return fmt.Errorf("query lead images: %w", err)
	}
	defer rows.Close()

	images := make(map[int64]string, len(articleIDs))
	for rows.Next() {
		var id int64
		var articleURL, contentHTML, extractedHTML, sourceMeta string
		if err := rows.Scan(&id, &articleURL, &contentHTML, &extractedHTML, &sourceMeta); err != nil {
			return fmt.Errorf("scan lead image: %w", err)
		}
		images[id] = leadImageURL(articleURL, contentHTML, extractedHTML)
		if images[id] == "" {
			images[id] = sourceMetaImageURL([]byte(sourceMeta))
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate lead images: %w", err)
	}

	for i := range items {
		item := &items[i]
		if item.Kind == "article" {
			item.ImageURL = images[item.ID]
			continue
		}
		for j := range item.Articles {
			item.Articles[j].ImageURL = images[item.Articles[j].ID]
			if item.ImageURL == "" {
				item.ImageURL = item.Articles[j].ImageURL
			}
		}
	}
	return nil
}

// leadImageURL picks the lead image from the feed content, falling back to the
// readability extraction when the feed body is empty.
func leadImageURL(articleURL, contentHTML, extractedHTML string) string {
	body := contentHTML
	if body == "" {
		body = extractedHTML
	}
	return feeds.ExtractLeadImage(articleURL, body)
}

const clusterHasUnreadMemberSQL = `EXISTS (
	SELECT 1
	FROM story_cluster_articles m
	JOIN articles ma ON ma.id = m.article_id
	WHERE m.cluster_id = sc.id AND NOT ma.is_read
)`

type clusterRow struct {
	id            int64
	headline      string
	overviewHTML  string
	lastPublished time.Time
	feedbackValue int16
	// independentSources is nil when not computed yet.
	independentSources *int
}

// loadClusterEntries loads the cluster items matching a stream scope, with
// every member article attached. The scan is bounded by streamCandidateLimit
// so a large archive never streams whole tables into memory.
func (s *StreamService) loadClusterEntries(ctx context.Context, q model.StreamQuery, limit, offset int) ([]streamEntry, error) {
	builder := &statementBuilder{}
	conditions := make([]string, 0, 3)
	switch q.Scope {
	case "all":
		if q.Filter == "unread" {
			conditions = append(conditions, clusterHasUnreadMemberSQL)
		} else {
			conditions = append(conditions,
				`EXISTS (SELECT 1 FROM story_cluster_articles m WHERE m.cluster_id = sc.id)`)
		}
	case "topic":
		conditions = append(conditions, `EXISTS (
			SELECT 1
			FROM story_cluster_articles m
			JOIN article_topics mt ON mt.article_id = m.article_id
			WHERE m.cluster_id = sc.id AND mt.topic_id = `+builder.arg(q.ScopeID)+`
		)`)
		if q.Filter == "unread" {
			conditions = append(conditions, clusterHasUnreadMemberSQL)
		}
	case "social":
		conditions = append(conditions, socialClusterMatchSQL)
		if q.Filter == "unread" {
			conditions = append(conditions, clusterHasUnreadMemberSQL)
		}
	}
	if q.Query != "" {
		if fts := db.FormatFTSQuery(q.Query); fts != "" {
			conditions = append(conditions, `EXISTS (
				SELECT 1
				FROM story_cluster_articles m
				JOIN articles ma ON ma.id = m.article_id
				WHERE m.cluster_id = sc.id
				  AND ma.id IN (SELECT rowid FROM articles_fts WHERE articles_fts MATCH `+builder.arg(fts)+`)
			)`)
		} else {
			conditions = append(conditions, "1 = 0")
		}
	}

	sql := `SELECT sc.id, sc.headline, COALESCE(sc.overview_html, ''), sc.last_published_at,
	COALESCE(cf.value, 0), sc.independent_source_count
FROM story_clusters sc
LEFT JOIN feedback cf ON cf.target_type = 'cluster' AND cf.target_id = sc.id
WHERE ` + strings.Join(conditions, "\n  AND ") +
		"\nORDER BY sc.last_published_at DESC, sc.id ASC" +
		"\nLIMIT " + builder.arg(streamCandidateLimit(offset, limit))

	rows, err := s.db.Query(ctx, sql, builder.args...)
	if err != nil {
		return nil, fmt.Errorf("query stream clusters: %w", err)
	}
	defer rows.Close()

	clusters := make([]clusterRow, 0)
	clusterIDs := make([]int64, 0)
	for rows.Next() {
		var cluster clusterRow
		var feedback int
		if err := rows.Scan(&cluster.id, &cluster.headline, &cluster.overviewHTML, db.ScanTime(&cluster.lastPublished), &feedback, &cluster.independentSources); err != nil {
			return nil, fmt.Errorf("scan stream cluster: %w", err)
		}
		cluster.feedbackValue = int16(feedback)
		clusters = append(clusters, cluster)
		clusterIDs = append(clusterIDs, cluster.id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate stream clusters: %w", err)
	}

	members, err := s.loadClusterMembers(ctx, clusterIDs)
	if err != nil {
		return nil, err
	}
	entries := make([]streamEntry, 0, len(clusters))
	for _, cluster := range clusters {
		entries = append(entries, streamEntry{
			item:        buildClusterStreamItem(cluster, members[cluster.id]),
			publishedAt: cluster.lastPublished,
		})
	}
	return entries, nil
}

// clusterMember is a lightweight member article plus the text richness used
// to order members within their cluster.
type clusterMember struct {
	article  model.Article
	richness int
}

func (s *StreamService) loadClusterMembers(ctx context.Context, clusterIDs []int64) (map[int64][]clusterMember, error) {
	members := make(map[int64][]clusterMember, len(clusterIDs))
	if len(clusterIDs) == 0 {
		return members, nil
	}

	rows, err := s.db.Query(ctx, `SELECT sca.cluster_id, `+streamArticleColumns+`,
	COALESCE(length(NULLIF(a.extracted_text, '')), length(a.content_text), 0),
	sca.source_group_id, COALESCE(sca.source_group_reason, '')
FROM story_cluster_articles sca
JOIN articles a ON a.id = sca.article_id
JOIN feeds f ON f.id = a.feed_id
LEFT JOIN article_scores s ON s.article_id = a.id
LEFT JOIN feedback fb ON fb.target_type = 'article' AND fb.target_id = a.id
WHERE sca.cluster_id IN (SELECT value FROM json_each(?))`, db.JSONInt64s(clusterIDs))
	if err != nil {
		return nil, fmt.Errorf("query cluster members: %w", err)
	}
	defer rows.Close()

	articleIDs := make([]int64, 0)
	for rows.Next() {
		var clusterID int64
		var scan streamArticleScan
		var richness int
		var sourceGroupID *int64
		var sourceGroupReason string
		dests := append([]any{&clusterID}, scan.dests()...)
		dests = append(dests, &richness, &sourceGroupID, &sourceGroupReason)
		if err := rows.Scan(dests...); err != nil {
			return nil, fmt.Errorf("scan cluster member: %w", err)
		}
		member := clusterMember{article: scan.articleValue(), richness: richness}
		member.article.SourceGroupID = sourceGroupID
		member.article.SourceGroupReason = sourceGroupReason
		members[clusterID] = append(members[clusterID], member)
		articleIDs = append(articleIDs, member.article.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cluster members: %w", err)
	}

	topics, err := s.loadArticleTopics(ctx, articleIDs)
	if err != nil {
		return nil, err
	}
	for clusterID, clusterMembers := range members {
		for i := range clusterMembers {
			clusterMembers[i].article.Topics = topics[clusterMembers[i].article.ID]
		}
		members[clusterID] = clusterMembers
	}
	return members, nil
}

func buildClusterStreamItem(cluster clusterRow, members []clusterMember) model.StreamItem {
	item := model.StreamItem{
		Kind:          "cluster",
		ID:            cluster.id,
		Headline:      cluster.headline,
		OverviewHTML:  cluster.overviewHTML,
		PublishedAt:   cluster.lastPublished,
		ArticleCount:  len(members),
		FeedbackValue: cluster.feedbackValue,
	}

	feedIDs := make(map[int64]struct{}, len(members))
	topicByID := make(map[int64]model.TopicBadge)
	var affinitySum float64
	allRead := len(members) > 0
	anySaved := false
	anyDimmed := false
	for _, member := range members {
		feedIDs[member.article.FeedID] = struct{}{}
		affinitySum += float64(member.article.AffinityScore)
		if !member.article.IsRead {
			allRead = false
		}
		if member.article.IsSaved {
			anySaved = true
		}
		if member.article.IsDimmed {
			anyDimmed = true
		}
		for _, badge := range member.article.Topics {
			existing, ok := topicByID[badge.ID]
			if !ok || badge.Confidence > existing.Confidence {
				topicByID[badge.ID] = badge
			}
		}
	}

	item.DistinctFeedCount = len(feedIDs)
	item.IndependentSourceCount = cluster.independentSources
	item.IsRead = allRead
	item.IsSaved = anySaved
	item.IsDimmed = cluster.feedbackValue == -1 || anyDimmed
	if cluster.feedbackValue != 0 {
		item.AffinityScore = float32(cluster.feedbackValue)
	} else if len(members) > 0 {
		item.AffinityScore = float32(affinitySum / float64(len(members)))
	}
	item.Topics = sortedTopicBadges(topicByID)
	sortClusterMembers(members)
	item.Articles = make([]model.Article, len(members))
	for i := range members {
		item.Articles[i] = members[i].article
	}
	return item
}

func sortedTopicBadges(topicByID map[int64]model.TopicBadge) []model.TopicBadge {
	if len(topicByID) == 0 {
		return nil
	}
	badges := make([]model.TopicBadge, 0, len(topicByID))
	for _, badge := range topicByID {
		badges = append(badges, badge)
	}
	sort.Slice(badges, func(i, j int) bool {
		if badges[i].Confidence != badges[j].Confidence {
			return badges[i].Confidence > badges[j].Confidence
		}
		if badges[i].Name != badges[j].Name {
			return badges[i].Name < badges[j].Name
		}
		return badges[i].ID < badges[j].ID
	})
	return badges
}

// sortClusterMembers orders members by richness DESC, published_at DESC, id
// ASC.
func sortClusterMembers(members []clusterMember) {
	sort.Slice(members, func(i, j int) bool {
		if members[i].richness != members[j].richness {
			return members[i].richness > members[j].richness
		}
		if !members[i].article.PublishedAt.Equal(members[j].article.PublishedAt) {
			return members[i].article.PublishedAt.After(members[j].article.PublishedAt)
		}
		return members[i].article.ID < members[j].article.ID
	})
}

func (s *StreamService) loadArticleTopics(ctx context.Context, articleIDs []int64) (map[int64][]model.TopicBadge, error) {
	topics := make(map[int64][]model.TopicBadge, len(articleIDs))
	if len(articleIDs) == 0 {
		return topics, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT at.article_id, t.id, t.slug, t.name, at.confidence
		FROM article_topics at
		JOIN topics t ON t.id = at.topic_id
		WHERE at.article_id IN (SELECT value FROM json_each(?))
		ORDER BY at.article_id, at.confidence DESC, t.name ASC, t.id ASC`, db.JSONInt64s(articleIDs))
	if err != nil {
		return nil, fmt.Errorf("query article topics: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var articleID int64
		var badge model.TopicBadge
		if err := rows.Scan(&articleID, &badge.ID, &badge.Slug, &badge.Name, &badge.Confidence); err != nil {
			return nil, fmt.Errorf("scan article topic: %w", err)
		}
		topics[articleID] = append(topics[articleID], badge)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate article topics: %w", err)
	}
	return topics, nil
}

// loadSourceGroups fills in the source group of every article that belongs to
// a story cluster.
func (s *StreamService) loadSourceGroups(ctx context.Context, articles []model.Article) error {
	if len(articles) == 0 {
		return nil
	}
	ids := make([]int64, len(articles))
	index := make(map[int64]int, len(articles))
	for i := range articles {
		ids[i] = articles[i].ID
		index[articles[i].ID] = i
	}
	rows, err := s.db.Query(ctx, `
		SELECT article_id, source_group_id, COALESCE(source_group_reason, '')
		FROM story_cluster_articles
		WHERE article_id IN (SELECT value FROM json_each(?)) AND source_group_id IS NOT NULL`,
		db.JSONInt64s(ids))
	if err != nil {
		return fmt.Errorf("query source groups: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var articleID, groupID int64
		var reason string
		if err := rows.Scan(&articleID, &groupID, &reason); err != nil {
			return fmt.Errorf("scan source group: %w", err)
		}
		article := &articles[index[articleID]]
		article.SourceGroupID = &groupID
		article.SourceGroupReason = reason
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source groups: %w", err)
	}
	return nil
}

// GetArticle returns one article with its feed title, topic badges, and
// derived scoring state.
func (s *StreamService) GetArticle(ctx context.Context, id int64) (*model.Article, error) {
	row := s.db.QueryRow(ctx, articleSelectSQL+"\nWHERE a.id = ?", id)
	article, err := scanArticle(row)
	if errors.Is(err, db.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get article %d: %w", id, err)
	}

	topics, err := s.loadArticleTopics(ctx, []int64{article.ID})
	if err != nil {
		return nil, err
	}
	article.Topics = topics[article.ID]
	single := []model.Article{article}
	if err := s.loadSourceGroups(ctx, single); err != nil {
		return nil, err
	}
	article = single[0]
	article.ImageURL = leadImageURL(article.URL, article.ContentHTML, article.ExtractedHTML)
	if article.ImageURL == "" {
		article.ImageURL = sourceMetaImageURL(article.SourceMeta)
	}
	return &article, nil
}
