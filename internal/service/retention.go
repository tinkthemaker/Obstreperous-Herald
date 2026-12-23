package service

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/jobs"
)

const (
	retentionBatchSize  = 1000
	retentionDay        = 24 * time.Hour
	coverageCacheMaxAge = 24 * time.Hour
)

// RetentionService deletes old articles, social posts, and stale derived rows
// according to the configured retention windows.
type RetentionService struct {
	db           *db.DB
	sourceGroups SourceRegrouper
}

// SourceRegrouper recounts a story cluster's independent sources.
type SourceRegrouper interface {
	RecomputeCluster(ctx context.Context, clusterID int64) error
}

// NewRetentionService returns a RetentionService backed by d.
func NewRetentionService(d *db.DB) *RetentionService {
	return &RetentionService{db: d}
}

// WithSourceGroups makes pruning recount the independent sources of every
// story that lost an article. Without it those counts are cleared.
func (s *RetentionService) WithSourceGroups(groups SourceRegrouper) *RetentionService {
	s.sourceGroups = groups
	return s
}

// PruneOptions controls one retention pass. Zero or negative day limits skip
// the matching cleanup; negative limits are rejected as invalid input.
type PruneOptions struct {
	ArticleDays         int
	UnreadArticleDays   int
	SocialDays          int
	Vacuum              bool
	VacuumOnlyIfDeleted bool
	DryRun              bool
	Now                 time.Time
}

// PruneResult reports what one retention pass deleted or would delete.
type PruneResult struct {
	DryRun                   bool `json:"dry_run"`
	ArticlesDeleted          int  `json:"articles_deleted"`
	ReadArticlesDeleted      int  `json:"read_articles_deleted"`
	UnreadArticlesDeleted    int  `json:"unread_articles_deleted"`
	ArticleEmbeddingsDeleted int  `json:"article_embeddings_deleted"`
	ClustersDeleted          int  `json:"clusters_deleted"`
	ClustersUpdated          int  `json:"clusters_updated"`
	SocialPostsDeleted       int  `json:"social_posts_deleted"`
	SocialEmbeddingsDeleted  int  `json:"social_embeddings_deleted"`
	SocialAccountsDeleted    int  `json:"social_accounts_deleted"`
	BacklinkCacheDeleted     int  `json:"backlink_cache_deleted"`
	CoverageCacheDeleted     int  `json:"coverage_cache_deleted"`
	FeedbackDeleted          int  `json:"feedback_deleted"`
	JobsDeleted              int  `json:"jobs_deleted"`
	Vacuumed                 bool `json:"vacuumed"`
}

