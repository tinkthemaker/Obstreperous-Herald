// Package ranking computes per-article affinity and rank scores for the
// attention firewall.
package ranking

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/obra/edition/internal/db"
)

const (
	rankRecentWindow            = 30 * 24 * time.Hour
	rankSimilarityFloor         = 0.55
	rankApproxMargin            = 1e-4
	rankTopFeedbackSources      = 3
	rankFeedbackHalfLifeDays    = 90.0
	rankTopicWeight             = 0.55
	rankEmbedWeight             = 0.45
	rankAgeHalfLifeHours        = 36.0
	rankFeedCorroborationCoef   = 0.35
	rankSocialCorroborationCoef = 0.25
)

// Ranker recomputes article affinity and dim state from explicit feedback,
// topic votes, and embedding similarity to previously rated articles and
// story clusters.
type Ranker struct {
	db           *db.DB
	embedModel   string
	dimThreshold float64
}

// NewRanker builds a Ranker. embedModel selects which article and cluster
// vectors participate in the embedding component; dimThreshold is the
// affinity at or below which an article is soft-dimmed.
func NewRanker(d *db.DB, embedModel string, dimThreshold float64) *Ranker {
	return &Ranker{db: d, embedModel: embedModel, dimThreshold: dimThreshold}
}

// ComputeRankScore implements the attention-firewall sort score. Future
// published dates produce a negative age, which clamps to zero so recency
// credit never exceeds 1.0.
func (r *Ranker) ComputeRankScore(affinity float64, ageHours float64, distinctFeedCount int) float64 {
	return r.ComputeRankScoreWithSocial(affinity, ageHours, distinctFeedCount, 0)
}

// ComputeRankScoreWithSocial extends ComputeRankScore with a bounded logarithmic
// boost from distinct followed social sharers.
func (r *Ranker) ComputeRankScoreWithSocial(affinity float64, ageHours float64, distinctFeedCount int, followedSharerCount int) float64 {
	return 2.0*affinity +
		math.Exp(-math.Max(ageHours, 0)/rankAgeHalfLifeHours) +
		rankFeedCorroborationCoef*math.Log(math.Max(float64(distinctFeedCount), 1)) +
		rankSocialCorroborationCoef*math.Log1p(float64(max(followedSharerCount, 0)))
}

// rankArticleState is one unread article in the recompute window. FeedID,
// PublishedAt, and DistinctFeedCount travel with the article so callers can
// reuse the same context when they turn affinity into a rank score.
type rankArticleState struct {
	id                int64
	feedID            int64
	publishedAt       time.Time
	clusterID         int64
	distinctFeedCount int
	followedSharers   int
}

type rankVector struct {
	raw  []float32
	norm []float32
}

type rankFeedbackSource struct {
	value       int16
	createdAt   time.Time
	raw         []float32
	vector      []float32
	decayWeight float64
}

type rankCandidate struct {
	sim          float64
	contribution float64
}

type rankScoreRow struct {
	articleID int64
	affinity  float64
	dimmed    bool
}

// RecomputeRecent upserts article_scores for unread articles published in the
// last 30 days (including future-dated articles). It never writes to the
// articles table, so dimming cannot mark anything read.
func (r *Ranker) RecomputeRecent(ctx context.Context) error {
	targets, err := r.loadTargets(ctx)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}

	ids := make([]int64, len(targets))
	for i, target := range targets {
		ids[i] = target.id
	}

	clusterByArticle, feedsByCluster, err := r.loadClusterContext(ctx, ids)
	if err != nil {
		return err
	}
	followedSharers, err := r.FollowedSharerCounts(ctx, ids)
	if err != nil {
		return err
	}
	for i := range targets {
		if clusterID, ok := clusterByArticle[targets[i].id]; ok {
			targets[i].clusterID = clusterID
			targets[i].distinctFeedCount = feedsByCluster[clusterID]
		} else {
			targets[i].distinctFeedCount = 1
		}
		targets[i].followedSharers = followedSharers[targets[i].id]
	}

	clusterIDs := make([]int64, 0, len(feedsByCluster))
	for clusterID := range feedsByCluster {
		clusterIDs = append(clusterIDs, clusterID)
	}
	articleVotes, clusterVotes, err := r.loadExplicitFeedback(ctx, ids, clusterIDs)
	if err != nil {
		return err
	}
	topicScores, err := r.loadTopicScores(ctx, ids)
	if err != nil {
		return err
	}
	embeddings, err := r.loadArticleEmbeddings(ctx, ids)
	if err != nil {
		return err
	}
	sources, err := r.loadFeedbackSources(ctx)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	for i := range sources {
		sources[i].decayWeight = rankFeedbackDecayWeight(sources[i].createdAt, now)
	}
	rows := make([]rankScoreRow, 0, len(targets))
	for _, target := range targets {
		explicit, hasExplicit := int16(0), false
		if value, ok := articleVotes[target.id]; ok {
			explicit, hasExplicit = value, true
		} else if target.clusterID != 0 {
			if value, ok := clusterVotes[target.clusterID]; ok {
				explicit, hasExplicit = value, true
			}
		}

		var affinity float64
		var dimmed bool
		if hasExplicit {
			affinity = float64(explicit)
			dimmed = explicit == -1 || affinity <= r.dimThreshold
		} else {
			topicScore := topicScores[target.id]
			embedScore := rankEmbedScoreNormalized(embeddings[target.id], sources)
			affinity = rankClamp(rankTopicWeight*topicScore + rankEmbedWeight*embedScore)
			dimmed = affinity <= r.dimThreshold
		}
		rows = append(rows, rankScoreRow{articleID: target.id, affinity: affinity, dimmed: dimmed})
	}

	return r.upsertScores(ctx, rows)
}

