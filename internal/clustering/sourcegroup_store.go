package clustering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/obra/edition/internal/db"
)

const (
	// SourceGroupWindow is how far back the sweep fills in missing groups.
	// Older stories keep showing a plain source count.
	SourceGroupWindow = 30 * 24 * time.Hour
	// sourceSweepBatch is how many clusters one sweep query lists.
	sourceSweepBatch = 50
	// sourceSweepPause spaces out clusters so a sweep after an upgrade leaves
	// the write connection free for live work.
	sourceSweepPause = 20 * time.Millisecond
	// sourceRecomputeAttempts bounds rereads when members change meanwhile.
	sourceRecomputeAttempts = 3
)

var errSourceMembersChanged = errors.New("cluster members changed while grouping sources")

// SourceGrouper keeps story clusters' source groups and independent source
// counts current. One instance should serve the whole process, because its lock
// keeps an older read from overwriting a newer result.
type SourceGrouper struct {
	db *db.DB
	mu sync.Mutex
}

// NewSourceGrouper returns a grouper backed by d.
func NewSourceGrouper(d *db.DB) *SourceGrouper {
	return &SourceGrouper{db: d}
}

// RecomputeArticle regroups the cluster articleID belongs to, if any.
func (g *SourceGrouper) RecomputeArticle(ctx context.Context, articleID int64) error {
	var clusterID int64
	err := g.db.QueryRow(ctx,
		`SELECT cluster_id FROM story_cluster_articles WHERE article_id = ?`, articleID).Scan(&clusterID)
	if errors.Is(err, db.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up cluster for article %d: %w", articleID, err)
	}
	return g.RecomputeCluster(ctx, clusterID)
}

// RecomputeCluster regroups one cluster's articles and stores the independent
// source count. It reads and compares the text before opening the write
// transaction, and writes nothing when the stored groups are already right.
// A panic while comparing is returned as an error so callers can carry on.
func (g *SourceGrouper) RecomputeCluster(ctx context.Context, clusterID int64) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("group cluster sources panicked", "cluster_id", clusterID,
				"panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("group sources of cluster %d: panic: %v", clusterID, r)
		}
	}()
	g.mu.Lock()
	defer g.mu.Unlock()

	for range sourceRecomputeAttempts {
		err = g.recompute(ctx, clusterID)
		if !errors.Is(err, errSourceMembersChanged) {
			return err
		}
	}
	return err
}

func (g *SourceGrouper) recompute(ctx context.Context, clusterID int64) error {
	articles, stored, err := loadSourceArticles(ctx, g.db, clusterID)
	if err != nil {
		return err
	}
	if len(articles) == 0 {
		return nil
	}
	grouping := groupSources(articles)
	logSourceNearMisses(ctx, clusterID, articles, grouping)

	var storedCount sql.NullInt64
	err = g.db.QueryRow(ctx,
		`SELECT independent_source_count FROM story_clusters WHERE id = ?`, clusterID).Scan(&storedCount)
	if errors.Is(err, db.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load source count of cluster %d: %w", clusterID, err)
	}

	changed := make([]sourceAssignment, 0, len(grouping.assignments))
	for _, assignment := range grouping.assignments {
		if stored[assignment.articleID] != assignment {
			changed = append(changed, assignment)
		}
	}
	if len(changed) == 0 && storedCount.Valid && storedCount.Int64 == int64(grouping.independent) {
		return nil
	}

	tx, err := g.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin source groups of cluster %d: %w", clusterID, err)
	}
	defer func() { _ = tx.Rollback() }()
	// The groups are only right for the members and text that were read, and
	// the poller and other processes do not take this grouper's lock.
	if current, err := sourcesUnchanged(ctx, tx, clusterID, articles); err != nil {
		return err
	} else if !current {
		return errSourceMembersChanged
	}
	for _, assignment := range changed {
		if _, err := tx.Exec(ctx, `
			UPDATE story_cluster_articles
			SET source_group_id = ?, source_group_reason = NULLIF(?, '')
			WHERE cluster_id = ? AND article_id = ?`,
			assignment.groupID, assignment.reason, clusterID, assignment.articleID); err != nil {
			return fmt.Errorf("store source group of article %d: %w", assignment.articleID, err)
		}
	}
	// updated_at tells synced devices to fetch the story again.
	if _, err := tx.Exec(ctx, `
		UPDATE story_clusters SET independent_source_count = ?, updated_at = ? WHERE id = ?`,
		grouping.independent, db.Now(), clusterID); err != nil {
		return fmt.Errorf("store source count of cluster %d: %w", clusterID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit source groups of cluster %d: %w", clusterID, err)
	}
	return nil
}

// sourcesUnchanged reports whether a cluster still has exactly the given
// articles, none of them modified since they were read.
func sourcesUnchanged(ctx context.Context, tx *db.Tx, clusterID int64, articles []sourceArticle) (bool, error) {
	versions := make(map[int64]string, len(articles))
	for _, article := range articles {
		versions[article.id] = article.version
	}
	rows, err := tx.Query(ctx, `
		SELECT a.id, a.state_updated_at
		FROM story_cluster_articles sca
		JOIN articles a ON a.id = sca.article_id
		WHERE sca.cluster_id = ?`, clusterID)
	if err != nil {
		return false, fmt.Errorf("check sources of cluster %d: %w", clusterID, err)
	}
	defer rows.Close()
	members := 0
	for rows.Next() {
		var id int64
		var version string
		if err := rows.Scan(&id, &version); err != nil {
			return false, fmt.Errorf("scan source version of cluster %d: %w", clusterID, err)
		}
		if read, ok := versions[id]; !ok || read != version {
			return false, nil
		}
		members++
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read source versions of cluster %d: %w", clusterID, err)
	}
	return members == len(articles), nil
}