// Prune runs one retention pass. It never deletes saved articles or articles
// from manual feeds, and DryRun computes the same counts without writing.
func (s *RetentionService) Prune(ctx context.Context, opts PruneOptions) (PruneResult, error) {
	if opts.ArticleDays < 0 || opts.UnreadArticleDays < 0 || opts.SocialDays < 0 {
		return PruneResult{}, fmt.Errorf("%w: retention days must not be negative", ErrInvalidInput)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if opts.DryRun {
		return s.pruneDryRun(ctx, opts, now)
	}

	var res PruneResult
	if opts.ArticleDays > 0 || opts.UnreadArticleDays > 0 {
		if err := s.pruneArticles(ctx, opts, now, &res); err != nil {
			return res, err
		}
	}
	if err := s.pruneOrphanClusters(ctx, &res); err != nil {
		return res, err
	}
	if opts.SocialDays > 0 {
		if err := s.pruneSocial(ctx, opts, now, &res); err != nil {
			return res, err
		}
	}
	if err := s.pruneAncillary(ctx, now, &res); err != nil {
		return res, err
	}
	if res.ArticleEmbeddingsDeleted > 0 {
		if err := s.db.Vectors().ReloadLoaded(ctx); err != nil {
			return res, fmt.Errorf("reload vector index after retention: %w", err)
		}
	}
	if err := s.reclaimSpace(ctx, opts, &res); err != nil {
		return res, err
	}
	return res, nil
}

func (s *RetentionService) articleCriteria(opts PruneOptions, now time.Time) (string, []any) {
	var clauses []string
	var args []any
	if opts.ArticleDays > 0 {
		clauses = append(clauses, "(is_read = 1 AND published_at < ?)")
		args = append(args, db.FormatTime(now.Add(-time.Duration(opts.ArticleDays)*retentionDay)))
	}
	if opts.UnreadArticleDays > 0 {
		clauses = append(clauses, "(is_read = 0 AND published_at < ?)")
		args = append(args, db.FormatTime(now.Add(-time.Duration(opts.UnreadArticleDays)*retentionDay)))
	}
	criteria := `is_saved = 0
		AND feed_id NOT IN (SELECT id FROM feeds WHERE kind = 'manual')
		AND (` + strings.Join(clauses, " OR ") + `)`
	return criteria, args
}

func (s *RetentionService) pruneArticles(ctx context.Context, opts PruneOptions, now time.Time, res *PruneResult) error {
	criteria, criteriaArgs := s.articleCriteria(opts, now)
	updatedClusters := make(map[int64]struct{})
	defer func() {
		res.ClustersUpdated = len(updatedClusters)
		s.regroupSources(ctx, updatedClusters)
	}()
	for {
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin retention article batch: %w", err)
		}
		rows, err := tx.Query(ctx,
			`SELECT id, is_read FROM articles WHERE `+criteria+` ORDER BY id LIMIT ?`,
			append(append([]any{}, criteriaArgs...), retentionBatchSize)...)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("select retention article batch: %w", err)
		}
		var ids []int64
		for rows.Next() {
			var id int64
			var isRead bool
			if err := rows.Scan(&id, &isRead); err != nil {
				rows.Close()
				_ = tx.Rollback()
				return fmt.Errorf("scan retention article batch: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			_ = tx.Rollback()
			return fmt.Errorf("iterate retention article batch: %w", err)
		}
		rows.Close()
		if len(ids) == 0 {
			_ = tx.Rollback()
			return nil
		}

		idsJSON := db.JSONInt64s(ids)

		clusterIDs, err := queryInt64s(ctx, tx,
			`SELECT DISTINCT cluster_id FROM story_cluster_articles WHERE article_id IN (SELECT value FROM json_each(?))`,
			idsJSON)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("find affected clusters: %w", err)
		}

		// Delete embeddings explicitly so article_embeddings_stats_ad always
		// fires. ON DELETE CASCADE is not enough because recursive_triggers is
		// off by default in SQLite.
		embResult, err := tx.Exec(ctx,
			`DELETE FROM article_embeddings WHERE article_id IN (SELECT value FROM json_each(?))`, idsJSON)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("delete article embeddings: %w", err)
		}
		embDeleted, err := embResult.RowsAffected()
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("count deleted article embeddings: %w", err)
		}
		res.ArticleEmbeddingsDeleted += int(embDeleted)

		deletedRows, err := tx.WriteQuery(ctx, `
			DELETE FROM articles
			WHERE id IN (SELECT value FROM json_each(?))
			  AND is_saved = 0
			  AND feed_id NOT IN (SELECT id FROM feeds WHERE kind = 'manual')
			RETURNING id, is_read`, idsJSON)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("delete retention article batch: %w", err)
		}
		for deletedRows.Next() {
			var id int64
			var isRead bool
			if err := deletedRows.Scan(&id, &isRead); err != nil {
				deletedRows.Close()
				_ = tx.Rollback()
				return fmt.Errorf("scan deleted article: %w", err)
			}
			res.ArticlesDeleted++
			if isRead {
				res.ReadArticlesDeleted++
			} else {
				res.UnreadArticlesDeleted++
			}
		}
		if err := deletedRows.Err(); err != nil {
			deletedRows.Close()
			_ = tx.Rollback()
			return fmt.Errorf("iterate deleted articles: %w", err)
		}
		deletedRows.Close()

		for _, clusterID := range clusterIDs {
			if err := recomputeCluster(ctx, tx, clusterID, res, updatedClusters); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit retention article batch: %w", err)
		}
	}
}

// regroupSources recounts independent sources once pruning has committed. The
// count is derived data, so a failure leaves it unknown and is only logged.
func (s *RetentionService) regroupSources(ctx context.Context, clusterIDs map[int64]struct{}) {
	if s.sourceGroups == nil {
		return
	}
	for clusterID := range clusterIDs {
		if ctx.Err() != nil {
			return
		}
		if err := s.sourceGroups.RecomputeCluster(ctx, clusterID); err != nil {
			slog.Warn("group cluster sources after retention", "cluster_id", clusterID, "error", err)
		}
	}
}

