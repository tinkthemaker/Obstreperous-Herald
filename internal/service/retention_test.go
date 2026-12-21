package service_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

func retentionSeedFeed(t *testing.T, d *db.DB, url, title, kind string) int64 {
	t.Helper()
	return insertID(t, d,
		`INSERT INTO feeds (kind, url, title) VALUES (?, ?, ?) RETURNING id`,
		kind, url, title)
}

func retentionSeedEmbedding(t *testing.T, d *db.DB, articleID int64, model string, vec []float32) {
	t.Helper()
	execSeed(t, d, `
		INSERT INTO article_embeddings (article_id, model, dims, embedding)
		VALUES (?, ?, ?, ?)`,
		articleID, model, len(vec), db.EncodeVector(vec))
}

func retentionSeedAccount(t *testing.T, d *db.DB, remoteID string, followed, muted bool) int64 {
	t.Helper()
	return insertID(t, d, `
		INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted)
		VALUES ('bluesky', ?, ?, ?, ?) RETURNING id`,
		remoteID, remoteID+".bsky.social", followed, muted)
}

func retentionSeedPost(t *testing.T, d *db.DB, accountID int64, remoteID string, posted time.Time) int64 {
	t.Helper()
	return insertID(t, d, `
		INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, posted_at)
		VALUES ('bluesky', ?, ?, ?, ?, ?) RETURNING id`,
		remoteID, accountID, "https://bsky.app/profile/test/post/"+remoteID,
		"post "+remoteID, db.FormatTime(posted))
}

func retentionAttachArticle(t *testing.T, d *db.DB, postID, articleID int64) {
	t.Helper()
	execSeed(t, d, `
		INSERT INTO social_post_attachments (social_post_id, article_id, match_kind)
		VALUES (?, ?, 'link')`, postID, articleID)
}

func retentionAttachCluster(t *testing.T, d *db.DB, postID, clusterID int64) {
	t.Helper()
	execSeed(t, d, `
		INSERT INTO social_post_attachments (social_post_id, cluster_id, match_kind)
		VALUES (?, ?, 'link')`, postID, clusterID)
}

func retentionAttachBoth(t *testing.T, d *db.DB, postID, articleID, clusterID int64) {
	t.Helper()
	execSeed(t, d, `
		INSERT INTO social_post_attachments (social_post_id, article_id, cluster_id, match_kind)
		VALUES (?, ?, ?, 'link')`, postID, articleID, clusterID)
}

func retentionCount(t *testing.T, d *db.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count query: %v\nSQL: %s", err, query)
	}
	return n
}

func retentionExists(t *testing.T, d *db.DB, table string, id int64) bool {
	t.Helper()
	return retentionCount(t, d, "SELECT count(*) FROM "+table+" WHERE id = ?", id) == 1
}

func retentionCheckFTSIntegrity(t *testing.T, d *db.DB) {
	t.Helper()
	execSeed(t, d, `INSERT INTO articles_fts(articles_fts) VALUES('integrity-check')`)
}

func TestRetentionPruneRejectsNegativeLimits(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)

	cases := []service.PruneOptions{
		{ArticleDays: -1},
		{UnreadArticleDays: -1},
		{SocialDays: -1},
	}
	for i, opts := range cases {
		if _, err := svc.Prune(ctx, opts); !errors.Is(err, service.ErrInvalidInput) {
			t.Fatalf("case %d: Prune(%+v) error = %v, want ErrInvalidInput", i, opts, err)
		}
	}
}

func TestRetentionPruneProtectsSavedManualUnreadAndRecentArticles(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)
	recent := now.Add(-5 * 24 * time.Hour)

	feedID := retentionSeedFeed(t, d, "https://example.com/retention-rss.xml", "Retention RSS", "rss")
	manualID := retentionSeedFeed(t, d, "edition://retention-manual", "Manual", "manual")

	readOld := seedArticle(t, d, feedID, articleSpec{Title: "read-old", PublishedAt: old, IsRead: true})
	unreadOld := seedArticle(t, d, feedID, articleSpec{Title: "unread-old", PublishedAt: old})
	savedReadOld := seedArticle(t, d, feedID, articleSpec{Title: "saved-read-old", PublishedAt: old, IsRead: true, IsSaved: true})
	manualReadOld := seedArticle(t, d, manualID, articleSpec{Title: "manual-read-old", PublishedAt: old, IsRead: true})
	manualUnreadOld := seedArticle(t, d, manualID, articleSpec{Title: "manual-unread-old", PublishedAt: old})
	savedUnreadOld := seedArticle(t, d, feedID, articleSpec{Title: "saved-unread-old", PublishedAt: old, IsSaved: true})
	recentRead := seedArticle(t, d, feedID, articleSpec{Title: "recent-read", PublishedAt: recent, IsRead: true})

	res, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.DryRun {
		t.Error("DryRun = true, want false")
	}
	if res.ArticlesDeleted != 1 || res.ReadArticlesDeleted != 1 || res.UnreadArticlesDeleted != 0 {
		t.Fatalf("article counts = %+v, want 1 read deleted", res)
	}
	if retentionExists(t, d, "articles", readOld) {
		t.Error("old read RSS article was not deleted")
	}
	for name, id := range map[string]int64{
		"unread-old":        unreadOld,
		"saved-read-old":    savedReadOld,
		"manual-read-old":   manualReadOld,
		"manual-unread-old": manualUnreadOld,
		"saved-unread-old":  savedUnreadOld,
		"recent-read":       recentRead,
	} {
		if !retentionExists(t, d, "articles", id) {
			t.Errorf("%s article was deleted, want preserved", name)
		}
	}

	// Unread retention prunes old unread RSS articles but never saved or
	// manual-feed articles.
	res, err = svc.Prune(ctx, service.PruneOptions{UnreadArticleDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune unread: %v", err)
	}
	if res.ArticlesDeleted != 1 || res.ReadArticlesDeleted != 0 || res.UnreadArticlesDeleted != 1 {
		t.Fatalf("unread counts = %+v, want 1 unread deleted", res)
	}
	if retentionExists(t, d, "articles", unreadOld) {
		t.Error("old unread RSS article was not deleted")
	}
	for name, id := range map[string]int64{
		"saved-read-old":    savedReadOld,
		"manual-read-old":   manualReadOld,
		"manual-unread-old": manualUnreadOld,
		"saved-unread-old":  savedUnreadOld,
		"recent-read":       recentRead,
	} {
		if !retentionExists(t, d, "articles", id) {
			t.Errorf("%s article was deleted, want preserved", name)
		}
	}
}

