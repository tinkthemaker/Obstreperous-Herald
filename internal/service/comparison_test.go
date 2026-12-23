package service_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

func setSourceGroup(t *testing.T, d *db.DB, articleID, groupID int64, reason string) {
	t.Helper()
	execSeed(t, d, `UPDATE story_cluster_articles
		SET source_group_id = ?, source_group_reason = NULLIF(?, '') WHERE article_id = ?`,
		groupID, reason, articleID)
}

func getComparison(t *testing.T, d *db.DB, clusterID int64) *model.ClusterComparison {
	t.Helper()
	comparison, err := service.NewComparisonService(d).GetClusterComparison(context.Background(), clusterID)
	if err != nil {
		t.Fatalf("GetClusterComparison: %v", err)
	}
	return comparison
}

func TestClusterComparisonGroupsSourcesEarliestFirst(t *testing.T) {
	d := db.NewTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	reuters, verge := seedFeed(t, d, "Reuters"), seedFeed(t, d, "The Verge")
	yahoo, blog := seedFeed(t, d, "Yahoo News"), seedFeed(t, d, "Link Blog")

	// The later story is inserted first, so ID order is not publish order.
	vergeStory := seedArticle(t, d, verge, articleSpec{Title: "Verge", ContentText: "A short summary.", PublishedAt: now.Add(-time.Hour)})
	wire := seedArticle(t, d, reuters, articleSpec{Title: "Wire", ExtractedText: "Short but complete.", PublishedAt: now.Add(-4 * time.Hour)})
	copied := seedArticle(t, d, yahoo, articleSpec{Title: "Copy", PublishedAt: now.Add(-3 * time.Hour)})
	update := seedArticle(t, d, reuters, articleSpec{Title: "Update", PublishedAt: now.Add(-2 * time.Hour)})
	link := seedArticle(t, d, blog, articleSpec{Title: "Link", ExtractedText: "The linked page.", PublishedAt: now})
	cluster := seedCluster(t, d, "Merger", now, vergeStory, wire, copied, update, link)
	setSourceGroup(t, d, wire, wire, "")
	setSourceGroup(t, d, copied, wire, "reprint")
	setSourceGroup(t, d, update, wire, "same_feed")
	setSourceGroup(t, d, vergeStory, vergeStory, "")
	setSourceGroup(t, d, link, vergeStory, "link_post")
	execSeed(t, d, `UPDATE story_clusters SET independent_source_count = 2 WHERE id = ?`, cluster)

	two := 2
	want := &model.ClusterComparison{
		ClusterID: cluster, Status: "none", IndependentSourceCount: &two,
		Groups: []model.ComparisonGroup{
			{ArticleID: wire, ReprintIDs: []int64{copied}, LinkPostIDs: []int64{}, SameFeedIDs: []int64{update}, Text: "full"},
			// The link post's page text does not make The Verge's text full.
			{ArticleID: vergeStory, ReprintIDs: []int64{}, LinkPostIDs: []int64{link}, SameFeedIDs: []int64{}, Text: "partial"},
		},
	}
	if got := getComparison(t, d, cluster); !reflect.DeepEqual(got, want) {
		t.Fatalf("comparison = %+v\nwant %+v", got, want)
	}
}

func TestClusterComparisonSameTextAndFeedFullText(t *testing.T) {
	d := db.NewTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	first := seedArticle(t, d, seedFeed(t, d, "A"), articleSpec{Title: "One", ContentText: "Summary.", PublishedAt: now.Add(-time.Hour)})
	second := seedArticle(t, d, seedFeed(t, d, "B"), articleSpec{Title: "Two", ContentText: strings.Repeat("word ", 400), PublishedAt: now})
	cluster := seedCluster(t, d, "Same", now, first, second)
	setSourceGroup(t, d, first, first, "")
	setSourceGroup(t, d, second, first, "canonical_url")
	execSeed(t, d, `UPDATE story_clusters SET independent_source_count = 1 WHERE id = ?`, cluster)

	got := getComparison(t, d, cluster)
	if got.Status != "same_text" || len(got.Groups) != 1 {
		t.Fatalf("comparison = %+v, want one same_text group", got)
	}
	if group := got.Groups[0]; group.Text != "full" || !reflect.DeepEqual(group.ReprintIDs, []int64{second}) {
		t.Fatalf("group = %+v, want full text and the copy listed", group)
	}
}