func recomputeCluster(ctx context.Context, tx *db.Tx, clusterID int64, res *PruneResult, updatedClusters map[int64]struct{}) error {
	var (
		count, feedCount int
		first, last      sql.NullString
	)
	if err := tx.QueryRow(ctx, `
		SELECT count(*), count(DISTINCT a.feed_id), min(a.published_at), max(a.published_at)
		FROM story_cluster_articles sca
		JOIN articles a ON a.id = sca.article_id
		WHERE sca.cluster_id = ?`, clusterID).
		Scan(&count, &feedCount, &first, &last); err != nil {
		return fmt.Errorf("recompute cluster %d: %w", clusterID, err)
	}
	if count == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM story_clusters WHERE id = ?`, clusterID); err != nil {
			return fmt.Errorf("delete empty cluster %d: %w", clusterID, err)
		}
		delete(updatedClusters, clusterID)
		res.ClustersDeleted++
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE story_clusters
		SET article_count = ?, distinct_feed_count = ?,
		    first_published_at = ?, last_published_at = ?, updated_at = ?,
		    independent_source_count = NULL
		WHERE id = ?`,
		count, feedCount, first.String, last.String, db.Now(), clusterID); err != nil {
		return fmt.Errorf("update cluster %d membership: %w", clusterID, err)
	}
	// A group may be named after an article that was just deleted.
	if _, err := tx.Exec(ctx, `
		UPDATE story_cluster_articles
		SET source_group_id = NULL, source_group_reason = NULL
		WHERE cluster_id = ?`, clusterID); err != nil {
		return fmt.Errorf("reset source groups of cluster %d: %w", clusterID, err)
	}
	updatedClusters[clusterID] = struct{}{}
	return nil
}

func (s *RetentionService) pruneOrphanClusters(ctx context.Context, res *PruneResult) error {
	for {
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin orphan cluster cleanup: %w", err)
		}
		ids, err := queryInt64s(ctx, tx, `
			SELECT sc.id FROM story_clusters sc
			WHERE NOT EXISTS (
				SELECT 1 FROM story_cluster_articles sca WHERE sca.cluster_id = sc.id
			)
			ORDER BY sc.id
			LIMIT ?`, retentionBatchSize)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("select orphan clusters: %w", err)
		}
		if len(ids) == 0 {
			_ = tx.Rollback()
			return nil
		}
		result, err := tx.Exec(ctx,
			`DELETE FROM story_clusters WHERE id IN (SELECT value FROM json_each(?))`,
			db.JSONInt64s(ids))
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("delete orphan clusters: %w", err)
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("count deleted orphan clusters: %w", err)
		}
		res.ClustersDeleted += int(deleted)
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit orphan cluster cleanup: %w", err)
		}
	}
}

func (s *RetentionService) pruneSocial(ctx context.Context, opts PruneOptions, now time.Time, res *PruneResult) error {
	cutoff := db.FormatTime(now.Add(-time.Duration(opts.SocialDays) * retentionDay))
	for {
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin retention social batch: %w", err)
		}
		ids, err := queryInt64s(ctx, tx, `
			SELECT sp.id FROM social_posts sp
			WHERE sp.posted_at < ?
			  AND NOT EXISTS (
				SELECT 1 FROM social_post_attachments spa WHERE spa.social_post_id = sp.id
			  )
			ORDER BY sp.id
			LIMIT ?`, cutoff, retentionBatchSize)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("select social posts for retention: %w", err)
		}
		if len(ids) == 0 {
			_ = tx.Rollback()
			break
		}
		idsJSON := db.JSONInt64s(ids)
		embResult, err := tx.Exec(ctx,
			`DELETE FROM social_post_embeddings WHERE social_post_id IN (SELECT value FROM json_each(?))`,
			idsJSON)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("delete social post embeddings: %w", err)
		}
		embDeleted, err := embResult.RowsAffected()
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("count deleted social post embeddings: %w", err)
		}
		res.SocialEmbeddingsDeleted += int(embDeleted)

		postResult, err := tx.Exec(ctx,
			`DELETE FROM social_posts WHERE id IN (SELECT value FROM json_each(?))`, idsJSON)
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("delete social posts: %w", err)
		}
		postsDeleted, err := postResult.RowsAffected()
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("count deleted social posts: %w", err)
		}
		res.SocialPostsDeleted += int(postsDeleted)
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit retention social batch: %w", err)
		}
	}

	accountResult, err := s.db.Exec(ctx, `
		DELETE FROM social_accounts
		WHERE is_followed = 0
		  AND muted = 0
		  AND NOT EXISTS (
			SELECT 1 FROM social_follows sf WHERE sf.account_id = social_accounts.id
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM social_posts sp WHERE sp.author_id = social_accounts.id
		  )`)
	if err != nil {
		return fmt.Errorf("delete orphan social accounts: %w", err)
	}
	accountsDeleted, err := accountResult.RowsAffected()
	if err != nil {
		return fmt.Errorf("count deleted social accounts: %w", err)
	}
	res.SocialAccountsDeleted += int(accountsDeleted)
	return nil
}

