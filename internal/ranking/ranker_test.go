package ranking

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

var _ model.ScoreRecomputer = (*Ranker)(nil)

func TestRankerExplicitVoteTopicAndEmbeddingAffinityAndFutureDateClamp(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)

	feedOne := rankerTestSeedFeed(t, ctx, d, "https://example.com/one.xml", "Feed One")
	feedTwo := rankerTestSeedFeed(t, ctx, d, "https://example.com/two.xml", "Feed Two")
	feedThree := rankerTestSeedFeed(t, ctx, d, "https://example.com/three.xml", "Feed Three")

	now := time.Now().UTC()

	clusterA1 := rankerTestSeedArticle(t, ctx, d, feedOne, "cluster-a1", "Cluster article one", now.Add(-1*time.Hour), false)
	clusterA2 := rankerTestSeedArticle(t, ctx, d, feedTwo, "cluster-a2", "Cluster article two", now.Add(-90*time.Minute), false)
	clusterID := rankerTestSeedCluster(t, ctx, d, "Downvoted story", 2, clusterA1, clusterA2)
	rankerTestSeedFeedback(t, ctx, d, "cluster", clusterID, -1)

	articleNeg := rankerTestSeedArticle(t, ctx, d, feedThree, "article-neg", "Downvoted article", now.Add(-3*time.Hour), false)
	rankerTestSeedFeedback(t, ctx, d, "article", articleNeg, -1)

	topicTarget := rankerTestSeedArticle(t, ctx, d, feedOne, "topic-target", "Topic target", now.Add(-4*time.Hour), false)
	topicNeighbor := rankerTestSeedArticle(t, ctx, d, feedTwo, "topic-neighbor", "Topic neighbor", now.Add(-5*time.Hour), false)
	unrelated := rankerTestSeedArticle(t, ctx, d, feedThree, "unrelated", "Unrelated article", now.Add(-6*time.Hour), false)

	topicID := rankerTestSeedTopic(t, ctx, d, "downvoted-topic", "Downvoted topic")
	rankerTestSeedArticleTopic(t, ctx, d, topicTarget, topicID, 1.0)
	rankerTestSeedFeedback(t, ctx, d, "topic", topicID, -1)

	baseVector := make([]float32, 8)
	baseVector[0] = 1
	orthogonalVector := make([]float32, 8)
	orthogonalVector[1] = 1
	rankerTestSeedEmbedding(t, ctx, d, topicTarget, "emb-test", baseVector)
	rankerTestSeedEmbedding(t, ctx, d, topicNeighbor, "emb-test", baseVector)
	rankerTestSeedEmbedding(t, ctx, d, unrelated, "emb-test", orthogonalVector)
	rankerTestSeedFeedback(t, ctx, d, "article", topicNeighbor, -1)

	positive := rankerTestSeedArticle(t, ctx, d, feedOne, "positive", "Liked article", now.Add(-7*time.Hour), false)
	rankerTestSeedFeedback(t, ctx, d, "article", positive, 1)

	neutral := rankerTestSeedArticle(t, ctx, d, feedTwo, "neutral", "Neutral article", now.Add(-8*time.Hour), false)

	future := rankerTestSeedArticle(t, ctx, d, feedThree, "future", "Future article", now.Add(2*time.Hour), false)
	readRecent := rankerTestSeedArticle(t, ctx, d, feedOne, "read-recent", "Read article", now.Add(-9*time.Hour), true)
	oldUnread := rankerTestSeedArticle(t, ctx, d, feedTwo, "old-unread", "Old article", now.Add(-40*24*time.Hour), false)

	ranker := NewRanker(d, "emb-test", -0.35)
	if err := ranker.RecomputeRecent(ctx); err != nil {
		t.Fatalf("RecomputeRecent: %v", err)
	}

	t.Run("explicit cluster vote dims every member and leaves it unread", func(t *testing.T) {
		for _, id := range []int64{clusterA1, clusterA2} {
			affinity, dimmed, ok := rankerTestScore(t, ctx, d, id)
			if !ok {
				t.Fatalf("article %d has no article_scores row", id)
			}
			if math.Abs(float64(affinity)+1) > 1e-6 {
				t.Errorf("article %d affinity = %v, want -1", id, affinity)
			}
			if !dimmed {
				t.Errorf("article %d is_dimmed = false, want true", id)
			}
			if rankerTestIsRead(t, ctx, d, id) {
				t.Errorf("article %d is_read = true, want false (dimming must not mark read)", id)
			}
		}
	})

	t.Run("explicit article vote dims the article", func(t *testing.T) {
		affinity, dimmed, ok := rankerTestScore(t, ctx, d, articleNeg)
		if !ok {
			t.Fatal("downvoted article has no article_scores row")
		}
		if math.Abs(float64(affinity)+1) > 1e-6 {
			t.Errorf("affinity = %v, want -1", affinity)
		}
		if !dimmed {
			t.Error("is_dimmed = false, want true")
		}
	})

	t.Run("topic vote plus similar negative neighbor drives affinity negative", func(t *testing.T) {
		affinity, dimmed, ok := rankerTestScore(t, ctx, d, topicTarget)
		if !ok {
			t.Fatal("topic target has no article_scores row")
		}
		if affinity > -0.35 {
			t.Errorf("affinity = %v, want <= -0.35", affinity)
		}
		if affinity > -0.9 {
			t.Errorf("affinity = %v, want both topic (-0.55) and embedding (-0.45) contributions", affinity)
		}
		if !dimmed {
			t.Error("is_dimmed = false, want true")
		}

		unrelatedAffinity, unrelatedDimmed, ok := rankerTestScore(t, ctx, d, unrelated)
		if !ok {
			t.Fatal("unrelated article has no article_scores row")
		}
		if math.Abs(float64(unrelatedAffinity)) > 1e-6 {
			t.Errorf("unrelated affinity = %v, want ~0", unrelatedAffinity)
		}
		if unrelatedDimmed {
			t.Error("unrelated is_dimmed = true, want false")
		}
	})

	t.Run("explicit positive vote is not dimmed", func(t *testing.T) {
		affinity, dimmed, ok := rankerTestScore(t, ctx, d, positive)
		if !ok {
			t.Fatal("liked article has no article_scores row")
		}
		if math.Abs(float64(affinity)-1) > 1e-6 {
			t.Errorf("affinity = %v, want 1", affinity)
		}
		if dimmed {
			t.Error("is_dimmed = true, want false")
		}
	})

	t.Run("no feedback gives zero affinity", func(t *testing.T) {
		affinity, dimmed, ok := rankerTestScore(t, ctx, d, neutral)
		if !ok {
			t.Fatal("neutral article has no article_scores row")
		}
		if math.Abs(float64(affinity)) > 1e-6 {
			t.Errorf("affinity = %v, want 0", affinity)
		}
		if dimmed {
			t.Error("is_dimmed = true, want false")
		}
	})

	t.Run("future published date is still scored", func(t *testing.T) {
		if _, _, ok := rankerTestScore(t, ctx, d, future); !ok {
			t.Error("future-dated unread article has no article_scores row")
		}
	})

	t.Run("rank score formula clamps future age and counts feeds", func(t *testing.T) {
		if got := ranker.ComputeRankScore(0, -5, 1); math.Abs(got-1.0) > 1e-9 {
			t.Errorf("ComputeRankScore(0, -5, 1) = %v, want 1.0", got)
		}
		multi := ranker.ComputeRankScore(0, 10, 4)
		single := ranker.ComputeRankScore(0, 10, 1)
		if want := 0.35 * math.Log(4); math.Abs((multi-single)-want) > 1e-9 {
			t.Errorf("multi-feed delta = %v, want %v", multi-single, want)
		}
		if got := ranker.ComputeRankScore(0.5, 0, 1); math.Abs(got-2.0) > 1e-9 {
			t.Errorf("ComputeRankScore(0.5, 0, 1) = %v, want 2.0", got)
		}
	})

	t.Run("scores cover only unread recent articles and never touch read state", func(t *testing.T) {
		var scoreCount, targetCount int
		if err := d.QueryRow(ctx, `SELECT count(*) FROM article_scores`).Scan(&scoreCount); err != nil {
			t.Fatalf("count article_scores: %v", err)
		}
		if err := d.QueryRow(ctx, `
			SELECT count(*) FROM articles
			WHERE NOT is_read AND published_at >= ?`,
			db.FormatTime(now.Add(-30*24*time.Hour))).Scan(&targetCount); err != nil {
			t.Fatalf("count ranking targets: %v", err)
		}
		if scoreCount != targetCount {
			t.Errorf("article_scores rows = %d, want %d", scoreCount, targetCount)
		}
		if scoreCount != 9 {
			t.Errorf("article_scores rows = %d, want 9", scoreCount)
		}

		for _, id := range []int64{readRecent, oldUnread} {
			if _, _, ok := rankerTestScore(t, ctx, d, id); ok {
				t.Errorf("article %d has an article_scores row but is outside the target set", id)
			}
		}

		var readCount int
		if err := d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE is_read`).Scan(&readCount); err != nil {
			t.Fatalf("count read articles: %v", err)
		}
		if readCount != 1 {
			t.Errorf("read article count = %d, want 1 (RecomputeRecent must not mark anything read)", readCount)
		}
		if rankerTestIsRead(t, ctx, d, articleNeg) {
			t.Error("downvoted article became read, want unread")
		}
	})
}

func rankerTestSeedFeed(t *testing.T, ctx context.Context, d *db.DB, url, title string) int64 {
	t.Helper()
	var id int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('rss', ?, ?) RETURNING id`,
		url, title).Scan(&id); err != nil {
		t.Fatalf("seed feed %q: %v", title, err)
	}
	return id
}

