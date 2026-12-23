package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/obra/edition/internal/clustering"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

func TestSourceGroupsInStreamSyncAndArticle(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	now := time.Now().UTC()
	body := "<p>One short report.</p>"
	first := seedArticle(t, d, seedFeed(t, d, "Reuters"), articleSpec{Title: "First", ContentHTML: body, PublishedAt: now.Add(-3 * time.Hour)})
	second := seedArticle(t, d, seedFeed(t, d, "Yahoo"), articleSpec{Title: "Second", ContentHTML: body, PublishedAt: now.Add(-2 * time.Hour)})
	alone := seedArticle(t, d, seedFeed(t, d, "Verge"), articleSpec{Title: "Alone", ContentHTML: body, PublishedAt: now.Add(-time.Hour)})
	cluster := seedCluster(t, d, "Story", now.Add(-time.Hour), first, second)
	stream := service.NewStreamService(d)

	read := func() (model.StreamItem, model.SyncCluster, map[int64]model.Article) {
		t.Helper()
		page, err := stream.GetStream(ctx, model.StreamQuery{Scope: "all", Sort: "chrono", Filter: "all", Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		snap, err := stream.GetSync(ctx, nil, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Clusters) != 1 {
			t.Fatalf("synced clusters = %d, want 1", len(snap.Clusters))
		}
		articles := map[int64]model.Article{}
		for _, article := range snap.Articles {
			articles[article.ID] = article
		}
		return streamItem(t, page, "cluster", cluster), snap.Clusters[0], articles
	}

	item, synced, articles := read()
	if item.IndependentSourceCount != nil || synced.IndependentSourceCount != nil || articles[second].SourceGroupID != nil {
		t.Error("an uncomputed count must be reported as unknown")
	}

	execSeed(t, d, `UPDATE story_clusters SET independent_source_count = 1 WHERE id = ?`, cluster)
	execSeed(t, d, `UPDATE story_cluster_articles SET source_group_id = ?`, first)
	execSeed(t, d, `UPDATE story_cluster_articles SET source_group_reason = 'reprint' WHERE article_id = ?`, second)
	item, synced, articles = read()
	if item.IndependentSourceCount == nil || *item.IndependentSourceCount != 1 || item.DistinctFeedCount != 2 {
		t.Errorf("stream counts = %v of %d, want 1 of 2", item.IndependentSourceCount, item.DistinctFeedCount)
	}
	if synced.IndependentSourceCount == nil || *synced.IndependentSourceCount != 1 {
		t.Errorf("sync count = %v, want 1", synced.IndependentSourceCount)
	}
	got, err := stream.GetArticle(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	members := map[int64]model.Article{}
	for _, member := range item.Articles {
		members[member.ID] = member
	}
	for where, article := range map[string]model.Article{"stream": members[second], "sync": articles[second], "article": *got} {
		if article.SourceGroupID == nil || *article.SourceGroupID != first || article.SourceGroupReason != "reprint" {
			t.Errorf("%s: copy has group %v (%q), want %d (reprint)", where, article.SourceGroupID, article.SourceGroupReason, first)
		}
	}
	if articles[first].SourceGroupReason != "" || articles[alone].SourceGroupID != nil {
		t.Error("original or standalone article is marked as a copy")
	}
}

type failingRegrouper struct{}

func (failingRegrouper) RecomputeCluster(context.Context, int64) error { return errors.New("broken") }

func TestRetentionPruneRegroupsSources(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		regroup func(*db.DB) service.SourceRegrouper
		want    any
	}{
		"regroups":     {func(d *db.DB) service.SourceRegrouper { return clustering.NewSourceGrouper(d) }, int64(2)},
		"failure":      {func(*db.DB) service.SourceRegrouper { return failingRegrouper{} }, nil},
		"no regrouper": {func(*db.DB) service.SourceRegrouper { return nil }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			d := db.NewTestDB(t)
			now := time.Now().UTC()
			gone := seedArticle(t, d, seedFeed(t, d, "A"), articleSpec{Title: "gone", PublishedAt: now.Add(-40 * 24 * time.Hour), IsRead: true})
			b := seedArticle(t, d, seedFeed(t, d, "B"), articleSpec{Title: "b", PublishedAt: now.Add(-time.Hour), IsRead: true})
			c := seedArticle(t, d, seedFeed(t, d, "C"), articleSpec{Title: "c", PublishedAt: now, IsRead: true})
			cluster := seedCluster(t, d, "Story", now, gone, b, c)
			execSeed(t, d, `UPDATE story_clusters SET independent_source_count = 1`)
			execSeed(t, d, `UPDATE story_cluster_articles SET source_group_id = ?`, gone)

			svc := service.NewRetentionService(d)
			if regrouper := tc.regroup(d); regrouper != nil {
				svc = svc.WithSourceGroups(regrouper)
			}
			if _, err := svc.Prune(ctx, service.PruneOptions{ArticleDays: 30, Now: now}); err != nil {
				t.Fatalf("Prune: %v", err)
			}
			var count any
			var dangling int
			if err := d.QueryRow(ctx, `SELECT independent_source_count, (
				SELECT count(*) FROM story_cluster_articles WHERE source_group_id = ?) FROM story_clusters WHERE id = ?`,
				gone, cluster).Scan(&count, &dangling); err != nil {
				t.Fatal(err)
			}
			if count != tc.want || dangling != 0 {
				t.Errorf("count = %v, members grouped under the deleted article = %d; want %v and 0", count, dangling, tc.want)
			}
		})
	}
}