func (s *RetentionService) pruneAncillary(ctx context.Context, now time.Time, res *PruneResult) error {
	nowStr := db.FormatTime(now)
	backlinkResult, err := s.db.Exec(ctx,
		`DELETE FROM social_backlink_cache WHERE expires_at < ?`, nowStr)
	if err != nil {
		return fmt.Errorf("delete expired social backlink cache: %w", err)
	}
	if n, err := backlinkResult.RowsAffected(); err != nil {
		return fmt.Errorf("count expired social backlink cache: %w", err)
	} else {
		res.BacklinkCacheDeleted += int(n)
	}

	var coverageResult sql.Result
	if res.ArticlesDeleted > 0 || res.ClustersDeleted > 0 {
		coverageResult, err = s.db.Exec(ctx, `DELETE FROM previous_coverage_cache`)
	} else {
		coverageResult, err = s.db.Exec(ctx, `
			DELETE FROM previous_coverage_cache
			WHERE generated_at < ?
			   OR (target_type = 'article' AND NOT EXISTS (
				SELECT 1 FROM articles a WHERE a.id = previous_coverage_cache.target_id
			   ))
			   OR (target_type = 'cluster' AND NOT EXISTS (
				SELECT 1 FROM story_clusters sc WHERE sc.id = previous_coverage_cache.target_id
			   ))`,
			db.FormatTime(now.Add(-coverageCacheMaxAge)))
	}
	if err != nil {
		return fmt.Errorf("delete stale previous coverage cache: %w", err)
	}
	if n, err := coverageResult.RowsAffected(); err != nil {
		return fmt.Errorf("count stale previous coverage cache: %w", err)
	} else {
		res.CoverageCacheDeleted += int(n)
	}

	feedbackResult, err := s.db.Exec(ctx, `
		DELETE FROM feedback
		WHERE (target_type = 'article' AND NOT EXISTS (
			SELECT 1 FROM articles a WHERE a.id = feedback.target_id
		))
		   OR (target_type = 'cluster' AND NOT EXISTS (
			SELECT 1 FROM story_clusters sc WHERE sc.id = feedback.target_id
		))`)
	if err != nil {
		return fmt.Errorf("delete orphaned feedback: %w", err)
	}
	if n, err := feedbackResult.RowsAffected(); err != nil {
		return fmt.Errorf("count orphaned feedback: %w", err)
	} else {
		res.FeedbackDeleted += int(n)
	}

	if n, err := jobs.CleanupFinished(ctx, s.db, now, false); err != nil {
		return fmt.Errorf("delete old completed jobs: %w", err)
	} else {
		res.JobsDeleted += n
	}
	return nil
}