func rankerTestSeedArticle(t *testing.T, ctx context.Context, d *db.DB, feedID int64, guid, title string, publishedAt time.Time, isRead bool) int64 {
	t.Helper()
	var id int64
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, content_text, published_at, is_read)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		RETURNING id`,
		feedID, guid, "https://example.com/"+guid, title, strings.ToLower(title)+" body", db.FormatTime(publishedAt), isRead).Scan(&id); err != nil {
		t.Fatalf("seed article %q: %v", title, err)
	}
	return id
}

func rankerTestSeedCluster(t *testing.T, ctx context.Context, d *db.DB, headline string, distinctFeedCount int, articleIDs ...int64) int64 {
	t.Helper()
	var id int64
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO story_clusters (headline, first_published_at, last_published_at, article_count, distinct_feed_count)
		VALUES (?, ?, ?, ?, ?)
		RETURNING id`,
		headline, db.Now(), db.Now(), len(articleIDs), distinctFeedCount).Scan(&id); err != nil {
		t.Fatalf("seed cluster %q: %v", headline, err)
	}
	for _, articleID := range articleIDs {
		if _, err := d.Exec(ctx,
			`INSERT INTO story_cluster_articles (cluster_id, article_id) VALUES (?, ?)`, id, articleID); err != nil {
			t.Fatalf("seed cluster member %d: %v", articleID, err)
		}
	}
	return id
}