func TestRetentionPruneKeepsFTSAndEmbeddingStatsAndVectorIndexConsistent(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)
	recent := now.Add(-24 * time.Hour)

	feedID := retentionSeedFeed(t, d, "https://example.com/fts-feed.xml", "FTS Feed", "rss")
	pruned := seedArticle(t, d, feedID, articleSpec{
		Title: "zephyrpruned headline", ContentText: "unique zephyrprunedword body",
		PublishedAt: old, IsRead: true,
	})
	kept := seedArticle(t, d, feedID, articleSpec{
		Title: "zephyrkept headline", ContentText: "unique zephyrkeptword body",
		PublishedAt: old, IsRead: true, IsSaved: true,
	})
	recentArticle := seedArticle(t, d, feedID, articleSpec{
		Title: "fresh headline", ContentText: "fresh text", PublishedAt: recent, IsRead: true,
	})

	retentionSeedEmbedding(t, d, pruned, "model-one", []float32{1, 0})
	retentionSeedEmbedding(t, d, pruned, "model-two", []float32{1, 0})
	retentionSeedEmbedding(t, d, kept, "model-one", []float32{0, 1})
	retentionSeedEmbedding(t, d, recentArticle, "model-one", []float32{0.5, 0.5})

	if err := d.Vectors().Warm(ctx, "model-one"); err != nil {
		t.Fatalf("Warm: %v", err)
	}
	before, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: "model-one", Query: []float32{1, 0}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchArticles before: %v", err)
	}
	if !retentionHasMatch(before, pruned) {
		t.Fatalf("precondition: search before prune = %v, want article %d", before, pruned)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM articles_fts WHERE articles_fts MATCH 'zephyrprunedword'`); got != 1 {
		t.Fatalf("FTS match before prune = %d, want 1", got)
	}

	res, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.ArticlesDeleted != 1 || res.ArticleEmbeddingsDeleted != 2 {
		t.Fatalf("result = %+v, want 1 article and 2 embeddings deleted", res)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM articles_fts WHERE articles_fts MATCH 'zephyrprunedword'`); got != 0 {
		t.Errorf("pruned article still matches FTS: %d rows", got)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM articles_fts WHERE articles_fts MATCH 'zephyrkeptword'`); got != 1 {
		t.Errorf("kept article FTS matches = %d, want 1", got)
	}
	retentionCheckFTSIntegrity(t, d)

	var rowCount int
	if err := d.QueryRow(ctx, `
		SELECT row_count FROM article_embedding_stats WHERE model = 'model-one' AND dims = 2`).Scan(&rowCount); err != nil {
		t.Fatalf("query model-one stats: %v", err)
	}
	if rowCount != 2 {
		t.Errorf("model-one row_count = %d, want 2", rowCount)
	}
	if err := d.QueryRow(ctx, `
		SELECT row_count FROM article_embedding_stats WHERE model = 'model-two' AND dims = 2`).Scan(&rowCount); err != nil {
		t.Fatalf("query model-two stats: %v", err)
	}
	if rowCount != 0 {
		t.Errorf("model-two row_count = %d, want 0", rowCount)
	}

	after, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: "model-one", Query: []float32{1, 0}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchArticles after: %v", err)
	}
	if retentionHasMatch(after, pruned) {
		t.Errorf("pruned article %d still present in vector search: %v", pruned, after)
	}
	if !retentionHasMatch(after, kept) || !retentionHasMatch(after, recentArticle) {
		t.Errorf("remaining articles missing from vector search: %v", after)
	}
}

func TestRetentionPruneVectorIndexToZeroEmbeddings(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)

	feedID := retentionSeedFeed(t, d, "https://example.com/zero-feed.xml", "Zero Feed", "rss")
	articleID := seedArticle(t, d, feedID, articleSpec{Title: "only", PublishedAt: old, IsRead: true})
	retentionSeedEmbedding(t, d, articleID, "zero-model", []float32{1, 0})
	if err := d.Vectors().Warm(ctx, "zero-model"); err != nil {
		t.Fatalf("Warm: %v", err)
	}
	before, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: "zero-model", Query: []float32{1, 0}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchArticles before: %v", err)
	}
	if !retentionHasMatch(before, articleID) {
		t.Fatalf("precondition: before search = %v", before)
	}

	res, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.ArticleEmbeddingsDeleted != 1 {
		t.Fatalf("ArticleEmbeddingsDeleted = %d, want 1", res.ArticleEmbeddingsDeleted)
	}
	after, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: "zero-model", Query: []float32{1, 0}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchArticles after: %v", err)
	}
	if len(after) != 0 {
		t.Fatalf("SearchArticles after pruning to zero = %v, want empty", after)
	}
}

func TestRetentionPruneDeletesAcrossMultipleBatches(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := db.FormatTime(now.Add(-40 * 24 * time.Hour))

	const total = 1005
	tx, err := d.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	var feedID int64
	if err := tx.WriteQueryRow(ctx,
		`INSERT INTO feeds (url, title) VALUES (?, ?) RETURNING id`,
		"https://example.com/batch-feed.xml", "Batch Feed").Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	for i := 0; i < total; i++ {
		if _, err := tx.Exec(ctx, `
			INSERT INTO articles (feed_id, guid, url, title, published_at, is_read)
			VALUES (?, ?, ?, ?, ?, 1)`,
			feedID, fmt.Sprintf("batch-%d", i), fmt.Sprintf("https://example.com/batch/%d", i),
			fmt.Sprintf("Batch %d", i), old); err != nil {
			t.Fatalf("insert article %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed tx: %v", err)
	}

	res, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.ArticlesDeleted != total || res.ReadArticlesDeleted != total {
		t.Fatalf("result = %+v, want %d deleted", res, total)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM articles`); got != 0 {
		t.Fatalf("remaining articles = %d, want 0", got)
	}
}

