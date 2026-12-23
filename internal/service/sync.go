package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

const (
	syncDefaultArticleLimit = 400
	syncMaxArticleLimit     = 600
	syncWindowDays          = 14
	syncMaxClusters         = 250
	syncCursorLookback      = 5 * time.Second
)

// GetSync builds either a full local-first reading snapshot (when since is nil)
// or an incremental delta containing only clusters and articles created or
// modified since *since.
func (s *StreamService) GetSync(ctx context.Context, since *time.Time, limit int) (*model.SyncSnapshot, error) {
	if limit < 1 {
		limit = syncDefaultArticleLimit
	} else if limit > syncMaxArticleLimit {
		limit = syncMaxArticleLimit
	}

	// Capture server time BEFORE querying so any concurrent write happening
	// while the snapshot runs has updated_at >= serverTime and will be picked
	// up cleanly on the next delta sync.
	serverTime := time.Now().UTC()

	sidebar, err := s.GetSidebar(ctx)
	if err != nil {
		return nil, fmt.Errorf("sync sidebar: %w", err)
	}

	activeClusterIDs, err := s.loadSyncActiveClusterIDs(ctx)
	if err != nil {
		return nil, err
	}

	var targetClusterIDs []int64
	var effectiveSince time.Time
	if since == nil {
		targetClusterIDs = activeClusterIDs
	} else {
		// Look back 5s so concurrent transactions that started before serverTime
		// (reading an earlier clock value) and committed after cannot be missed.
		effectiveSince = since.UTC().Add(-syncCursorLookback)
		targetClusterIDs, err = s.loadSyncChangedClusterIDs(ctx, effectiveSince, activeClusterIDs)
		if err != nil {
			return nil, err
		}
	}

	clusters, clusterMemberIDs, err := s.loadSyncClusters(ctx, targetClusterIDs)
	if err != nil {
		return nil, err
	}

	var articleIDs []int64
	if since == nil {
		articleIDs, err = s.loadFullSyncArticleIDs(ctx, limit, clusterMemberIDs)
	} else {
		articleIDs, err = s.loadDeltaSyncArticleIDs(ctx, effectiveSince, limit, clusterMemberIDs)
	}
	if err != nil {
		return nil, err
	}

	articles, err := s.loadFullArticlesByIDs(ctx, articleIDs)
	if err != nil {
		return nil, err
	}

	// Full sync always carries the latest edition. A delta only carries it when
	// the edition was created at or after the delta cursor (with the same
	// five-second lookback), so unchanged deltas stay small.
	var latestEdition *model.Edition
	if s.editions != nil {
		var editionSince *time.Time
		if since != nil {
			editionSince = &effectiveSince
		}
		latestEdition, err = s.editions.GetLatestEditionIfNewer(ctx, editionSince)
		if err != nil {
			return nil, fmt.Errorf("sync latest edition: %w", err)
		}
	}

	// Populate cluster lead images from loaded member articles without issuing
	// extra queries.
	articleByID := make(map[int64]model.Article, len(articles))
	for _, a := range articles {
		articleByID[a.ID] = a
	}
	for i := range clusters {
		for _, memberID := range clusters[i].ArticleIDs {
			if member, ok := articleByID[memberID]; ok && member.ImageURL != "" {
				clusters[i].ImageURL = member.ImageURL
				break
			}
		}
	}

	return &model.SyncSnapshot{
		ServerTime:       serverTime,
		Full:             since == nil,
		Sidebar:          sidebar,
		LatestEdition:    latestEdition,
		Clusters:         clusters,
		ActiveClusterIDs: activeClusterIDs,
		Articles:         articles,
	}, nil
}