func (r *Ranker) loadTargets(ctx context.Context) ([]rankArticleState, error) {
	cutoff := db.FormatTime(time.Now().UTC().Add(-rankRecentWindow))
	rows, err := r.db.Query(ctx, `
		SELECT id, feed_id, published_at
		FROM articles
		WHERE NOT is_read
		  AND feed_id NOT IN (SELECT id FROM feeds WHERE kind = 'manual')
		  AND published_at >= ?`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("rank: load targets: %w", err)
	}
	defer rows.Close()

	var targets []rankArticleState
	for rows.Next() {
		var target rankArticleState
		if err := rows.Scan(&target.id, &target.feedID, db.ScanTime(&target.publishedAt)); err != nil {
			return nil, fmt.Errorf("rank: scan target: %w", err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rank: read targets: %w", err)
	}
	return targets, nil
}

func (r *Ranker) loadClusterContext(ctx context.Context, articleIDs []int64) (map[int64]int64, map[int64]int, error) {
	rows, err := r.db.Query(ctx, `
		SELECT sca.article_id, sca.cluster_id, sc.distinct_feed_count
		FROM story_cluster_articles sca
		JOIN story_clusters sc ON sc.id = sca.cluster_id
		WHERE sca.article_id IN (SELECT value FROM json_each(?))`, db.JSONInt64s(articleIDs))
	if err != nil {
		return nil, nil, fmt.Errorf("rank: load cluster membership: %w", err)
	}
	defer rows.Close()

	clusterByArticle := make(map[int64]int64, len(articleIDs))
	feedsByCluster := make(map[int64]int, len(articleIDs))
	for rows.Next() {
		var articleID, clusterID int64
		var distinctFeeds int
		if err := rows.Scan(&articleID, &clusterID, &distinctFeeds); err != nil {
			return nil, nil, fmt.Errorf("rank: scan cluster membership: %w", err)
		}
		clusterByArticle[articleID] = clusterID
		feedsByCluster[clusterID] = distinctFeeds
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("rank: read cluster membership: %w", err)
	}
	return clusterByArticle, feedsByCluster, nil
}

// FollowedSharerCounts returns the number of distinct followed, non-muted
// social accounts attached to each requested article ID.
func (r *Ranker) FollowedSharerCounts(ctx context.Context, articleIDs []int64) (map[int64]int, error) {
	counts := make(map[int64]int, len(articleIDs))
	if len(articleIDs) == 0 {
		return counts, nil
	}
	rows, err := r.db.Query(ctx, `SELECT spa.article_id, COUNT(DISTINCT sp.author_id) FROM social_post_attachments spa JOIN social_posts sp ON sp.id = spa.social_post_id JOIN social_accounts sa ON sa.id = sp.author_id WHERE spa.article_id IN (SELECT value FROM json_each(?)) AND sa.is_followed = 1 AND sa.muted = 0 GROUP BY spa.article_id`, db.JSONInt64s(articleIDs))
	if err != nil {
		return nil, fmt.Errorf("rank: load followed sharer counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var articleID int64
		var count int
		if err := rows.Scan(&articleID, &count); err != nil {
			return nil, fmt.Errorf("rank: scan followed sharer count: %w", err)
		}
		counts[articleID] = count
	}
	return counts, rows.Err()
}

func (r *Ranker) loadExplicitFeedback(ctx context.Context, articleIDs, clusterIDs []int64) (map[int64]int16, map[int64]int16, error) {
	articleVotes, err := r.loadVotes(ctx, "article", articleIDs)
	if err != nil {
		return nil, nil, err
	}
	clusterVotes, err := r.loadVotes(ctx, "cluster", clusterIDs)
	if err != nil {
		return nil, nil, err
	}
	return articleVotes, clusterVotes, nil
}

func (r *Ranker) loadVotes(ctx context.Context, targetType string, targetIDs []int64) (map[int64]int16, error) {
	votes := make(map[int64]int16, len(targetIDs))
	if len(targetIDs) == 0 {
		return votes, nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT target_id, value
		FROM feedback
		WHERE target_type = ? AND target_id IN (SELECT value FROM json_each(?))`,
		targetType, db.JSONInt64s(targetIDs))
	if err != nil {
		return nil, fmt.Errorf("rank: load %s feedback: %w", targetType, err)
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		var value int16
		if err := rows.Scan(&id, &value); err != nil {
			return nil, fmt.Errorf("rank: scan %s feedback: %w", targetType, err)
		}
		votes[id] = value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rank: read %s feedback: %w", targetType, err)
	}
	return votes, nil
}

func (r *Ranker) loadTopicScores(ctx context.Context, articleIDs []int64) (map[int64]float64, error) {
	rows, err := r.db.Query(ctx, `
		SELECT at.article_id,
		       COALESCE(
		           SUM(CAST(f.value AS REAL) * CAST(at.confidence AS REAL)) /
		           NULLIF(SUM(CAST(at.confidence AS REAL)), 0),
		           0)
		FROM article_topics at
		JOIN feedback f ON f.target_type = 'topic' AND f.target_id = at.topic_id
		WHERE at.article_id IN (SELECT value FROM json_each(?))
		GROUP BY at.article_id`, db.JSONInt64s(articleIDs))
	if err != nil {
		return nil, fmt.Errorf("rank: load topic scores: %w", err)
	}
	defer rows.Close()

	scores := make(map[int64]float64)
	for rows.Next() {
		var articleID int64
		var score float64
		if err := rows.Scan(&articleID, &score); err != nil {
			return nil, fmt.Errorf("rank: scan topic score: %w", err)
		}
		scores[articleID] = score
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rank: read topic scores: %w", err)
	}
	return scores, nil
}

func (r *Ranker) loadArticleEmbeddings(ctx context.Context, articleIDs []int64) (map[int64]rankVector, error) {
	rows, err := r.db.Query(ctx, `
		SELECT article_id, embedding
		FROM article_embeddings
		WHERE model = ? AND article_id IN (SELECT value FROM json_each(?))`,
		r.embedModel, db.JSONInt64s(articleIDs))
	if err != nil {
		return nil, fmt.Errorf("rank: load article embeddings: %w", err)
	}
	defer rows.Close()

	vectors := make(map[int64]rankVector, len(articleIDs))
	for rows.Next() {
		var articleID int64
		var blob []byte
		if err := rows.Scan(&articleID, &blob); err != nil {
			return nil, fmt.Errorf("rank: scan article embedding: %w", err)
		}
		vector, err := db.DecodeVector(blob)
		if err != nil {
			return nil, fmt.Errorf("rank: decode article embedding %d: %w", articleID, err)
		}
		if normalized := db.NormalizeVector(vector); normalized != nil {
			vectors[articleID] = rankVector{raw: vector, norm: normalized}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rank: read article embeddings: %w", err)
	}
	return vectors, nil
}

func (r *Ranker) loadFeedbackSources(ctx context.Context) ([]rankFeedbackSource, error) {
	sources := make([]rankFeedbackSource, 0)

	rows, err := r.db.Query(ctx, `
		SELECT f.value, f.created_at, ae.embedding
		FROM feedback f
		JOIN article_embeddings ae
		  ON ae.article_id = f.target_id AND ae.model = ?
		WHERE f.target_type = 'article'`, r.embedModel)
	if err != nil {
		return nil, fmt.Errorf("rank: load article feedback vectors: %w", err)
	}
	for rows.Next() {
		var source rankFeedbackSource
		var blob []byte
		if err := rows.Scan(&source.value, db.ScanTime(&source.createdAt), &blob); err != nil {
			rows.Close()
			return nil, fmt.Errorf("rank: scan article feedback vector: %w", err)
		}
		vector, err := db.DecodeVector(blob)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("rank: decode article feedback vector: %w", err)
		}
		source.raw = vector
		source.vector = db.NormalizeVector(vector)
		if source.vector == nil {
			continue
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("rank: read article feedback vectors: %w", err)
	}
	rows.Close()

	rows, err = r.db.Query(ctx, `
		SELECT f.value, f.created_at, sc.centroid
		FROM feedback f
		JOIN story_clusters sc ON sc.id = f.target_id
		WHERE f.target_type = 'cluster'
		  AND sc.embedding_model = ?
		  AND sc.centroid IS NOT NULL`, r.embedModel)
	if err != nil {
		return nil, fmt.Errorf("rank: load cluster feedback vectors: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var source rankFeedbackSource
		var blob []byte
		if err := rows.Scan(&source.value, db.ScanTime(&source.createdAt), &blob); err != nil {
			return nil, fmt.Errorf("rank: scan cluster feedback vector: %w", err)
		}
		vector, err := db.DecodeVector(blob)
		if err != nil {
			return nil, fmt.Errorf("rank: decode cluster feedback vector: %w", err)
		}
		source.raw = vector
		source.vector = db.NormalizeVector(vector)
		if source.vector == nil {
			continue
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rank: read cluster feedback vectors: %w", err)
	}
	return sources, nil
}

func (r *Ranker) upsertScores(ctx context.Context, rows []rankScoreRow) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("rank: begin article_scores transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(ctx, `
		INSERT INTO article_scores (article_id, affinity_score, is_dimmed, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (article_id) DO UPDATE
		SET affinity_score = excluded.affinity_score,
		    is_dimmed = excluded.is_dimmed,
		    updated_at = excluded.updated_at`)
	if err != nil {
		return fmt.Errorf("rank: prepare article_scores upsert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	updatedAt := db.FormatTime(time.Now().UTC())
	for _, row := range rows {
		if _, err := stmt.ExecContext(ctx, row.articleID, row.affinity, row.dimmed, updatedAt); err != nil {
			return fmt.Errorf("rank: upsert article_scores: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("rank: commit article_scores: %w", err)
	}
	return nil
}

type rankTopK struct {
	items [rankTopFeedbackSources]rankCandidate
	n     int
}

func (t *rankTopK) add(c rankCandidate) {
	if t.n == rankTopFeedbackSources && c.sim <= t.items[rankTopFeedbackSources-1].sim {
		return
	}
	i := t.n
	if i == rankTopFeedbackSources {
		i = rankTopFeedbackSources - 1
	} else {
		t.n++
	}
	for i > 0 && c.sim > t.items[i-1].sim {
		t.items[i] = t.items[i-1]
		i--
	}
	t.items[i] = c
}

func (t *rankTopK) mean() float64 {
	if t.n == 0 {
		return 0
	}
	sum := 0.0
	for i := 0; i < t.n; i++ {
		sum += t.items[i].contribution
	}
	return sum / float64(t.n)
}

func rankFeedbackDecayWeight(createdAt, now time.Time) float64 {
	ageDays := now.Sub(createdAt).Hours() / 24
	if ageDays < 0 {
		ageDays = 0
	}
	return math.Exp(-ageDays / rankFeedbackHalfLifeDays)
}

func rankEmbedScore(target []float32, sources []rankFeedbackSource, now time.Time) float64 {
	normTarget := db.NormalizeVector(target)
	if len(normTarget) == 0 {
		return 0
	}
	normSources := make([]rankFeedbackSource, 0, len(sources))
	for _, source := range sources {
		raw := source.raw
		if raw == nil {
			raw = source.vector
		}
		normVec := db.NormalizeVector(raw)
		if normVec == nil {
			continue
		}
		normSources = append(normSources, rankFeedbackSource{
			value:       source.value,
			createdAt:   source.createdAt,
			raw:         raw,
			vector:      normVec,
			decayWeight: rankFeedbackDecayWeight(source.createdAt, now),
		})
	}
	return rankEmbedScoreNormalized(rankVector{raw: target, norm: normTarget}, normSources)
}

func rankEmbedScoreNormalized(target rankVector, sources []rankFeedbackSource) float64 {
	if len(target.norm) == 0 {
		return 0
	}

	var positive, negative rankTopK
	for _, source := range sources {
		if len(source.vector) != len(target.norm) {
			continue
		}
		approx := db.DotProduct(target.norm, source.vector)
		if approx < rankSimilarityFloor-rankApproxMargin {
			continue
		}
		bucket := &negative
		if source.value > 0 {
			bucket = &positive
		}
		if bucket.n == rankTopFeedbackSources && approx < bucket.items[rankTopFeedbackSources-1].sim-rankApproxMargin {
			continue
		}
		sim := db.CosineSimilarity(target.raw, source.raw)
		if sim < rankSimilarityFloor {
			continue
		}
		bucket.add(rankCandidate{
			sim:          sim,
			contribution: sim * source.decayWeight,
		})
	}

	return positive.mean() - negative.mean()
}

func rankClamp(value float64) float64 {
	if value > 1 {
		return 1
	}
	if value < -1 {
		return -1
	}
	return value
}