func TestRetentionPruneRecomputesClustersAndPushesSyncDelta(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)
	recent1 := now.Add(-2 * 24 * time.Hour)
	recent2 := recent1.Add(time.Hour)

	feed1 := retentionSeedFeed(t, d, "https://example.com/cluster-feed1.xml", "Cluster Feed 1", "rss")
	feed2 := retentionSeedFeed(t, d, "https://example.com/cluster-feed2.xml", "Cluster Feed 2", "rss")

	prunePartial := seedArticle(t, d, feed1, articleSpec{Title: "partial-old", PublishedAt: old, IsRead: true})
	pruneFull := seedArticle(t, d, feed2, articleSpec{Title: "full-old", PublishedAt: old, IsRead: true})
	keep1 := seedArticle(t, d, feed1, articleSpec{Title: "keep-1", PublishedAt: recent1, IsRead: true})
	keep2 := seedArticle(t, d, feed2, articleSpec{Title: "keep-2", PublishedAt: recent2, IsRead: true})

	partialCluster := seedCluster(t, d, "Partial story", old, prunePartial, keep1, keep2)
	fullCluster := seedCluster(t, d, "Full story", old, pruneFull)
	orphanCluster := insertID(t, d, `
		INSERT INTO story_clusters (headline, overview_html, first_published_at, last_published_at)
		VALUES ('Orphan story', '<p>orphan</p>', ?, ?) RETURNING id`,
		db.FormatTime(old), db.FormatTime(old))

	oldUpdated := db.FormatTime(now.Add(-72 * time.Hour))
	execSeed(t, d, `
		UPDATE story_clusters
		SET article_count = 9, distinct_feed_count = 9, first_published_at = ?, last_published_at = ?, updated_at = ?
		WHERE id = ?`,
		db.FormatTime(old), db.FormatTime(old), oldUpdated, partialCluster)

	since := now.Add(-1 * time.Second)
	res, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.ClustersDeleted != 2 || res.ClustersUpdated != 1 {
		t.Fatalf("cluster counts = %+v, want 2 deleted and 1 updated", res)
	}
	if retentionExists(t, d, "story_clusters", fullCluster) {
		t.Error("fully pruned cluster still exists")
	}
	if retentionExists(t, d, "story_clusters", orphanCluster) {
		t.Error("pre-existing orphan cluster still exists")
	}
	if !retentionExists(t, d, "story_clusters", partialCluster) {
		t.Fatal("partially pruned cluster was deleted")
	}

	var (
		articleCount, feedCount int
		first, last, updatedAt  string
	)
	if err := d.QueryRow(ctx, `
		SELECT article_count, distinct_feed_count, first_published_at, last_published_at, updated_at
		FROM story_clusters WHERE id = ?`, partialCluster).
		Scan(&articleCount, &feedCount, &first, &last, &updatedAt); err != nil {
		t.Fatalf("read partial cluster: %v", err)
	}
	if articleCount != 2 || feedCount != 2 {
		t.Errorf("partial cluster counts = (%d, %d), want (2, 2)", articleCount, feedCount)
	}
	if first != db.FormatTime(recent1) || last != db.FormatTime(recent2) {
		t.Errorf("partial cluster timestamps = (%q, %q), want (%q, %q)",
			first, last, db.FormatTime(recent1), db.FormatTime(recent2))
	}
	updated, err := db.ParseTime(updatedAt)
	if err != nil {
		t.Fatalf("parse updated_at: %v", err)
	}
	if updated.Before(since) {
		t.Errorf("updated_at = %s, want bumped at or after %s", updatedAt, db.FormatTime(since))
	}

	stream := service.NewStreamService(d)
	snap, err := stream.GetSync(ctx, &since, 100)
	if err != nil {
		t.Fatalf("GetSync delta: %v", err)
	}
	if snap.Full {
		t.Fatal("GetSync delta reported Full = true")
	}
	var found *model.SyncCluster
	for i := range snap.Clusters {
		if snap.Clusters[i].ID == partialCluster {
			found = &snap.Clusters[i]
		}
		if snap.Clusters[i].ID == fullCluster || snap.Clusters[i].ID == orphanCluster {
			t.Errorf("deleted cluster %d present in sync delta", snap.Clusters[i].ID)
		}
	}
	if found == nil {
		t.Fatalf("updated cluster %d missing from sync delta: %+v", partialCluster, snap.Clusters)
	}
	if found.ArticleCount != 2 || found.DistinctFeedCount != 2 {
		t.Errorf("sync cluster counts = (%d, %d), want (2, 2)", found.ArticleCount, found.DistinctFeedCount)
	}
	if !slices.Equal(found.ArticleIDs, []int64{keep2, keep1}) && !slices.Equal(found.ArticleIDs, []int64{keep1, keep2}) {
		t.Errorf("sync cluster members = %v, want %d and %d", found.ArticleIDs, keep1, keep2)
	}
}