// loadSyncActiveClusterIDs returns the active cluster IDs within the sync
// window (last 14 days OR any cluster with unread/saved members).
func (s *StreamService) loadSyncActiveClusterIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.Query(ctx, `
		SELECT sc.id
		FROM story_clusters sc
		WHERE sc.last_published_at >= ?
		   OR EXISTS (
				SELECT 1
				FROM story_cluster_articles sca
				JOIN articles a ON a.id = sca.article_id
				WHERE sca.cluster_id = sc.id AND (NOT a.is_read OR a.is_saved)
		   )
		ORDER BY sc.last_published_at DESC, sc.id DESC
		LIMIT ?`,
		db.FormatTime(time.Now().UTC().Add(-time.Duration(syncWindowDays)*24*time.Hour)),
		syncMaxClusters)
	if err != nil {
		return nil, fmt.Errorf("sync active clusters: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan active cluster id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// loadSyncChangedClusterIDs filters activeIDs down to clusters whose own row,
// feedback, direct or member social attachments, or member article state/topics
// changed at or after since. Social attachment detection keys off
// spa.created_at; re-keying an existing post's author_id is not expected.
func (s *StreamService) loadSyncChangedClusterIDs(ctx context.Context, since time.Time, activeIDs []int64) ([]int64, error) {
	if len(activeIDs) == 0 {
		return []int64{}, nil
	}
	sinceText := db.FormatTime(since)
	rows, err := s.db.Query(ctx, `
		SELECT sc.id
		FROM story_clusters sc
		LEFT JOIN feedback fb ON fb.target_type = 'cluster' AND fb.target_id = sc.id
		WHERE sc.id IN (SELECT value FROM json_each(?))
		  AND (
				sc.updated_at >= ?
				OR COALESCE(fb.updated_at >= ?, false)
				OR EXISTS (
					SELECT 1
					FROM social_post_attachments spa
					WHERE spa.cluster_id = sc.id
					  AND spa.created_at >= ?
				)
				OR EXISTS (
					SELECT 1
					FROM story_cluster_articles sca
					JOIN articles a ON a.id = sca.article_id
					LEFT JOIN article_scores s ON s.article_id = a.id
					LEFT JOIN feedback afb ON afb.target_type = 'article' AND afb.target_id = a.id
					WHERE sca.cluster_id = sc.id
					  AND (
							sca.added_at >= ?
							OR a.state_updated_at >= ?
							OR a.fetched_at >= ?
							OR COALESCE(s.updated_at >= ?, false)
							OR COALESCE(afb.updated_at >= ?, false)
							OR EXISTS (
								SELECT 1 FROM article_topics at
								WHERE at.article_id = a.id AND at.assigned_at >= ?
							)
							OR EXISTS (
								SELECT 1 FROM social_post_attachments spa
								WHERE spa.article_id = a.id AND spa.created_at >= ?
							)
					  )
				)
		  )
		ORDER BY sc.last_published_at DESC, sc.id DESC`,
		db.JSONInt64s(activeIDs),
		sinceText, sinceText, sinceText, sinceText, sinceText, sinceText, sinceText, sinceText, sinceText, sinceText)
	if err != nil {
		return nil, fmt.Errorf("sync changed clusters: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan changed cluster id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *StreamService) loadSyncClusters(ctx context.Context, clusterIDs []int64) ([]model.SyncCluster, []int64, error) {
	if len(clusterIDs) == 0 {
		return []model.SyncCluster{}, nil, nil
	}

	type rawCluster struct {
		id              int64
		headline        string
		overviewHTML    string
		lastPublishedAt time.Time
		updatedAt       time.Time
		feedbackValue   int16
		independent     *int
	}

	rows, err := s.db.Query(ctx, `
		SELECT sc.id, sc.headline, COALESCE(sc.overview_html, ''),
		       sc.last_published_at, sc.updated_at, COALESCE(fb.value, 0),
		       sc.independent_source_count
		FROM story_clusters sc
		LEFT JOIN feedback fb ON fb.target_type = 'cluster' AND fb.target_id = sc.id
		WHERE sc.id IN (SELECT value FROM json_each(?))
		ORDER BY sc.last_published_at DESC, sc.id DESC`, db.JSONInt64s(clusterIDs))
	if err != nil {
		return nil, nil, fmt.Errorf("load sync clusters: %w", err)
	}
	defer rows.Close()

	ordered := make([]rawCluster, 0, len(clusterIDs))
	for rows.Next() {
		var rc rawCluster
		var fb int
		if err := rows.Scan(&rc.id, &rc.headline, &rc.overviewHTML,
			db.ScanTime(&rc.lastPublishedAt), db.ScanTime(&rc.updatedAt), &fb, &rc.independent); err != nil {
			return nil, nil, fmt.Errorf("scan sync cluster: %w", err)
		}
		rc.feedbackValue = int16(fb)
		ordered = append(ordered, rc)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate sync clusters: %w", err)
	}
	if len(ordered) == 0 {
		return []model.SyncCluster{}, nil, nil
	}

	// Load lightweight member metadata for every requested cluster to compute
	// cluster read/saved/dimmed/affinity/topics and member ordering.
	mRows, err := s.db.Query(ctx, `
		SELECT sca.cluster_id, a.id, a.feed_id, a.published_at,
		       a.is_read, a.is_saved,
		       COALESCE(fb.value, s.affinity_score, 0),
		       COALESCE(s.is_dimmed, false) OR COALESCE(fb.value = -1, false),
		       MAX(length(COALESCE(a.content_text, '')), length(COALESCE(a.extracted_text, '')))
		FROM story_cluster_articles sca
		JOIN articles a ON a.id = sca.article_id
		LEFT JOIN article_scores s ON s.article_id = a.id
		LEFT JOIN feedback fb ON fb.target_type = 'article' AND fb.target_id = a.id
		WHERE sca.cluster_id IN (SELECT value FROM json_each(?))
		ORDER BY sca.cluster_id, a.published_at DESC, a.id ASC`, db.JSONInt64s(clusterIDs))
	if err != nil {
		return nil, nil, fmt.Errorf("load sync cluster members: %w", err)
	}
	defer mRows.Close()

	membersByCluster := make(map[int64][]clusterMember, len(ordered))
	memberIDSet := make(map[int64]struct{})
	memberIDs := make([]int64, 0)
	for mRows.Next() {
		var (
			clusterID int64
			m         clusterMember
			affinity  float64
		)
		if err := mRows.Scan(
			&clusterID, &m.article.ID, &m.article.FeedID, db.ScanTime(&m.article.PublishedAt),
			&m.article.IsRead, &m.article.IsSaved, &affinity, &m.article.IsDimmed, &m.richness,
		); err != nil {
			return nil, nil, fmt.Errorf("scan sync cluster member: %w", err)
		}
		m.article.AffinityScore = float32(affinity)
		membersByCluster[clusterID] = append(membersByCluster[clusterID], m)
		if _, seen := memberIDSet[m.article.ID]; !seen {
			memberIDSet[m.article.ID] = struct{}{}
			memberIDs = append(memberIDs, m.article.ID)
		}
	}
	if err := mRows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate sync cluster members: %w", err)
	}

	topicsByArticle, err := s.loadArticleTopics(ctx, memberIDs)
	if err != nil {
		return nil, nil, err
	}
	followedByCluster, err := s.loadSyncClusterFollowedSharerCounts(ctx, clusterIDs)
	if err != nil {
		return nil, nil, err
	}

	result := make([]model.SyncCluster, 0, len(ordered))
	for _, rc := range ordered {
		members := membersByCluster[rc.id]
		if len(members) == 0 {
			continue
		}
		feedIDs := make(map[int64]struct{}, len(members))
		topicByID := make(map[int64]model.TopicBadge)
		allRead := true
		anySaved := false
		anyDimmed := false
		var affinitySum float64
		for i := range members {
			members[i].article.Topics = topicsByArticle[members[i].article.ID]
			feedIDs[members[i].article.FeedID] = struct{}{}
			affinitySum += float64(members[i].article.AffinityScore)
			if !members[i].article.IsRead {
				allRead = false
			}
			if members[i].article.IsSaved {
				anySaved = true
			}
			if members[i].article.IsDimmed {
				anyDimmed = true
			}
			for _, badge := range members[i].article.Topics {
				existing, ok := topicByID[badge.ID]
				if !ok || badge.Confidence > existing.Confidence {
					topicByID[badge.ID] = badge
				}
			}
		}
		sortClusterMembers(members)
		articleIDs := make([]int64, len(members))
		for i := range members {
			articleIDs[i] = members[i].article.ID
		}
		affinity := float32(affinitySum / float64(len(members)))
		if rc.feedbackValue != 0 {
			affinity = float32(rc.feedbackValue)
		}
		result = append(result, model.SyncCluster{
			ID:                     rc.id,
			Headline:               rc.headline,
			OverviewHTML:           rc.overviewHTML,
			PublishedAt:            rc.lastPublishedAt,
			UpdatedAt:              rc.updatedAt,
			IsRead:                 allRead,
			IsSaved:                anySaved,
			IsDimmed:               rc.feedbackValue == -1 || anyDimmed,
			AffinityScore:          affinity,
			FeedbackValue:          rc.feedbackValue,
			DistinctFeedCount:      len(feedIDs),
			IndependentSourceCount: rc.independent,
			ArticleCount:           len(members),
			FollowedSharerCount:    followedByCluster[rc.id],
			Topics:                 sortedTopicBadges(topicByID),
			ArticleIDs:             articleIDs,
		})
	}
	return result, memberIDs, nil
}

func (s *StreamService) loadFullSyncArticleIDs(ctx context.Context, limit int, clusterMemberIDs []int64) ([]int64, error) {
	// Include: all saved articles + all cluster members + top N newest articles
	// in the 14-day window (unread prioritized first so the local corpus covers
	// every active story).
	rows, err := s.db.Query(ctx, `
		WITH saved_ids AS (
			SELECT id FROM articles WHERE is_saved = true
		),
		recent_ids AS (
			SELECT id
			FROM articles
			WHERE published_at >= ?
			  AND feed_id NOT IN (SELECT id FROM feeds WHERE kind = 'manual')
			ORDER BY is_read ASC, published_at DESC, id DESC
			LIMIT ?
		)
		SELECT DISTINCT id FROM (
			SELECT id FROM saved_ids
			UNION ALL
			SELECT id FROM recent_ids
			UNION ALL
			SELECT value AS id FROM json_each(?)
		) combined`,
		db.FormatTime(time.Now().UTC().Add(-time.Duration(syncWindowDays)*24*time.Hour)),
		limit, db.JSONInt64s(clusterMemberIDs))
	if err != nil {
		return nil, fmt.Errorf("sync full article ids: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan full sync article id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *StreamService) loadDeltaSyncArticleIDs(ctx context.Context, since time.Time, limit int, changedClusterMemberIDs []int64) ([]int64, error) {
	sinceText := db.FormatTime(since)
	rows, err := s.db.Query(ctx, `
		WITH changed_ids AS (
			SELECT a.id
			FROM articles a
			LEFT JOIN article_scores s ON s.article_id = a.id
			LEFT JOIN feedback fb ON fb.target_type = 'article' AND fb.target_id = a.id
			WHERE a.state_updated_at >= ?
			   OR a.fetched_at >= ?
			   OR COALESCE(s.updated_at >= ?, false)
			   OR COALESCE(fb.updated_at >= ?, false)
			   OR EXISTS (
					SELECT 1 FROM article_topics at
					WHERE at.article_id = a.id AND at.assigned_at >= ?
			   )
			   OR EXISTS (
					SELECT 1
					FROM social_post_attachments spa
					WHERE spa.article_id = a.id
					  AND spa.created_at >= ?
			   )
			ORDER BY a.published_at DESC, a.id DESC
			LIMIT ?
		)
		SELECT DISTINCT id FROM (
			SELECT id FROM changed_ids
			UNION ALL
			SELECT value AS id FROM json_each(?)
		) combined`,
		sinceText, sinceText, sinceText, sinceText, sinceText, sinceText,
		limit, db.JSONInt64s(changedClusterMemberIDs))
	if err != nil {
		return nil, fmt.Errorf("sync delta article ids: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan delta sync article id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *StreamService) loadFullArticlesByIDs(ctx context.Context, ids []int64) ([]model.Article, error) {
	if len(ids) == 0 {
		return []model.Article{}, nil
	}
	rows, err := s.db.Query(ctx,
		articleSelectSQL+"\nWHERE a.id IN (SELECT value FROM json_each(?))\nORDER BY a.published_at DESC, a.id DESC",
		db.JSONInt64s(ids))
	if err != nil {
		return nil, fmt.Errorf("load sync articles: %w", err)
	}
	defer rows.Close()

	articles := make([]model.Article, 0, len(ids))
	for rows.Next() {
		article, err := scanArticle(rows)
		if err != nil {
			return nil, fmt.Errorf("scan sync article: %w", err)
		}
		populateSyncArticleDisplay(&article)
		articles = append(articles, article)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync articles: %w", err)
	}

	loadedIDs := make([]int64, len(articles))
	for i := range articles {
		loadedIDs[i] = articles[i].ID
	}
	topicsByArticle, err := s.loadArticleTopics(ctx, loadedIDs)
	if err != nil {
		return nil, err
	}
	platformsByArticle, err := s.loadArticleSocialLinkPlatforms(ctx, loadedIDs)
	if err != nil {
		return nil, err
	}
	followedByArticle, err := s.loadSyncArticleFollowedSharerCounts(ctx, loadedIDs)
	if err != nil {
		return nil, err
	}
	for i := range articles {
		articles[i].Topics = topicsByArticle[articles[i].ID]
		articles[i].FollowedSharerCount = followedByArticle[articles[i].ID]
		if articles[i].FeedKind != "manual" {
			articles[i].SocialLinkPlatforms = platformsByArticle[articles[i].ID]
		}
	}

	if err := s.loadSourceGroups(ctx, articles); err != nil {
		return nil, err
	}

	sort.Slice(articles, func(i, j int) bool {
		if !articles[i].PublishedAt.Equal(articles[j].PublishedAt) {
			return articles[i].PublishedAt.After(articles[j].PublishedAt)
		}
		return articles[i].ID > articles[j].ID
	})
	return articles, nil
}

func (s *StreamService) loadSyncClusterFollowedSharerCounts(ctx context.Context, clusterIDs []int64) (map[int64]int, error) {
	counts := make(map[int64]int, len(clusterIDs))
	if len(clusterIDs) == 0 {
		return counts, nil
	}
	cJSON := db.JSONInt64s(clusterIDs)
	rows, err := s.db.Query(ctx, `
		SELECT COALESCE(spa.cluster_id, sca.cluster_id), COUNT(DISTINCT sp.author_id)
		FROM social_post_attachments spa
		JOIN social_posts sp ON sp.id = spa.social_post_id
		JOIN social_accounts sa ON sa.id = sp.author_id
		LEFT JOIN story_cluster_articles sca ON sca.article_id = spa.article_id
		WHERE sa.is_followed = 1 AND sa.muted = 0
		  AND (spa.cluster_id IN (SELECT value FROM json_each(?)) OR sca.cluster_id IN (SELECT value FROM json_each(?)))
		GROUP BY 1`, cJSON, cJSON)
	if err != nil {
		return nil, fmt.Errorf("query sync cluster followed sharer counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var clusterID int64
		var count int
		if err := rows.Scan(&clusterID, &count); err != nil {
			return nil, fmt.Errorf("scan sync cluster followed sharer count: %w", err)
		}
		counts[clusterID] = count
	}
	return counts, rows.Err()
}

func (s *StreamService) loadSyncArticleFollowedSharerCounts(ctx context.Context, articleIDs []int64) (map[int64]int, error) {
	counts := make(map[int64]int, len(articleIDs))
	if len(articleIDs) == 0 {
		return counts, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT spa.article_id, COUNT(DISTINCT sp.author_id)
		FROM social_post_attachments spa
		JOIN social_posts sp ON sp.id = spa.social_post_id
		JOIN social_accounts sa ON sa.id = sp.author_id
		WHERE sa.is_followed = 1 AND sa.muted = 0
		  AND spa.article_id IN (SELECT value FROM json_each(?))
		GROUP BY 1`, db.JSONInt64s(articleIDs))
	if err != nil {
		return nil, fmt.Errorf("query sync article followed sharer counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var articleID int64
		var count int
		if err := rows.Scan(&articleID, &count); err != nil {
			return nil, fmt.Errorf("scan sync article followed sharer count: %w", err)
		}
		counts[articleID] = count
	}
	return counts, rows.Err()
}

func (s *StreamService) loadArticleSocialLinkPlatforms(ctx context.Context, articleIDs []int64) (map[int64][]string, error) {
	platforms := make(map[int64][]string, len(articleIDs))
	if len(articleIDs) == 0 {
		return platforms, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT spa.article_id, lower(trim(sp.platform)) AS plat
		FROM social_post_attachments spa
		JOIN social_posts sp ON sp.id = spa.social_post_id
		JOIN social_accounts sa ON sa.id = sp.author_id
		WHERE spa.article_id IN (SELECT value FROM json_each(?))
		  AND spa.match_kind IN ('link', 'quote_link')
		  AND sp.ingest_origin != 'backlink'
		  AND sa.muted = 0
		  AND trim(sp.platform) != ''
		ORDER BY spa.article_id, plat ASC`, db.JSONInt64s(articleIDs))
	if err != nil {
		return nil, fmt.Errorf("query article social link platforms: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var articleID int64
		var plat string
		if err := rows.Scan(&articleID, &plat); err != nil {
			return nil, fmt.Errorf("scan article social link platform: %w", err)
		}
		platforms[articleID] = append(platforms[articleID], plat)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate article social link platforms: %w", err)
	}
	return platforms, nil
}

// populateSyncArticleDisplay mirrors streamArticleColumns so local offline
// rendering displays identical snippets, linkblog previews, and thumbnails.
func populateSyncArticleDisplay(article *model.Article) {
	trimmedContent := strings.TrimSpace(article.ContentText)
	trimmedExtracted := strings.TrimSpace(article.ExtractedText)
	source := trimmedContent
	if source == "" {
		source = trimmedExtracted
	}
	if utf8.RuneCountInString(source) > 360 {
		source = string([]rune(source)[:360])
	}
	article.Snippet = source

	if len(trimmedContent) <= 500 && len(article.ContentHTML) <= 4096 {
		article.PreviewHTML = article.ContentHTML
	}
	article.ImageURL = leadImageURL(article.URL, article.ContentHTML, article.ExtractedHTML)
	if article.ImageURL == "" {
		article.ImageURL = sourceMetaImageURL(article.SourceMeta)
	}
}