func (s *RetentionService) reclaimSpace(ctx context.Context, opts PruneOptions, res *PruneResult) error {
	if opts.Vacuum && (!opts.VacuumOnlyIfDeleted || res.anyDeleted()) {
		if _, err := s.db.Exec(ctx, `VACUUM`); err != nil {
			return fmt.Errorf("vacuum database: %w", err)
		}
		if err := s.execWritePragma(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return fmt.Errorf("truncate WAL after vacuum: %w", err)
		}
		res.Vacuumed = true
		return nil
	}
	if !res.anyDeleted() {
		return nil
	}
	if err := s.execWritePragma(ctx, `PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
		return fmt.Errorf("checkpoint WAL after retention: %w", err)
	}
	var autoVacuum int
	if err := s.db.WriteQueryRow(ctx, `PRAGMA auto_vacuum`).Scan(&autoVacuum); err != nil {
		return fmt.Errorf("read auto_vacuum: %w", err)
	}
	if autoVacuum == 2 {
		if err := s.execWritePragma(ctx, `PRAGMA incremental_vacuum`); err != nil {
			return fmt.Errorf("incremental vacuum after retention: %w", err)
		}
	}
	return nil
}

func (r PruneResult) anyDeleted() bool {
	return r.ArticlesDeleted > 0 || r.ArticleEmbeddingsDeleted > 0 ||
		r.ClustersDeleted > 0 || r.SocialPostsDeleted > 0 ||
		r.SocialEmbeddingsDeleted > 0 || r.SocialAccountsDeleted > 0 ||
		r.BacklinkCacheDeleted > 0 || r.CoverageCacheDeleted > 0 ||
		r.FeedbackDeleted > 0 || r.JobsDeleted > 0
}

func (s *RetentionService) execWritePragma(ctx context.Context, pragma string) error {
	rows, err := s.db.WriteQuery(ctx, pragma)
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	err = rows.Err()
	rows.Close()
	return err
}

// pruneDryRun computes the counts of a real Prune without writing anything.
func (s *RetentionService) pruneDryRun(ctx context.Context, opts PruneOptions, now time.Time) (PruneResult, error) {
	res := PruneResult{DryRun: true}
	criteria, criteriaArgs := s.articleCriteria(opts, now)
	var articleIDs []int64
	if opts.ArticleDays > 0 || opts.UnreadArticleDays > 0 {
		rows, err := s.db.Query(ctx,
			`SELECT id, is_read FROM articles WHERE `+criteria, criteriaArgs...)
		if err != nil {
			return res, fmt.Errorf("dry run: select retention articles: %w", err)
		}
		for rows.Next() {
			var id int64
			var isRead bool
			if err := rows.Scan(&id, &isRead); err != nil {
				rows.Close()
				return res, fmt.Errorf("dry run: scan retention article: %w", err)
			}
			articleIDs = append(articleIDs, id)
			res.ArticlesDeleted++
			if isRead {
				res.ReadArticlesDeleted++
			} else {
				res.UnreadArticlesDeleted++
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return res, fmt.Errorf("dry run: iterate retention articles: %w", err)
		}
		rows.Close()
		res.ArticleEmbeddingsDeleted, err = s.countByArticleIDs(ctx, `article_embeddings`, articleIDs)
		if err != nil {
			return res, fmt.Errorf("dry run: count article embeddings: %w", err)
		}
	}
	deletedArticles := int64Set(articleIDs)

	var deletedClusterIDs []int64
	orphans, err := queryInt64s(ctx, s.db, `
		SELECT sc.id FROM story_clusters sc
		WHERE NOT EXISTS (
			SELECT 1 FROM story_cluster_articles sca WHERE sca.cluster_id = sc.id
		)`)
	if err != nil {
		return res, fmt.Errorf("dry run: select orphan clusters: %w", err)
	}
	seenCluster := make(map[int64]bool)
	for _, id := range orphans {
		if seenCluster[id] {
			continue
		}
		seenCluster[id] = true
		deletedClusterIDs = append(deletedClusterIDs, id)
	}
	if opts.ArticleDays > 0 || opts.UnreadArticleDays > 0 {
		affected, err := s.clustersAffectedByArticles(ctx, articleIDs)
		if err != nil {
			return res, fmt.Errorf("dry run: find affected clusters: %w", err)
		}
		for _, id := range affected {
			remaining, err := s.remainingClusterMembers(ctx, id, articleIDs)
			if err != nil {
				return res, fmt.Errorf("dry run: count remaining members for cluster %d: %w", id, err)
			}
			if remaining == 0 {
				if !seenCluster[id] {
					seenCluster[id] = true
					deletedClusterIDs = append(deletedClusterIDs, id)
				}
			} else {
				res.ClustersUpdated++
			}
		}
	}
	res.ClustersDeleted = len(deletedClusterIDs)
	deletedClusters := int64Set(deletedClusterIDs)

	if opts.SocialDays > 0 {
		cutoff := db.FormatTime(now.Add(-time.Duration(opts.SocialDays) * retentionDay))
		if err := s.dryRunSocial(ctx, cutoff, deletedArticles, deletedClusters, &res); err != nil {
			return res, err
		}
	}

	nowStr := db.FormatTime(now)
	if n, err := countQuery(ctx, s.db,
		`SELECT count(*) FROM social_backlink_cache WHERE expires_at < ?`, nowStr); err != nil {
		return res, fmt.Errorf("dry run: count expired backlink cache: %w", err)
	} else {
		res.BacklinkCacheDeleted = n
	}

	if len(deletedArticles) > 0 || len(deletedClusters) > 0 {
		if n, err := countQuery(ctx, s.db, `SELECT count(*) FROM previous_coverage_cache`); err != nil {
			return res, fmt.Errorf("dry run: count coverage cache: %w", err)
		} else {
			res.CoverageCacheDeleted = n
		}
	} else {
		if n, err := countQuery(ctx, s.db, `
			SELECT count(*) FROM previous_coverage_cache
			WHERE generated_at < ?
			   OR (target_type = 'article' AND NOT EXISTS (
				SELECT 1 FROM articles a WHERE a.id = previous_coverage_cache.target_id
			   ))
			   OR (target_type = 'cluster' AND NOT EXISTS (
				SELECT 1 FROM story_clusters sc WHERE sc.id = previous_coverage_cache.target_id
			   ))`,
			db.FormatTime(now.Add(-coverageCacheMaxAge))); err != nil {
			return res, fmt.Errorf("dry run: count stale coverage cache: %w", err)
		} else {
			res.CoverageCacheDeleted = n
		}
	}

	deletedArticlesJSON := db.JSONInt64s(articleIDs)
	deletedClustersJSON := db.JSONInt64s(deletedClusterIDs)
	if n, err := countQuery(ctx, s.db, `
		SELECT count(*) FROM feedback
		WHERE (target_type = 'article' AND (
			NOT EXISTS (SELECT 1 FROM articles a WHERE a.id = feedback.target_id)
			OR feedback.target_id IN (SELECT value FROM json_each(?))
		))
		   OR (target_type = 'cluster' AND (
			NOT EXISTS (SELECT 1 FROM story_clusters sc WHERE sc.id = feedback.target_id)
			OR feedback.target_id IN (SELECT value FROM json_each(?))
		))`, deletedArticlesJSON, deletedClustersJSON); err != nil {
		return res, fmt.Errorf("dry run: count orphaned feedback: %w", err)
	} else {
		res.FeedbackDeleted = n
	}

	if n, err := jobs.CleanupFinished(ctx, s.db, now, true); err != nil {
		return res, fmt.Errorf("dry run: count old completed jobs: %w", err)
	} else {
		res.JobsDeleted = n
	}
	return res, nil
}

func (s *RetentionService) dryRunSocial(
	ctx context.Context,
	cutoff string,
	deletedArticles, deletedClusters map[int64]bool,
	res *PruneResult,
) error {
	type attachment struct {
		article sql.NullInt64
		cluster sql.NullInt64
	}
	rows, err := s.db.Query(ctx, `
		SELECT sp.id, spa.article_id, spa.cluster_id
		FROM social_posts sp
		LEFT JOIN social_post_attachments spa ON spa.social_post_id = sp.id
		WHERE sp.posted_at < ?
		ORDER BY sp.id`, cutoff)
	if err != nil {
		return fmt.Errorf("dry run: select old social posts: %w", err)
	}
	attachments := make(map[int64][]attachment)
	seenPost := make(map[int64]bool)
	var postIDs []int64
	for rows.Next() {
		var postID int64
		var articleID, clusterID sql.NullInt64
		if err := rows.Scan(&postID, &articleID, &clusterID); err != nil {
			rows.Close()
			return fmt.Errorf("dry run: scan old social post: %w", err)
		}
		if !seenPost[postID] {
			seenPost[postID] = true
			postIDs = append(postIDs, postID)
		}
		if articleID.Valid || clusterID.Valid {
			attachments[postID] = append(attachments[postID], attachment{
				article: articleID, cluster: clusterID,
			})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("dry run: iterate old social posts: %w", err)
	}
	rows.Close()

	var deletedPosts []int64
	for _, postID := range postIDs {
		survives := false
		for _, att := range attachments[postID] {
			articleSurvives := !att.article.Valid || !deletedArticles[att.article.Int64]
			clusterSurvives := !att.cluster.Valid || !deletedClusters[att.cluster.Int64]
			if articleSurvives && clusterSurvives {
				survives = true
				break
			}
		}
		if !survives {
			deletedPosts = append(deletedPosts, postID)
		}
	}
	res.SocialPostsDeleted = len(deletedPosts)
	if len(deletedPosts) > 0 {
		n, err := s.countBySocialPostIDs(ctx, `social_post_embeddings`, deletedPosts)
		if err != nil {
			return fmt.Errorf("dry run: count social post embeddings: %w", err)
		}
		res.SocialEmbeddingsDeleted = n
	}

	deletedPostSet := int64Set(deletedPosts)
	accountRows, err := s.db.Query(ctx, `
		SELECT sa.id, sp.id
		FROM social_accounts sa
		LEFT JOIN social_posts sp ON sp.author_id = sa.id
		WHERE sa.is_followed = 0
		  AND sa.muted = 0
		  AND NOT EXISTS (
			SELECT 1 FROM social_follows sf WHERE sf.account_id = sa.id
		  )
		ORDER BY sa.id`)
	if err != nil {
		return fmt.Errorf("dry run: select candidate orphan accounts: %w", err)
	}
	keptPosts := make(map[int64]int)
	var accountIDs []int64
	seenAccount := make(map[int64]bool)
	for accountRows.Next() {
		var accountID int64
		var postID sql.NullInt64
		if err := accountRows.Scan(&accountID, &postID); err != nil {
			accountRows.Close()
			return fmt.Errorf("dry run: scan candidate orphan account: %w", err)
		}
		if !seenAccount[accountID] {
			seenAccount[accountID] = true
			accountIDs = append(accountIDs, accountID)
		}
		if postID.Valid && !deletedPostSet[postID.Int64] {
			keptPosts[accountID]++
		}
	}
	if err := accountRows.Err(); err != nil {
		accountRows.Close()
		return fmt.Errorf("dry run: iterate candidate orphan accounts: %w", err)
	}
	accountRows.Close()
	for _, accountID := range accountIDs {
		if keptPosts[accountID] == 0 {
			res.SocialAccountsDeleted++
		}
	}
	return nil
}

func (s *RetentionService) clustersAffectedByArticles(ctx context.Context, articleIDs []int64) ([]int64, error) {
	seen := make(map[int64]bool)
	var affected []int64
	for _, chunk := range chunkInt64s(articleIDs, retentionBatchSize) {
		ids, err := queryInt64s(ctx, s.db, `
			SELECT DISTINCT cluster_id FROM story_cluster_articles
			WHERE article_id IN (SELECT value FROM json_each(?))`,
			db.JSONInt64s(chunk))
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				affected = append(affected, id)
			}
		}
	}
	return affected, nil
}

func (s *RetentionService) remainingClusterMembers(ctx context.Context, clusterID int64, deletedArticleIDs []int64) (int, error) {
	if len(deletedArticleIDs) == 0 {
		return countQuery(ctx, s.db,
			`SELECT count(*) FROM story_cluster_articles WHERE cluster_id = ?`, clusterID)
	}
	return countQuery(ctx, s.db, `
		SELECT count(*) FROM story_cluster_articles
		WHERE cluster_id = ? AND article_id NOT IN (SELECT value FROM json_each(?))`,
		clusterID, db.JSONInt64s(deletedArticleIDs))
}

func (s *RetentionService) countByArticleIDs(ctx context.Context, table string, ids []int64) (int, error) {
	total := 0
	for _, chunk := range chunkInt64s(ids, retentionBatchSize) {
		n, err := countQuery(ctx, s.db,
			`SELECT count(*) FROM `+table+` WHERE article_id IN (SELECT value FROM json_each(?))`,
			db.JSONInt64s(chunk))
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

func (s *RetentionService) countBySocialPostIDs(ctx context.Context, table string, ids []int64) (int, error) {
	total := 0
	for _, chunk := range chunkInt64s(ids, retentionBatchSize) {
		n, err := countQuery(ctx, s.db,
			`SELECT count(*) FROM `+table+` WHERE social_post_id IN (SELECT value FROM json_each(?))`,
			db.JSONInt64s(chunk))
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

func countQuery(ctx context.Context, q db.Querier, query string, args ...any) (int, error) {
	var n int
	if err := q.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func queryInt64s(ctx context.Context, q db.Querier, query string, args ...any) ([]int64, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func int64Set(ids []int64) map[int64]bool {
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func chunkInt64s(ids []int64, size int) [][]int64 {
	if len(ids) == 0 {
		return nil
	}
	var chunks [][]int64
	for start := 0; start < len(ids); start += size {
		end := start + size
		if end > len(ids) {
			end = len(ids)
		}
		chunks = append(chunks, ids[start:end])
	}
	return chunks
}