func rankerTestSeedEmbedding(t *testing.T, ctx context.Context, d *db.DB, articleID int64, modelName string, vector []float32) {
	t.Helper()
	if _, err := d.Exec(ctx, `
		INSERT INTO article_embeddings (article_id, model, dims, embedding)
		VALUES (?, ?, ?, ?)`,
		articleID, modelName, len(vector), db.EncodeVector(vector)); err != nil {
		t.Fatalf("seed embedding for article %d: %v", articleID, err)
	}
}

func rankerTestSeedTopic(t *testing.T, ctx context.Context, d *db.DB, slug, name string) int64 {
	t.Helper()
	var id int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO topics (slug, name, description) VALUES (?, ?, ?) RETURNING id`,
		slug, name, name+" description").Scan(&id); err != nil {
		t.Fatalf("seed topic %q: %v", slug, err)
	}
	return id
}

func rankerTestSeedArticleTopic(t *testing.T, ctx context.Context, d *db.DB, articleID, topicID int64, confidence float64) {
	t.Helper()
	if _, err := d.Exec(ctx,
		`INSERT INTO article_topics (article_id, topic_id, confidence) VALUES (?, ?, ?)`,
		articleID, topicID, confidence); err != nil {
		t.Fatalf("seed article topic: %v", err)
	}
}

func rankerTestSeedFeedback(t *testing.T, ctx context.Context, d *db.DB, targetType string, targetID int64, value int16) {
	t.Helper()
	if _, err := d.Exec(ctx,
		`INSERT INTO feedback (target_type, target_id, value) VALUES (?, ?, ?)`,
		targetType, targetID, value); err != nil {
		t.Fatalf("seed feedback %s/%d: %v", targetType, targetID, err)
	}
}

func rankerTestScore(t *testing.T, ctx context.Context, d *db.DB, articleID int64) (float32, bool, bool) {
	t.Helper()
	var affinity float32
	var dimmed bool
	err := d.QueryRow(ctx,
		`SELECT affinity_score, is_dimmed FROM article_scores WHERE article_id = ?`, articleID).
		Scan(&affinity, &dimmed)
	if errors.Is(err, db.ErrNoRows) {
		return 0, false, false
	}
	if err != nil {
		t.Fatalf("read article_scores for %d: %v", articleID, err)
	}
	return affinity, dimmed, true
}

func rankerTestIsRead(t *testing.T, ctx context.Context, d *db.DB, articleID int64) bool {
	t.Helper()
	var isRead bool
	if err := d.QueryRow(ctx, `SELECT is_read FROM articles WHERE id = ?`, articleID).Scan(&isRead); err != nil {
		t.Fatalf("read is_read for %d: %v", articleID, err)
	}
	return isRead
}

// TestRankerRecomputeRecentSkipsManualFeedArticles proves the attention
// firewall never scores read-it-later bookmarks.
func TestRankerRecomputeRecentSkipsManualFeedArticles(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)

	rssFeed := rankerTestSeedFeed(t, ctx, d, "https://example.com/rss.xml", "RSS Feed")
	var manualFeedID int64
	if err := d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'manual'`).Scan(&manualFeedID); err != nil {
		t.Fatalf("load manual system feed: %v", err)
	}

	now := time.Now().UTC()
	rssID := rankerTestSeedArticle(t, ctx, d, rssFeed, "rss-article", "RSS article", now.Add(-time.Hour), false)
	manualID := rankerTestSeedArticle(t, ctx, d, manualFeedID, "manual-article", "Saved manual article", now.Add(-2*time.Hour), false)

	ranker := NewRanker(d, "emb-test", -0.35)
	if err := ranker.RecomputeRecent(ctx); err != nil {
		t.Fatalf("RecomputeRecent: %v", err)
	}

	if _, _, ok := rankerTestScore(t, ctx, d, rssID); !ok {
		t.Error("RSS article has no article_scores row")
	}
	if _, _, ok := rankerTestScore(t, ctx, d, manualID); ok {
		t.Error("manual article has an article_scores row, want it skipped")
	}
}