func TestRetentionPruneSocialPostsAndOrphanAccounts(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)
	recent := now.Add(-24 * time.Hour)

	feedID := retentionSeedFeed(t, d, "https://example.com/social-feed.xml", "Social Feed", "rss")
	prunedArticle := seedArticle(t, d, feedID, articleSpec{Title: "pruned", PublishedAt: old, IsRead: true})
	clusterOldArticle := seedArticle(t, d, feedID, articleSpec{Title: "cluster-old", PublishedAt: old, IsRead: true})
	savedArticle := seedArticle(t, d, feedID, articleSpec{Title: "saved", PublishedAt: old, IsRead: true, IsSaved: true})
	recentArticle := seedArticle(t, d, feedID, articleSpec{Title: "recent", PublishedAt: recent, IsRead: true})

	partialCluster := seedCluster(t, d, "Surviving cluster", old, prunedArticle, recentArticle)
	doomedCluster := seedCluster(t, d, "Doomed cluster", old, clusterOldArticle)

	orphanAccount := retentionSeedAccount(t, d, "orphan", false, false)
	followedAccount := retentionSeedAccount(t, d, "followed", true, false)
	mutedAccount := retentionSeedAccount(t, d, "muted", false, true)
	followRowAccount := retentionSeedAccount(t, d, "follow-row", false, false)
	keptAccount := retentionSeedAccount(t, d, "kept", false, false)

	sourceID := insertID(t, d, `
		INSERT INTO social_sources (platform, account_id, handle)
		VALUES ('bluesky', 'did:me', 'me') RETURNING id`)
	execSeed(t, d, `
		INSERT INTO social_follows (source_id, source_key, account_id, synced_at)
		VALUES (?, '', ?, ?)`, sourceID, followRowAccount, db.FormatTime(now))

	pUnattachedOld := retentionSeedPost(t, d, orphanAccount, "unattached-old", old)
	pFollowedOld := retentionSeedPost(t, d, followedAccount, "followed-old", old)
	pMutedOld := retentionSeedPost(t, d, mutedAccount, "muted-old", old)
	pFollowRowOld := retentionSeedPost(t, d, followRowAccount, "follow-row-old", old)
	pSavedAttached := retentionSeedPost(t, d, keptAccount, "saved-attached", old)
	pPrunedAttached := retentionSeedPost(t, d, keptAccount, "pruned-attached", old)
	pDoomedCluster := retentionSeedPost(t, d, keptAccount, "doomed-cluster", old)
	pPartialCluster := retentionSeedPost(t, d, keptAccount, "partial-cluster", old)
	pRecentUnattached := retentionSeedPost(t, d, keptAccount, "recent-unattached", recent)
	pBothAttached := retentionSeedPost(t, d, keptAccount, "both-attached", old)

	retentionAttachArticle(t, d, pSavedAttached, savedArticle)
	retentionAttachArticle(t, d, pPrunedAttached, prunedArticle)
	retentionAttachCluster(t, d, pDoomedCluster, doomedCluster)
	retentionAttachCluster(t, d, pPartialCluster, partialCluster)
	retentionAttachBoth(t, d, pBothAttached, prunedArticle, partialCluster)

	execSeed(t, d, `INSERT INTO social_post_embeddings (social_post_id, model, dims, vector) VALUES (?, 'social-model', 2, ?)`,
		pPrunedAttached, db.EncodeVector([]float32{1, 0}))
	execSeed(t, d, `INSERT INTO social_post_embeddings (social_post_id, model, dims, vector) VALUES (?, 'social-model', 2, ?)`,
		pUnattachedOld, db.EncodeVector([]float32{1, 0}))
	execSeed(t, d, `INSERT INTO social_post_embeddings (social_post_id, model, dims, vector) VALUES (?, 'social-model', 2, ?)`,
		pSavedAttached, db.EncodeVector([]float32{1, 0}))
	topicID := seedTopic(t, d, "topic-cascade", "Cascade")
	execSeed(t, d, `INSERT INTO social_post_topics (social_post_id, topic_id, confidence) VALUES (?, ?, 0.9)`,
		pPrunedAttached, topicID)

	res, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, SocialDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.SocialPostsDeleted != 7 {
		t.Errorf("SocialPostsDeleted = %d, want 7", res.SocialPostsDeleted)
	}
	if res.SocialEmbeddingsDeleted != 2 {
		t.Errorf("SocialEmbeddingsDeleted = %d, want 2", res.SocialEmbeddingsDeleted)
	}
	if res.SocialAccountsDeleted != 1 {
		t.Errorf("SocialAccountsDeleted = %d, want 1", res.SocialAccountsDeleted)
	}

	for name, id := range map[string]int64{
		"pUnattachedOld":  pUnattachedOld,
		"pFollowedOld":    pFollowedOld,
		"pMutedOld":       pMutedOld,
		"pFollowRowOld":   pFollowRowOld,
		"pPrunedAttached": pPrunedAttached,
		"pDoomedCluster":  pDoomedCluster,
		"pBothAttached":   pBothAttached,
	} {
		if retentionExists(t, d, "social_posts", id) {
			t.Errorf("%s post still exists, want deleted", name)
		}
	}
	for name, id := range map[string]int64{
		"pSavedAttached":    pSavedAttached,
		"pPartialCluster":   pPartialCluster,
		"pRecentUnattached": pRecentUnattached,
	} {
		if !retentionExists(t, d, "social_posts", id) {
			t.Errorf("%s post was deleted, want preserved", name)
		}
	}
	if retentionExists(t, d, "social_accounts", orphanAccount) {
		t.Error("orphan unfollowed account still exists")
	}
	for name, id := range map[string]int64{
		"followedAccount":  followedAccount,
		"mutedAccount":     mutedAccount,
		"followRowAccount": followRowAccount,
		"keptAccount":      keptAccount,
	} {
		if !retentionExists(t, d, "social_accounts", id) {
			t.Errorf("%s was deleted, want preserved", name)
		}
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM social_post_embeddings WHERE social_post_id = ?`, pSavedAttached); got != 1 {
		t.Errorf("preserved post embedding count = %d, want 1", got)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM social_post_topics WHERE social_post_id = ?`, pPrunedAttached); got != 0 {
		t.Errorf("deleted post topics count = %d, want 0", got)
	}
}