// Edition fetches the page a post links to, which is another site's text.
func TestClusterComparisonIgnoresLinkedPageText(t *testing.T) {
	d := db.NewTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	seed := func(feed string, hoursAgo int) int64 {
		id := seedArticle(t, d, seedFeed(t, d, feed), articleSpec{
			Title: feed, ContentText: "Summary.", ExtractedText: "A page.",
			PublishedAt: now.Add(-time.Duration(hoursAgo) * time.Hour),
		})
		execSeed(t, d, `UPDATE articles SET linked_urls = '["https://press.example/release"]' WHERE id = ?`, id)
		return id
	}
	summary, saved, bookmark := seed("Summary", 3), seed("Saved", 2), seed("Bookmark", 1)
	// Saving a feed post by URL does not replace text fetched from its link.
	execSeed(t, d, `UPDATE articles SET source_meta = '{"saved_via":"web"}' WHERE id = ?`, saved)
	execSeed(t, d, `UPDATE feeds SET kind = 'manual' WHERE title = 'Bookmark'`)
	cluster := seedCluster(t, d, "Release", now, summary, saved, bookmark)
	for _, id := range []int64{summary, saved, bookmark} {
		setSourceGroup(t, d, id, id, "")
	}

	texts := map[int64]string{}
	for _, group := range getComparison(t, d, cluster).Groups {
		texts[group.ArticleID] = group.Text
	}
	want := map[int64]string{summary: "partial", saved: "partial", bookmark: "full"}
	if !reflect.DeepEqual(texts, want) {
		t.Fatalf("texts = %v, want %v", texts, want)
	}
}

// Unrelated links from one social feed are separate groups that count once.
func TestClusterComparisonListsASharedFeedOnce(t *testing.T) {
	d := db.NewTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	social, reuters := seedFeed(t, d, "Links"), seedFeed(t, d, "Reuters")
	first := seedArticle(t, d, social, articleSpec{Title: "First", PublishedAt: now.Add(-3 * time.Hour)})
	wire := seedArticle(t, d, reuters, articleSpec{Title: "Wire", PublishedAt: now.Add(-2 * time.Hour)})
	second := seedArticle(t, d, social, articleSpec{Title: "Second", PublishedAt: now.Add(-time.Hour)})
	copied := seedArticle(t, d, social, articleSpec{Title: "Copied", PublishedAt: now})
	cluster := seedCluster(t, d, "Shared", now, first, wire, second, copied)
	setSourceGroup(t, d, first, first, "")
	setSourceGroup(t, d, wire, wire, "")
	setSourceGroup(t, d, second, second, "")
	setSourceGroup(t, d, copied, wire, "reprint")
	execSeed(t, d, `UPDATE story_clusters SET independent_source_count = 2 WHERE id = ?`, cluster)

	got := getComparison(t, d, cluster)
	if len(got.Groups) != *got.IndependentSourceCount {
		t.Fatalf("%d groups for %d independent sources: %+v", len(got.Groups), *got.IndependentSourceCount, got.Groups)
	}
	if !reflect.DeepEqual(got.Groups[0].SameFeedIDs, []int64{second}) || !reflect.DeepEqual(got.Groups[1].ReprintIDs, []int64{copied}) {
		t.Fatalf("groups = %+v, want the shared feed's own links together", got.Groups)
	}
}

// A source waiting to be grouped again must not be presented as independent.
func TestClusterComparisonUngroupedAndMissingRepresentative(t *testing.T) {
	d := db.NewTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	grouped := seedArticle(t, d, seedFeed(t, d, "A"), articleSpec{Title: "One", PublishedAt: now.Add(-time.Hour)})
	ungrouped := seedArticle(t, d, seedFeed(t, d, "B"), articleSpec{Title: "Two", PublishedAt: now})
	cluster := seedCluster(t, d, "Pending", now, grouped, ungrouped)
	setSourceGroup(t, d, grouped, 99999, "reprint")
	execSeed(t, d, `UPDATE story_clusters SET independent_source_count = 1 WHERE id = ?`, cluster)

	got := getComparison(t, d, cluster)
	if got.IndependentSourceCount != nil || got.Status != "none" {
		t.Fatalf("comparison = %+v, want an unknown count", got)
	}
	if len(got.Groups) != 2 || got.Groups[0].ArticleID != grouped || got.Groups[1].ArticleID != ungrouped {
		t.Fatalf("groups = %+v, want every article represented by one that exists", got.Groups)
	}
	if len(got.Groups[0].ReprintIDs) != 0 {
		t.Fatalf("group = %+v lists its own representative as a copy", got.Groups[0])
	}
}

func TestClusterComparisonUnknownCluster(t *testing.T) {
	_, err := service.NewComparisonService(db.NewTestDB(t)).GetClusterComparison(context.Background(), 404)
	if !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}