func TestRankerComputeRankScoreWithSocialAndFollowedSharerCounts(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	ranker := NewRanker(d, "emb-test", -0.35)

	base := ranker.ComputeRankScore(0.4, 12, 2)
	if got := ranker.ComputeRankScoreWithSocial(0.4, 12, 2, 0); math.Abs(got-base) > 1e-9 {
		t.Errorf("ComputeRankScoreWithSocial(..., 0) = %v, want %v", got, base)
	}
	if got := ranker.ComputeRankScoreWithSocial(0.4, 12, 2, -3); math.Abs(got-base) > 1e-9 {
		t.Errorf("ComputeRankScoreWithSocial(..., -3) = %v, want %v", got, base)
	}
	boost3 := ranker.ComputeRankScoreWithSocial(0.4, 12, 2, 3)
	want3 := base + 0.25*math.Log1p(3)
	if math.Abs(boost3-want3) > 1e-9 {
		t.Errorf("ComputeRankScoreWithSocial(..., 3) = %v, want %v", boost3, want3)
	}

	rssFeed := rankerTestSeedFeed(t, ctx, d, "https://example.com/s.xml", "RSS Feed")
	var socialFeedID int64
	if err := d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'social'`).Scan(&socialFeedID); err != nil {
		t.Fatalf("load social system feed: %v", err)
	}
	now := time.Now().UTC()
	art1 := rankerTestSeedArticle(t, ctx, d, rssFeed, "rss-1", "RSS 1", now.Add(-time.Hour), false)
	art2 := rankerTestSeedArticle(t, ctx, d, socialFeedID, "soc-1", "Social 1", now.Add(-time.Hour), false)

	// Seed 2 followed non-muted accounts, 1 followed muted, 1 unfollowed.
	if _, err := d.Exec(ctx, `
		INSERT INTO social_accounts (id, platform, remote_id, handle, is_followed, muted) VALUES
		(1, 'bluesky', 'did:1', 'f1.bsky.social', 1, 0),
		(2, 'bluesky', 'did:2', 'f2.bsky.social', 1, 0),
		(3, 'bluesky', 'did:3', 'muted.bsky.social', 1, 1),
		(4, 'bluesky', 'did:4', 'net.bsky.social', 0, 0)`); err != nil {
		t.Fatalf("seed social accounts: %v", err)
	}
	if _, err := d.Exec(ctx, `
		INSERT INTO social_posts (id, platform, remote_id, author_id, post_url, text, posted_at) VALUES
		(10, 'bluesky', 'p10', 1, 'https://bsky.app/profile/f1/post/10', 'first', ?),
		(11, 'bluesky', 'p11', 1, 'https://bsky.app/profile/f1/post/11', 'same author second post', ?),
		(12, 'bluesky', 'p12', 2, 'https://bsky.app/profile/f2/post/12', 'second author', ?),
		(13, 'bluesky', 'p13', 3, 'https://bsky.app/profile/muted/post/13', 'muted author', ?),
		(14, 'bluesky', 'p14', 4, 'https://bsky.app/profile/net/post/14', 'unfollowed author', ?)`,
		db.FormatTime(now), db.FormatTime(now), db.FormatTime(now), db.FormatTime(now), db.FormatTime(now)); err != nil {
		t.Fatalf("seed social posts: %v", err)
	}
	if _, err := d.Exec(ctx, `
		INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind) VALUES
		(10, ?, 'https://example.com/rss-1', 'link'),
		(11, ?, 'https://example.com/rss-1', 'link'),
		(12, ?, 'https://example.com/rss-1', 'link'),
		(13, ?, 'https://example.com/rss-1', 'link'),
		(14, ?, 'https://example.com/rss-1', 'link')`,
		art1, art1, art1, art1, art1); err != nil {
		t.Fatalf("seed attachments: %v", err)
	}

	counts, err := ranker.FollowedSharerCounts(ctx, []int64{art1, art2})
	if err != nil {
		t.Fatalf("FollowedSharerCounts: %v", err)
	}
	if counts[art1] != 2 || counts[art2] != 0 {
		t.Errorf("FollowedSharerCounts = %v, want art1=2 art2=0", counts)
	}
	if err := ranker.RecomputeRecent(ctx); err != nil {
		t.Fatalf("RecomputeRecent: %v", err)
	}
	if _, _, ok := rankerTestScore(t, ctx, d, art2); !ok {
		t.Error("kind='social' article has no article_scores row, want it scored")
	}
}

func referenceRankEmbedScore(target []float32, sources []rankFeedbackSource, now time.Time) float64 {
	if len(target) == 0 {
		return 0
	}
	var positive, negative []rankCandidate
	for _, source := range sources {
		if len(source.vector) != len(target) {
			continue
		}
		sim := db.CosineSimilarity(target, source.vector)
		if sim < rankSimilarityFloor {
			continue
		}
		ageDays := now.Sub(source.createdAt).Hours() / 24
		if ageDays < 0 {
			ageDays = 0
		}
		candidate := rankCandidate{
			sim:          sim,
			contribution: sim * math.Exp(-ageDays/rankFeedbackHalfLifeDays),
		}
		if source.value > 0 {
			positive = append(positive, candidate)
		} else {
			negative = append(negative, candidate)
		}
	}
	sort.Slice(positive, func(i, j int) bool { return positive[i].sim > positive[j].sim })
	sort.Slice(negative, func(i, j int) bool { return negative[i].sim > negative[j].sim })
	mean := func(cs []rankCandidate) float64 {
		n := len(cs)
		if n > rankTopFeedbackSources {
			n = rankTopFeedbackSources
		}
		if n == 0 {
			return 0
		}
		sum := 0.0
		for i := 0; i < n; i++ {
			sum += cs[i].contribution
		}
		return sum / float64(n)
	}
	return mean(positive) - mean(negative)
}

func TestRankEmbedScoreMatchesCosineReference(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	const dims = 128

	randVec := func(scale float64) []float32 {
		v := make([]float32, dims)
		for i := range v {
			v[i] = float32(rng.NormFloat64() * scale)
		}
		return v
	}

	base := randVec(3.5)
	mixWithBase := func(weight, scale float64) []float32 {
		v := randVec(1.0)
		for i := range v {
			v[i] = float32((weight*float64(base[i])/3.5 + (1-weight)*float64(v[i])) * scale)
		}
		return v
	}

	sources := []rankFeedbackSource{
		{value: 1, createdAt: now.Add(-10 * 24 * time.Hour), vector: mixWithBase(0.95, 5.0)},
		{value: 1, createdAt: now.Add(-45 * 24 * time.Hour), vector: mixWithBase(0.85, 0.2)},
		{value: 1, createdAt: now.Add(2 * 24 * time.Hour), vector: mixWithBase(0.80, 10.0)},
		{value: 1, createdAt: now.Add(-5 * 24 * time.Hour), vector: mixWithBase(0.75, 1.5)},
		{value: -1, createdAt: now.Add(-20 * 24 * time.Hour), vector: mixWithBase(0.90, 4.0)},
		{value: -1, createdAt: now.Add(-60 * 24 * time.Hour), vector: mixWithBase(0.70, 0.3)},
		{value: -1, createdAt: now.Add(-15 * 24 * time.Hour), vector: randVec(1.0)},
		{value: 1, createdAt: now.Add(-1 * 24 * time.Hour), vector: make([]float32, dims)}, // zero
		{value: -1, createdAt: now.Add(-1 * 24 * time.Hour), vector: []float32{1, 2, 3}},  // mismatched
		{value: 1, createdAt: now.Add(-1 * 24 * time.Hour), vector: []float32{float32(math.NaN())}},
	}
	nanVec := make([]float32, dims)
	nanVec[0] = float32(math.NaN())
	infVec := make([]float32, dims)
	infVec[0] = float32(math.Inf(1))
	sources = append(sources,
		rankFeedbackSource{value: 1, createdAt: now.Add(-1 * 24 * time.Hour), vector: nanVec},
		rankFeedbackSource{value: -1, createdAt: now.Add(-1 * 24 * time.Hour), vector: infVec},
	)

	targets := [][]float32{
		base,
		mixWithBase(0.92, 0.05),
		randVec(2.0),
	}
	for i, target := range targets {
		want := referenceRankEmbedScore(target, sources, now)
		got := rankEmbedScore(target, sources, now)
		if diff := math.Abs(got - want); diff > 1e-6 {
			t.Errorf("target %d: rankEmbedScore = %.9f, reference = %.9f (diff %.9e > 1e-6)",
				i, got, want, diff)
		}
	}

	// Degenerate targets must score 0.
	for name, target := range map[string][]float32{
		"nil":  nil,
		"zero": make([]float32, dims),
		"NaN":  nanVec,
		"Inf":  infVec,
	} {
		if got := rankEmbedScore(target, sources, now); got != 0 {
			t.Errorf("%s target: rankEmbedScore = %v, want 0", name, got)
		}
	}
}

func TestRankEmbedScoreCutoffBoundaryExactCosine(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	t.Run("just below cutoff excluded", func(t *testing.T) {
		target := []float32{1, 0}
		sourceVec := []float32{1, 1.5184812}
		if sim := db.CosineSimilarity(target, sourceVec); sim >= rankSimilarityFloor {
			t.Fatalf("expected exact cosine < %v, got %.12f", rankSimilarityFloor, sim)
		}
		sources := []rankFeedbackSource{
			{value: 1, createdAt: now, vector: sourceVec},
		}
		if got := rankEmbedScore(target, sources, now); got != 0 {
			t.Errorf("rankEmbedScore = %.12f, want 0 (exact cosine below cutoff)", got)
		}
	})

	t.Run("just above cutoff included", func(t *testing.T) {
		target := []float32{1, 1}
		sourceVec := []float32{0.13, -0.026763175}
		want := db.CosineSimilarity(target, sourceVec)
		if want < rankSimilarityFloor {
			t.Fatalf("expected exact cosine >= %v, got %.12f", rankSimilarityFloor, want)
		}
		sources := []rankFeedbackSource{
			{value: 1, createdAt: now, vector: sourceVec},
		}
		got := rankEmbedScore(target, sources, now)
		if got == 0 {
			t.Fatalf("rankEmbedScore = 0, want %.12f (exact cosine above cutoff)", want)
		}
		if math.Abs(got-want) > 1e-12 {
			t.Errorf("rankEmbedScore = %.12f, want %.12f", got, want)
		}
	})
}

func TestRankEmbedScoreRoundedTieKeepsClosestVotes(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	target := []float32{1, 0}

	// Put the 180-day-old farthest vote first so rounded float32 dot-product ties
	// would keep it and drop a closer fresh vote.
	sources := []rankFeedbackSource{
		{value: -1, createdAt: now.Add(-180 * 24 * time.Hour), vector: []float32{1, 0.00023}},
		{value: -1, createdAt: now, vector: []float32{1, 0.0001}},
		{value: -1, createdAt: now, vector: []float32{1, 0.00018}},
		{value: -1, createdAt: now, vector: []float32{1, 0.00021}},
	}

	want := -(db.CosineSimilarity(target, sources[1].vector) +
		db.CosineSimilarity(target, sources[2].vector) +
		db.CosineSimilarity(target, sources[3].vector)) / 3.0
	got := rankEmbedScore(target, sources, now)
	if math.Abs(got-want) > 1e-12 {
		t.Errorf("rankEmbedScore = %.12f, want %.12f (3 closest fresh votes kept, 180d vote dropped)", got, want)
	}
	if ref := referenceRankEmbedScore(target, sources, now); math.Abs(got-ref) > 1e-12 {
		t.Errorf("rankEmbedScore = %.12f, reference = %.12f", got, ref)
	}
}

func TestRankerRecomputeRecentSkipsDegenerateVectors(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	feedID := rankerTestSeedFeed(t, ctx, d, "https://example.com/deg.xml", "Degenerate Feed")
	now := time.Now().UTC()

	zeroArt := rankerTestSeedArticle(t, ctx, d, feedID, "zero", "Zero vector", now.Add(-time.Hour), false)
	nanArt := rankerTestSeedArticle(t, ctx, d, feedID, "nan", "NaN vector", now.Add(-2*time.Hour), false)
	infArt := rankerTestSeedArticle(t, ctx, d, feedID, "inf", "Inf vector", now.Add(-3*time.Hour), false)
	votedBad := rankerTestSeedArticle(t, ctx, d, feedID, "voted-bad", "Voted bad", now.Add(-4*time.Hour), true)

	rankerTestSeedEmbedding(t, ctx, d, zeroArt, "emb-deg", []float32{0, 0, 0, 0})
	rankerTestSeedEmbedding(t, ctx, d, nanArt, "emb-deg", []float32{float32(math.NaN()), 1, 0, 0})
	rankerTestSeedEmbedding(t, ctx, d, infArt, "emb-deg", []float32{float32(math.Inf(1)), 1, 0, 0})
	rankerTestSeedEmbedding(t, ctx, d, votedBad, "emb-deg", []float32{float32(math.NaN()), 1, 0, 0})
	rankerTestSeedFeedback(t, ctx, d, "article", votedBad, 1)

	ranker := NewRanker(d, "emb-deg", -0.35)
	if err := ranker.RecomputeRecent(ctx); err != nil {
		t.Fatalf("RecomputeRecent: %v", err)
	}
	for _, id := range []int64{zeroArt, nanArt, infArt} {
		affinity, dimmed, ok := rankerTestScore(t, ctx, d, id)
		if !ok {
			t.Fatalf("article %d has no score row", id)
		}
		if affinity != 0 || dimmed {
			t.Errorf("article %d = (affinity=%v, dimmed=%v), want (0, false)", id, affinity, dimmed)
		}
	}
}

func BenchmarkRecomputeRecent(b *testing.B) {
	const (
		unreadCount = 4000
		voteCount   = 500
		dims        = 1024
		embedModel  = "bench-model"
	)

	ctx := context.Background()
	dbPath := filepath.Join(b.TempDir(), "bench.db")
	d, err := db.Open(ctx, dbPath)
	if err != nil {
		b.Fatalf("open bench database: %v", err)
	}
	b.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d); err != nil {
		b.Fatalf("migrate bench database: %v", err)
	}

	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://example.com/bench.xml', 'Bench Feed') RETURNING id`).Scan(&feedID); err != nil {
		b.Fatalf("seed feed: %v", err)
	}

	rng := rand.New(rand.NewSource(42))
	vec := make([]float32, dims)
	fillVec := func() []byte {
		for i := range vec {
			vec[i] = float32(rng.NormFloat64())
		}
		return db.EncodeVector(vec)
	}

	now := time.Now().UTC()
	tx, err := d.Begin(ctx)
	if err != nil {
		b.Fatalf("begin seed tx: %v", err)
	}
	artStmt, err := tx.Prepare(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, content_text, published_at, is_read)
		VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare article insert: %v", err)
	}
	embStmt, err := tx.Prepare(ctx, `
		INSERT INTO article_embeddings (article_id, model, dims, embedding)
		VALUES (?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare embedding insert: %v", err)
	}
	fbStmt, err := tx.Prepare(ctx, `
		INSERT INTO feedback (target_type, target_id, value, created_at)
		VALUES ('article', ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare feedback insert: %v", err)
	}

	for i := 0; i < unreadCount; i++ {
		guid := fmt.Sprintf("unread-%d", i)
		pub := db.FormatTime(now.Add(-time.Duration(i%720) * time.Minute))
		res, err := artStmt.ExecContext(ctx, feedID, guid, "https://example.com/"+guid, guid, "body", pub, false)
		if err != nil {
			b.Fatalf("insert unread article %d: %v", i, err)
		}
		articleID, err := res.LastInsertId()
		if err != nil {
			b.Fatalf("unread article id %d: %v", i, err)
		}
		if _, err := embStmt.ExecContext(ctx, articleID, embedModel, dims, fillVec()); err != nil {
			b.Fatalf("insert unread embedding %d: %v", i, err)
		}
	}

	for i := 0; i < voteCount; i++ {
		guid := fmt.Sprintf("voted-%d", i)
		pub := db.FormatTime(now.Add(-time.Duration(i+1000) * time.Minute))
		res, err := artStmt.ExecContext(ctx, feedID, guid, "https://example.com/"+guid, guid, "body", pub, true)
		if err != nil {
			b.Fatalf("insert voted article %d: %v", i, err)
		}
		articleID, err := res.LastInsertId()
		if err != nil {
			b.Fatalf("voted article id %d: %v", i, err)
		}
		if _, err := embStmt.ExecContext(ctx, articleID, embedModel, dims, fillVec()); err != nil {
			b.Fatalf("insert voted embedding %d: %v", i, err)
		}
		val := int16(1)
		if i%2 == 1 {
			val = -1
		}
		fbAt := db.FormatTime(now.Add(-time.Duration(i%90) * 24 * time.Hour))
		if _, err := fbStmt.ExecContext(ctx, articleID, val, fbAt); err != nil {
			b.Fatalf("insert feedback %d: %v", i, err)
		}
	}

	_ = artStmt.Close()
	_ = embStmt.Close()
	_ = fbStmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit seed tx: %v", err)
	}

	ranker := NewRanker(d, embedModel, -0.35)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ranker.RecomputeRecent(ctx); err != nil {
			b.Fatalf("RecomputeRecent: %v", err)
		}
	}
}