func TestRetentionPruneDryRunMatchesRealRunAndLeavesDBUntouched(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)
	old31d := now.Add(-31 * 24 * time.Hour)
	old8d := now.Add(-8 * 24 * time.Hour)
	old25h := now.Add(-25 * time.Hour)
	recent := now.Add(-24 * time.Hour)

	rssFeed := retentionSeedFeed(t, d, "https://example.com/dry-rss.xml", "Dry RSS", "rss")
	manualFeed := retentionSeedFeed(t, d, "edition://dry-manual", "Dry Manual", "manual")

	readOld1 := seedArticle(t, d, rssFeed, articleSpec{Title: "read-old-1", PublishedAt: old, IsRead: true})
	readOld2 := seedArticle(t, d, rssFeed, articleSpec{Title: "read-old-2", PublishedAt: old, IsRead: true})
	unreadOld := seedArticle(t, d, rssFeed, articleSpec{Title: "unread-old", PublishedAt: old})
	savedOld := seedArticle(t, d, rssFeed, articleSpec{Title: "saved-old", PublishedAt: old, IsRead: true, IsSaved: true})
	manualOld := seedArticle(t, d, manualFeed, articleSpec{Title: "manual-old", PublishedAt: old, IsRead: true})
	recentArticle := seedArticle(t, d, rssFeed, articleSpec{Title: "recent", PublishedAt: recent, IsRead: true})
	recentArticle2 := seedArticle(t, d, rssFeed, articleSpec{Title: "recent-2", PublishedAt: recent, IsRead: true})

	retentionSeedEmbedding(t, d, readOld1, "dry-model", []float32{1, 0})
	retentionSeedEmbedding(t, d, readOld2, "dry-model", []float32{1, 0})
	retentionSeedEmbedding(t, d, unreadOld, "dry-model", []float32{1, 0})

	deleteCluster := seedCluster(t, d, "Delete cluster", old, readOld1)
	partialCluster := seedCluster(t, d, "Partial cluster", old, readOld2, recentArticle)
	orphanCluster := insertID(t, d, `
		INSERT INTO story_clusters (headline, overview_html, first_published_at, last_published_at)
		VALUES ('Orphan', '<p>orphan</p>', ?, ?) RETURNING id`,
		db.FormatTime(old), db.FormatTime(old))

	orphanAccount := retentionSeedAccount(t, d, "dry-orphan", false, false)
	keptAccount := retentionSeedAccount(t, d, "dry-kept", false, false)
	pOldUnattached := retentionSeedPost(t, d, orphanAccount, "dry-unattached", old)
	pOldPrunedArticle := retentionSeedPost(t, d, keptAccount, "dry-pruned", old)
	pOldPartialCluster := retentionSeedPost(t, d, keptAccount, "dry-partial", old)
	pOldBoth := retentionSeedPost(t, d, keptAccount, "dry-both", old)
	pOldSaved := retentionSeedPost(t, d, keptAccount, "dry-saved", old)
	pRecent := retentionSeedPost(t, d, keptAccount, "dry-recent", recent)

	retentionAttachArticle(t, d, pOldPrunedArticle, readOld1)
	retentionAttachCluster(t, d, pOldPartialCluster, partialCluster)
	retentionAttachBoth(t, d, pOldBoth, unreadOld, partialCluster)
	retentionAttachArticle(t, d, pOldSaved, savedOld)

	for _, postID := range []int64{pOldUnattached, pOldPrunedArticle, pOldSaved} {
		execSeed(t, d, `INSERT INTO social_post_embeddings (social_post_id, model, dims, vector) VALUES (?, 'social-model', 2, ?)`,
			postID, db.EncodeVector([]float32{1, 0}))
	}

	execSeed(t, d, `INSERT INTO social_backlink_cache (platform, canonical_url, hits_total, fetched_at, expires_at) VALUES ('bluesky', 'https://example.com/expired', 1, ?, ?)`,
		db.FormatTime(old25h), db.FormatTime(now.Add(-time.Hour)))
	execSeed(t, d, `INSERT INTO social_backlink_cache (platform, canonical_url, hits_total, fetched_at, expires_at) VALUES ('bluesky', 'https://example.com/valid', 1, ?, ?)`,
		db.FormatTime(now), db.FormatTime(now.Add(time.Hour)))

	execSeed(t, d, `INSERT INTO previous_coverage_cache (target_type, target_id, embedding_model, items_json, generated_at) VALUES ('article', ?, 'm', '[]', ?)`,
		recentArticle, db.FormatTime(old25h))
	execSeed(t, d, `INSERT INTO previous_coverage_cache (target_type, target_id, embedding_model, items_json, generated_at) VALUES ('article', ?, 'm', '[]', ?)`,
		recentArticle2, db.FormatTime(now))
	execSeed(t, d, `INSERT INTO previous_coverage_cache (target_type, target_id, embedding_model, items_json, generated_at) VALUES ('cluster', 9999, 'm', '[]', ?)`,
		db.FormatTime(now))

	addFeedback(t, d, "article", readOld1, 1)
	addFeedback(t, d, "cluster", deleteCluster, 1)
	addFeedback(t, d, "article", 8888, 1)
	addFeedback(t, d, "article", savedOld, 1)
	addFeedback(t, d, "cluster", partialCluster, 1)
	addFeedback(t, d, "topic", 77, 1)

	insertJob := func(kind, status string, created time.Time) int64 {
		return insertID(t, d, `
			INSERT INTO jobs (kind, status, payload, created_at, run_after)
			VALUES (?, ?, '{}', ?, ?) RETURNING id`,
			kind, status, db.FormatTime(created), db.FormatTime(created))
	}
	doneOldJob := insertJob("done_old", "done", old8d)
	failedOld8dJob := insertJob("failed_old_8d", "failed", old8d)
	failedOld31dJob := insertJob("failed_old_31d", "failed", old31d)
	pendingOldJob := insertJob("pending_old", "pending", old8d)
	runningOldJob := insertJob("running_old", "running", old8d)
	doneRecentJob := insertJob("done_recent", "done", recent)

	before := retentionSnapshot(t, d)
	want := service.PruneResult{
		DryRun:                   true,
		ArticlesDeleted:          3,
		ReadArticlesDeleted:      2,
		UnreadArticlesDeleted:    1,
		ArticleEmbeddingsDeleted: 3,
		ClustersDeleted:          2,
		ClustersUpdated:          1,
		SocialPostsDeleted:       3,
		SocialEmbeddingsDeleted:  2,
		SocialAccountsDeleted:    1,
		BacklinkCacheDeleted:     1,
		CoverageCacheDeleted:     3,
		FeedbackDeleted:          3,
		JobsDeleted:              2,
		Vacuumed:                 false,
	}

	got, err := svc.Prune(ctx, service.PruneOptions{
		ArticleDays: 30, UnreadArticleDays: 30, SocialDays: 30,
		Vacuum: true, DryRun: true, Now: now,
	})
	if err != nil {
		t.Fatalf("dry-run prune: %v", err)
	}
	if got != want {
		t.Fatalf("dry-run result = %+v\nwant = %+v", got, want)
	}
	if after := retentionSnapshot(t, d); after != before {
		t.Fatalf("dry run mutated database:\nbefore = %v\nafter  = %v", before, after)
	}
	retentionCheckFTSIntegrity(t, d)

	want.DryRun = false
	got, err = svc.Prune(ctx, service.PruneOptions{
		ArticleDays: 30, UnreadArticleDays: 30, SocialDays: 30,
		Now: now,
	})
	if err != nil {
		t.Fatalf("real prune: %v", err)
	}
	if got != want {
		t.Fatalf("real result = %+v\nwant = %+v", got, want)
	}
	retentionCheckFTSIntegrity(t, d)

	if retentionExists(t, d, "articles", readOld1) || retentionExists(t, d, "articles", readOld2) ||
		retentionExists(t, d, "articles", unreadOld) {
		t.Error("prunable articles remain after real prune")
	}
	for name, id := range map[string]int64{
		"saved-old":  savedOld,
		"manual-old": manualOld,
		"recent":     recentArticle,
	} {
		if !retentionExists(t, d, "articles", id) {
			t.Errorf("%s article missing after real prune", name)
		}
	}
	if retentionExists(t, d, "story_clusters", deleteCluster) || retentionExists(t, d, "story_clusters", orphanCluster) {
		t.Error("doomed cluster remains after real prune")
	}
	if !retentionExists(t, d, "story_clusters", partialCluster) {
		t.Error("partial cluster missing after real prune")
	}
	if got := retentionCount(t, d, `SELECT article_count FROM story_clusters WHERE id = ?`, partialCluster); got != 1 {
		t.Errorf("partial cluster article_count = %d, want 1", got)
	}
	for name, id := range map[string]int64{
		"pOldPartialCluster": pOldPartialCluster,
		"pOldSaved":          pOldSaved,
		"pRecent":            pRecent,
	} {
		if !retentionExists(t, d, "social_posts", id) {
			t.Errorf("%s post missing after real prune", name)
		}
	}
	for name, id := range map[string]int64{
		"pOldUnattached":    pOldUnattached,
		"pOldPrunedArticle": pOldPrunedArticle,
		"pOldBoth":          pOldBoth,
	} {
		if retentionExists(t, d, "social_posts", id) {
			t.Errorf("%s post remains after real prune", name)
		}
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM social_post_embeddings WHERE social_post_id = ?`, pOldSaved); got != 1 {
		t.Errorf("preserved social embedding count = %d, want 1", got)
	}
	if retentionExists(t, d, "social_accounts", orphanAccount) {
		t.Error("orphan account remains after real prune")
	}
	if !retentionExists(t, d, "social_accounts", keptAccount) {
		t.Error("kept account missing after real prune")
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM previous_coverage_cache`); got != 0 {
		t.Errorf("previous_coverage_cache rows = %d, want 0", got)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM social_backlink_cache WHERE canonical_url = 'https://example.com/expired'`); got != 0 {
		t.Errorf("expired backlink cache rows = %d, want 0", got)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM social_backlink_cache WHERE canonical_url = 'https://example.com/valid'`); got != 1 {
		t.Errorf("valid backlink cache rows = %d, want 1", got)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM feedback WHERE target_type = 'topic'`); got != 1 {
		t.Errorf("topic feedback rows = %d, want 1", got)
	}
	if got := retentionCount(t, d,
		`SELECT count(*) FROM feedback WHERE target_type = 'article' AND target_id = ?`, savedOld); got != 1 {
		t.Errorf("valid article feedback rows = %d, want 1", got)
	}
	if got := retentionCount(t, d,
		`SELECT count(*) FROM feedback WHERE target_type = 'cluster' AND target_id = ?`, partialCluster); got != 1 {
		t.Errorf("valid cluster feedback rows = %d, want 1", got)
	}
	if retentionExists(t, d, "jobs", doneOldJob) || retentionExists(t, d, "jobs", failedOld31dJob) {
		t.Error("old completed job remains after real prune")
	}
	for name, id := range map[string]int64{
		"failedOld8dJob": failedOld8dJob,
		"pendingOldJob":  pendingOldJob,
		"runningOldJob":  runningOldJob,
		"doneRecentJob":  doneRecentJob,
	} {
		if !retentionExists(t, d, "jobs", id) {
			t.Errorf("%s job missing, want preserved", name)
		}
	}
}

func TestRetentionPruneAncillaryCleanupWithoutArticleDeletion(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)
	old25h := now.Add(-25 * time.Hour)

	feedID := retentionSeedFeed(t, d, "https://example.com/ancillary.xml", "Ancillary", "rss")
	readOld := seedArticle(t, d, feedID, articleSpec{Title: "still-here", PublishedAt: old, IsRead: true})
	freshArticle := seedArticle(t, d, feedID, articleSpec{Title: "fresh-article", PublishedAt: now, IsRead: true})
	cluster := seedCluster(t, d, "Still cluster", now, readOld)

	execSeed(t, d, `INSERT INTO previous_coverage_cache (target_type, target_id, embedding_model, items_json, generated_at) VALUES ('article', ?, 'm', '[]', ?)`,
		readOld, db.FormatTime(old25h))
	execSeed(t, d, `INSERT INTO previous_coverage_cache (target_type, target_id, embedding_model, items_json, generated_at) VALUES ('article', ?, 'm', '[]', ?)`,
		freshArticle, db.FormatTime(now))
	execSeed(t, d, `INSERT INTO previous_coverage_cache (target_type, target_id, embedding_model, items_json, generated_at) VALUES ('article', 9999, 'm', '[]', ?)`,
		db.FormatTime(now))
	addFeedback(t, d, "article", readOld, 1)
	addFeedback(t, d, "article", 9999, 1)
	addFeedback(t, d, "cluster", 9999, 1)
	addFeedback(t, d, "topic", 42, 1)

	res, err := svc.Prune(ctx, service.PruneOptions{SocialDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.ArticlesDeleted != 0 || res.ClustersDeleted != 0 {
		t.Fatalf("result = %+v, want no article or cluster deletions", res)
	}
	if !retentionExists(t, d, "articles", readOld) {
		t.Error("old read article was deleted even though ArticleDays was zero")
	}
	if !retentionExists(t, d, "story_clusters", cluster) {
		t.Error("cluster was deleted even though no articles were deleted")
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM previous_coverage_cache`); got != 1 {
		t.Errorf("previous_coverage_cache rows = %d, want 1 fresh valid row", got)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM previous_coverage_cache WHERE target_id = ?`, freshArticle); got != 1 {
		t.Errorf("fresh coverage row count = %d, want 1", got)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM feedback`); got != 2 {
		t.Errorf("feedback rows = %d, want valid article + topic", got)
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM feedback WHERE target_type = 'topic'`); got != 1 {
		t.Errorf("topic feedback rows = %d, want 1", got)
	}
}

func TestRetentionPruneVacuumOnFileBackedDualPoolDB(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)

	feedID := retentionSeedFeed(t, d, "https://example.com/vacuum.xml", "Vacuum", "rss")
	pruned := seedArticle(t, d, feedID, articleSpec{Title: "vacuum-old", PublishedAt: old, IsRead: true})
	kept := seedArticle(t, d, feedID, articleSpec{Title: "vacuum-keep", PublishedAt: old, IsRead: true, IsSaved: true})

	res, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, Vacuum: true, Now: now})
	if err != nil {
		t.Fatalf("Prune with vacuum: %v", err)
	}
	if !res.Vacuumed {
		t.Error("Vacuumed = false, want true")
	}
	if res.ArticlesDeleted != 1 {
		t.Errorf("ArticlesDeleted = %d, want 1", res.ArticlesDeleted)
	}
	if retentionExists(t, d, "articles", pruned) {
		t.Error("pruned article still exists")
	}
	if !retentionExists(t, d, "articles", kept) {
		t.Error("saved article missing after vacuum")
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM articles`); got != 1 {
		t.Errorf("articles count = %d, want 1", got)
	}
	// Writes and reads keep working after VACUUM and a truncating checkpoint.
	after := seedArticle(t, d, feedID, articleSpec{Title: "after-vacuum", PublishedAt: now, IsRead: true})
	if !retentionExists(t, d, "articles", after) {
		t.Error("insert after vacuum not visible on read pool")
	}
	var integrity string
	if err := d.QueryRow(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatalf("integrity_check after vacuum: %v", err)
	}
	if integrity != "ok" {
		t.Fatalf("integrity_check = %q, want ok", integrity)
	}
}