// Sweep groups every cluster published since the cutoff that has no count or
// has a member without a group: stories from before an upgrade, stories whose
// feed text changed, and earlier failures. It returns how many it brought up
// to date and keeps going past clusters that fail.
func (g *SourceGrouper) Sweep(ctx context.Context, since time.Time) (int, error) {
	updated := 0
	var failures []error
	lastID := int64(0)
	for {
		ids, err := g.outdatedClusters(ctx, since, lastID)
		if err != nil {
			return updated, err
		}
		if len(ids) == 0 {
			return updated, errors.Join(failures...)
		}
		for _, id := range ids {
			lastID = id
			if err := g.RecomputeCluster(ctx, id); err != nil {
				if ctx.Err() != nil {
					return updated, ctx.Err()
				}
				failures = append(failures, err)
			} else {
				updated++
			}
			select {
			case <-ctx.Done():
				return updated, ctx.Err()
			case <-time.After(sourceSweepPause):
			}
		}
	}
}

func (g *SourceGrouper) outdatedClusters(ctx context.Context, since time.Time, afterID int64) ([]int64, error) {
	rows, err := g.db.Query(ctx, `
		SELECT sc.id
		FROM story_clusters sc
		WHERE sc.last_published_at >= ? AND sc.id > ?
			AND EXISTS (SELECT 1 FROM story_cluster_articles m WHERE m.cluster_id = sc.id)
			AND (sc.independent_source_count IS NULL OR EXISTS (
				SELECT 1 FROM story_cluster_articles sca
				WHERE sca.cluster_id = sc.id AND sca.source_group_id IS NULL
			))
		ORDER BY sc.id
		LIMIT ?`, db.FormatTime(since), afterID, sourceSweepBatch)
	if err != nil {
		return nil, fmt.Errorf("list clusters without source groups: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan cluster without source groups: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read clusters without source groups: %w", err)
	}
	return ids, nil
}

// loadSourceArticles reads a cluster's members and the assignments stored for
// them, keyed by article ID. A member without a group has a zero group ID.
func loadSourceArticles(ctx context.Context, d *db.DB, clusterID int64) ([]sourceArticle, map[int64]sourceAssignment, error) {
	rows, err := d.Query(ctx, `
		SELECT a.id, a.feed_id, f.title, a.title, COALESCE(a.author, ''), a.url,
			COALESCE(a.canonical_url, ''), a.linked_urls,
			COALESCE(a.content_html, ''), COALESCE(a.content_text, ''),
			COALESCE(a.extracted_html, ''), a.published_at, f.kind = 'social', a.state_updated_at,
			a.is_saved OR (json_valid(COALESCE(a.source_meta, '')) AND json_extract(a.source_meta, '$.saved_via') IS NOT NULL),
			COALESCE(sca.source_group_id, 0), COALESCE(sca.source_group_reason, '')
		FROM story_cluster_articles sca
		JOIN articles a ON a.id = sca.article_id
		JOIN feeds f ON f.id = a.feed_id
		WHERE sca.cluster_id = ?`, clusterID)
	if err != nil {
		return nil, nil, fmt.Errorf("load sources of cluster %d: %w", clusterID, err)
	}
	defer rows.Close()

	var articles []sourceArticle
	stored := make(map[int64]sourceAssignment)
	for rows.Next() {
		var article sourceArticle
		var assignment sourceAssignment
		if err := rows.Scan(&article.id, &article.feedID, &article.feedTitle, &article.title,
			&article.author, &article.url, &article.canonicalURL, db.ScanStringSlice(&article.linkedURLs),
			&article.contentHTML, &article.contentText, &article.extractedHTML,
			db.ScanTime(&article.publishedAt), &article.sharedFeed, &article.version, &article.saved, &assignment.groupID, &assignment.reason); err != nil {
			return nil, nil, fmt.Errorf("scan source of cluster %d: %w", clusterID, err)
		}
		assignment.articleID = article.id
		stored[article.id] = assignment
		articles = append(articles, article)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read sources of cluster %d: %w", clusterID, err)
	}
	return articles, stored, nil
}

// logSourceNearMisses records pairs that almost matched, for tuning the
// thresholds. It never logs article text or bylines.
func logSourceNearMisses(ctx context.Context, clusterID int64, articles []sourceArticle, grouping sourceGrouping) {
	if !slog.Default().Enabled(ctx, slog.LevelDebug) {
		return
	}
	for _, pair := range grouping.pairs {
		if !pair.nearMiss || sameSourceAnyway(articles, pair) {
			continue
		}
		slog.Debug("source near miss", "cluster_id", clusterID,
			"article_id", articles[pair.copy].id, "other_article_id", articles[pair.original].id,
			"containment", max(pair.firstInSecond, pair.secondInFirst), "reason", pair.condition)
	}
}

// sameSourceAnyway reports whether a pair shares a feed or story URL, so the
// reprint test does not decide it.
func sameSourceAnyway(articles []sourceArticle, pair sourcePair) bool {
	a, b := articles[pair.first], articles[pair.second]
	canonical := storySpecificURL(a.canonicalURL)
	return sameFeed(a, b) || (canonical != "" && canonical == storySpecificURL(b.canonicalURL))
}