func TestRetentionPruneWithoutVacuumSucceedsWithDeletions(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := service.NewRetentionService(d)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)

	feedID := retentionSeedFeed(t, d, "https://example.com/nonvacuum.xml", "NonVacuum", "rss")
	seedArticle(t, d, feedID, articleSpec{Title: "old", PublishedAt: old, IsRead: true})
	res, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, Now: now})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.Vacuumed {
		t.Error("Vacuumed = true, want false")
	}
	if got := retentionCount(t, d, `SELECT count(*) FROM articles`); got != 0 {
		t.Errorf("articles count = %d, want 0", got)
	}
}

func TestRetentionVacuumOnlyIfDeleted(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	feedID := retentionSeedFeed(t, d, "https://example.com/vac-only.xml", "VacOnly", "rss")
	seedArticle(t, d, feedID, articleSpec{Title: "recent", PublishedAt: now.Add(-24 * time.Hour), IsRead: true})

	svc := service.NewRetentionService(d)
	res, err := svc.Prune(ctx, service.PruneOptions{
		ArticleDays:         30,
		Vacuum:              true,
		VacuumOnlyIfDeleted: true,
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("Prune(no deletions): %v", err)
	}
	if res.Vacuumed {
		t.Fatal("Vacuumed = true with 0 deleted rows and VacuumOnlyIfDeleted=true, want false")
	}

	seedArticle(t, d, feedID, articleSpec{Title: "old", PublishedAt: now.Add(-40 * 24 * time.Hour), IsRead: true})
	res, err = svc.Prune(ctx, service.PruneOptions{
		ArticleDays:         30,
		Vacuum:              true,
		VacuumOnlyIfDeleted: true,
		Now:                 now,
	})
	if err != nil {
		t.Fatalf("Prune(with deletion): %v", err)
	}
	if !res.Vacuumed {
		t.Fatal("Vacuumed = false after deleting a row with VacuumOnlyIfDeleted=true, want true")
	}
}

func retentionHasMatch(matches []db.VectorMatch, articleID int64) bool {
	for _, m := range matches {
		if m.ArticleID == articleID {
			return true
		}
	}
	return false
}

func retentionSnapshot(t *testing.T, d *db.DB) string {
	t.Helper()
	tables := []string{
		"articles", "article_embeddings", "story_clusters", "story_cluster_articles",
		"social_posts", "social_post_embeddings", "social_accounts", "social_follows",
		"social_post_attachments", "social_backlink_cache", "previous_coverage_cache",
		"feedback", "jobs",
	}
	out := ""
	for _, table := range tables {
		out += fmt.Sprintf("%s=%d;", table, retentionCount(t, d, "SELECT count(*) FROM "+table))
	}
	var maxUpdated string
	if err := d.QueryRow(context.Background(),
		`SELECT COALESCE(MAX(updated_at), '') FROM story_clusters`).Scan(&maxUpdated); err != nil {
		t.Fatalf("snapshot cluster updated_at: %v", err)
	}
	return out + "cluster_updated=" + maxUpdated
}
