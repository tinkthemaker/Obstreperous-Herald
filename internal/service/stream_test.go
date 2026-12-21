package service_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

func insertID(t *testing.T, d *db.DB, sql string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := d.WriteQueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		t.Fatalf("insert seed row: %v\nSQL: %s", err, sql)
	}
	return id
}

func execSeed(t *testing.T, d *db.DB, sql string, args ...any) {
	t.Helper()
	if _, err := d.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec seed statement: %v\nSQL: %s", err, sql)
	}
}

func seedFeed(t *testing.T, d *db.DB, title string) int64 {
	t.Helper()
	slug := strings.ToLower(strings.ReplaceAll(title, " ", "-"))
	return insertID(t, d,
		`INSERT INTO feeds (url, title) VALUES (?, ?) RETURNING id`,
		"https://example.com/"+slug+".xml", title)
}

func seedTopic(t *testing.T, d *db.DB, slug, name string) int64 {
	t.Helper()
	return insertID(t, d,
		`INSERT INTO topics (slug, name, description) VALUES (?, ?, ?) RETURNING id`,
		slug, name, name+" description")
}

type articleSpec struct {
	Title         string
	Author        string
	ContentHTML   string
	ContentText   string
	ExtractedHTML string
	ExtractedText string
	PublishedAt   time.Time
	IsRead        bool
	IsSaved       bool
	SavedAt       *time.Time
}

func seedArticle(t *testing.T, d *db.DB, feedID int64, spec articleSpec) int64 {
	t.Helper()
	slug := strings.ToLower(strings.ReplaceAll(spec.Title, " ", "-"))
	return insertID(t, d, `
		INSERT INTO articles (feed_id, guid, url, title, author, content_html, content_text, extracted_html, extracted_text, published_at, is_read, is_saved, saved_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id`,
		feedID, spec.Title, "https://example.com/articles/"+slug,
		spec.Title, spec.Author, spec.ContentHTML, spec.ContentText,
		spec.ExtractedHTML, spec.ExtractedText,
		db.FormatTime(spec.PublishedAt), spec.IsRead, spec.IsSaved, db.FormatNullTime(spec.SavedAt))
}

func addArticleTopic(t *testing.T, d *db.DB, articleID, topicID int64, confidence float32) {
	t.Helper()
	execSeed(t, d,
		`INSERT INTO article_topics (article_id, topic_id, confidence) VALUES (?, ?, ?)`,
		articleID, topicID, confidence)
}

func setArticleScore(t *testing.T, d *db.DB, articleID int64, affinity float32, dimmed bool) {
	t.Helper()
	execSeed(t, d,
		`INSERT INTO article_scores (article_id, affinity_score, is_dimmed) VALUES (?, ?, ?)`,
		articleID, affinity, dimmed)
}

func addFeedback(t *testing.T, d *db.DB, targetType string, targetID int64, value int16) {
	t.Helper()
	execSeed(t, d,
		`INSERT INTO feedback (target_type, target_id, value) VALUES (?, ?, ?)`,
		targetType, targetID, value)
}

func seedCluster(t *testing.T, d *db.DB, headline string, lastPublished time.Time, articleIDs ...int64) int64 {
	t.Helper()
	clusterID := insertID(t, d, `
		INSERT INTO story_clusters (headline, overview_html, first_published_at, last_published_at)
		VALUES (?, ?, ?, ?)
		RETURNING id`,
		headline, "<p>"+headline+"</p>", db.FormatTime(lastPublished.Add(-time.Hour)), db.FormatTime(lastPublished))
	for _, articleID := range articleIDs {
		execSeed(t, d,
			`INSERT INTO story_cluster_articles (cluster_id, article_id) VALUES (?, ?)`,
			clusterID, articleID)
	}
	return clusterID
}

func sidebarTopic(t *testing.T, sidebar *model.SidebarData, id int64) model.SidebarTopic {
	t.Helper()
	for _, topic := range sidebar.Topics {
		if topic.ID == id {
			return topic
		}
	}
	t.Fatalf("sidebar topic %d not found in %+v", id, sidebar.Topics)
	return model.SidebarTopic{}
}

func sidebarFeed(t *testing.T, sidebar *model.SidebarData, id int64) model.SidebarFeed {
	t.Helper()
	for _, feed := range sidebar.Feeds {
		if feed.ID == id {
			return feed
		}
	}
	t.Fatalf("sidebar feed %d not found in %+v", id, sidebar.Feeds)
	return model.SidebarFeed{}
}

func streamItem(t *testing.T, page *model.StreamPage, kind string, id int64) model.StreamItem {
	t.Helper()
	for _, item := range page.Items {
		if item.Kind == kind && item.ID == id {
			return item
		}
	}
	t.Fatalf("%s item %d not found; page has %d items: %+v", kind, id, len(page.Items), page.Items)
	return model.StreamItem{}
}

func pageItemIDs(page *model.StreamPage) []int64 {
	ids := make([]int64, 0, len(page.Items))
	for _, item := range page.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func requireItemIDs(t *testing.T, page *model.StreamPage, want []int64) {
	t.Helper()
	if got := pageItemIDs(page); !slices.Equal(got, want) {
		t.Fatalf("stream item IDs = %v, want %v", got, want)
	}
}

// TestStreamMultiTopicClusterAndSharedUnreadCounts proves that a story
// cluster is one triage unit for AllUnread while each topic that shares a
// member article still counts it, and that cluster unread state only clears
// when every member is read.
func TestStreamMultiTopicClusterAndSharedUnreadCounts(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feedA := seedFeed(t, d, "Alpha Feed")
	feedB := seedFeed(t, d, "Beta Feed")
	feedC := seedFeed(t, d, "Gamma Feed")
	feedD := seedFeed(t, d, "Delta Feed")

	topic1 := seedTopic(t, d, "topic-one", "Topic One")
	topic2 := seedTopic(t, d, "topic-two", "Topic Two")

	articleA := seedArticle(t, d, feedA, articleSpec{
		Title:       "Cluster article A",
		ContentText: "Deep coverage of the shared event.",
		PublishedAt: now.Add(-3 * time.Hour),
	})
	articleB := seedArticle(t, d, feedB, articleSpec{
		Title:       "Cluster article B",
		ContentText: "A second outlet reports on the shared event.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	articleC := seedArticle(t, d, feedC, articleSpec{
		Title:       "Cluster article C",
		ContentText: "A third outlet covers the shared event too.",
		PublishedAt: now.Add(-time.Hour),
	})
	standalone := seedArticle(t, d, feedD, articleSpec{
		Title:       "Standalone topic article",
		ContentText: "Only one feed carried this item.",
		PublishedAt: now.Add(-30 * time.Minute),
	})

	clusterID := seedCluster(t, d, "Shared event", now.Add(-time.Hour), articleA, articleB, articleC)

	addArticleTopic(t, d, articleA, topic1, 0.9)
	addArticleTopic(t, d, articleB, topic2, 0.8)
	addArticleTopic(t, d, articleC, topic1, 0.7)
	addArticleTopic(t, d, articleC, topic2, 0.6)
	addArticleTopic(t, d, standalone, topic1, 0.95)

	sidebar, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar: %v", err)
	}
	if sidebar.AllUnread != 2 {
		t.Errorf("AllUnread = %d, want 2 (one cluster plus one unclustered article)", sidebar.AllUnread)
	}
	if sidebar.SavedCount != 0 {
		t.Errorf("SavedCount = %d, want 0", sidebar.SavedCount)
	}
	topicOne := sidebarTopic(t, sidebar, topic1)
	if topicOne.UnreadCount != 2 {
		t.Errorf("Topic One UnreadCount = %d, want 2 (cluster plus unclustered article)", topicOne.UnreadCount)
	}
	if topicOne.SortScore != 2 {
		t.Errorf("Topic One SortScore = %v, want 2", topicOne.SortScore)
	}
	topicTwo := sidebarTopic(t, sidebar, topic2)
	if topicTwo.UnreadCount != 1 {
		t.Errorf("Topic Two UnreadCount = %d, want 1 (shared cluster counted once)", topicTwo.UnreadCount)
	}
	if topicTwo.SortScore != 1 {
		t.Errorf("Topic Two SortScore = %v, want 1", topicTwo.SortScore)
	}

	rows, err := d.Query(ctx,
		`SELECT feed_id, count(*) FROM articles WHERE NOT is_read GROUP BY feed_id`)
	if err != nil {
		t.Fatalf("query raw feed unread counts: %v", err)
	}
	rawUnread := map[int64]int{}
	for rows.Next() {
		var feedID int64
		var count int
		if err := rows.Scan(&feedID, &count); err != nil {
			t.Fatalf("scan raw feed unread count: %v", err)
		}
		rawUnread[feedID] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate raw feed unread counts: %v", err)
	}
	rows.Close()
	if len(sidebar.Feeds) != 4 {
		t.Fatalf("sidebar feeds = %d, want 4", len(sidebar.Feeds))
	}
	for _, feed := range sidebar.Feeds {
		if feed.UnreadCount != rawUnread[feed.ID] {
			t.Errorf("feed %q UnreadCount = %d, raw unread articles = %d", feed.Title, feed.UnreadCount, rawUnread[feed.ID])
		}
		if feed.UnreadCount != 1 {
			t.Errorf("feed %q UnreadCount = %d, want 1", feed.Title, feed.UnreadCount)
		}
	}

	page, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream all/unread: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("all/unread stream items = %d, want 2 (cluster plus standalone)", len(page.Items))
	}
	clusterItem := streamItem(t, page, "cluster", clusterID)
	if clusterItem.IsRead {
		t.Error("cluster IsRead = true with unread members")
	}
	if clusterItem.ArticleCount != 3 {
		t.Errorf("cluster ArticleCount = %d, want 3", clusterItem.ArticleCount)
	}
	if clusterItem.DistinctFeedCount != 3 {
		t.Errorf("cluster DistinctFeedCount = %d, want 3", clusterItem.DistinctFeedCount)
	}

	// Marking a single member read must leave the cluster unread and must not
	// change the cluster's contribution to either topic.
	execSeed(t, d, `UPDATE articles SET is_read = true WHERE id = ?`, articleC)

	sidebar, err = svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar after one read: %v", err)
	}
	topicOne = sidebarTopic(t, sidebar, topic1)
	topicTwo = sidebarTopic(t, sidebar, topic2)
	if topicOne.UnreadCount != 2 {
		t.Errorf("Topic One UnreadCount after one member read = %d, want 2", topicOne.UnreadCount)
	}
	if topicTwo.UnreadCount != 1 {
		t.Errorf("Topic Two UnreadCount after one member read = %d, want 1", topicTwo.UnreadCount)
	}

	page, err = svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream all/unread after one read: %v", err)
	}
	clusterItem = streamItem(t, page, "cluster", clusterID)
	if clusterItem.IsRead {
		t.Error("cluster IsRead = true with one read and two unread members")
	}

	// With every member read, the cluster stops contributing entirely.
	execSeed(t, d, `UPDATE articles SET is_read = true WHERE id IN (SELECT value FROM json_each(?))`,
		db.JSONInt64s([]int64{articleA, articleB, articleC}))

	sidebar, err = svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar after all read: %v", err)
	}
	if sidebar.AllUnread != 1 {
		t.Errorf("AllUnread after all cluster members read = %d, want 1", sidebar.AllUnread)
	}
	topicOne = sidebarTopic(t, sidebar, topic1)
	topicTwo = sidebarTopic(t, sidebar, topic2)
	if topicOne.UnreadCount != 1 {
		t.Errorf("Topic One UnreadCount after all cluster members read = %d, want 1", topicOne.UnreadCount)
	}
	if topicTwo.UnreadCount != 0 {
		t.Errorf("Topic Two UnreadCount after all cluster members read = %d, want 0", topicTwo.UnreadCount)
	}

	page, err = svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream all/unread after all read: %v", err)
	}
	requireItemIDs(t, page, []int64{standalone})
	if page.Items[0].Kind != "article" {
		t.Errorf("remaining item kind = %q, want article", page.Items[0].Kind)
	}

	topicTwoPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "topic", ScopeID: topic2, Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream topic two/unread after all read: %v", err)
	}
	if len(topicTwoPage.Items) != 0 {
		t.Errorf("topic two unread stream items = %d, want 0: %+v", len(topicTwoPage.Items), topicTwoPage.Items)
	}
	topicOnePage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "topic", ScopeID: topic1, Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream topic one/unread after all read: %v", err)
	}
	requireItemIDs(t, topicOnePage, []int64{standalone})
}

// TestStreamRankedVsChronoAndDimmedOrdering proves ranked mode keeps every
// non-dimmed item above every dimmed one even when the dimmed item has the
// higher raw rank score, while chrono mode is a strict published_at ordering
// that leaves dimmed items in place.
func TestStreamRankedVsChronoAndDimmedOrdering(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feed := seedFeed(t, d, "Ordering Feed")

	plainRecent := seedArticle(t, d, feed, articleSpec{
		Title:       "Plain recent",
		ContentText: "No affinity boost.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	setArticleScore(t, d, plainRecent, 0, false)

	affinityOlder := seedArticle(t, d, feed, articleSpec{
		Title:       "Affinity older",
		ContentText: "High affinity but older.",
		PublishedAt: now.Add(-10 * time.Hour),
	})
	setArticleScore(t, d, affinityOlder, 0.5, false)

	dimmedTop := seedArticle(t, d, feed, articleSpec{
		Title:       "Dimmed top",
		ContentText: "Highest raw score but dimmed.",
		PublishedAt: now,
	})
	setArticleScore(t, d, dimmedTop, 0.9, true)

	dimmedOld := seedArticle(t, d, feed, articleSpec{
		Title:       "Dimmed old",
		ContentText: "Dimmed and old.",
		PublishedAt: now.Add(-30 * time.Hour),
	})
	setArticleScore(t, d, dimmedOld, 0.1, true)

	ranked, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all", Sort: "ranked"})
	if err != nil {
		t.Fatalf("GetStream ranked: %v", err)
	}
	requireItemIDs(t, ranked, []int64{affinityOlder, plainRecent, dimmedTop, dimmedOld})
	wantDimmed := map[int64]bool{
		affinityOlder: false,
		plainRecent:   false,
		dimmedTop:     true,
		dimmedOld:     true,
	}
	for i, item := range ranked.Items {
		if item.IsDimmed != wantDimmed[item.ID] {
			t.Errorf("ranked item %d IsDimmed = %v, want %v", item.ID, item.IsDimmed, wantDimmed[item.ID])
		}
		if i < 2 && item.IsDimmed {
			t.Errorf("ranked item %d at position %d is dimmed among non-dimmed items", item.ID, i)
		}
		if i >= 2 && !item.IsDimmed {
			t.Errorf("ranked item %d at position %d is not dimmed among dimmed items", item.ID, i)
		}
	}

	dimmedItem := streamItem(t, ranked, "article", dimmedTop)
	plainItem := streamItem(t, ranked, "article", plainRecent)
	if dimmedItem.RankScore <= plainItem.RankScore {
		t.Fatalf("dimmed top RankScore = %f, plain recent RankScore = %f; want dimmed raw score higher",
			dimmedItem.RankScore, plainItem.RankScore)
	}
	olderItem := streamItem(t, ranked, "article", affinityOlder)
	if olderItem.RankScore <= plainItem.RankScore {
		t.Errorf("affinity older RankScore = %f, plain recent RankScore = %f; want affinity older higher",
			olderItem.RankScore, plainItem.RankScore)
	}
	oldDimmedItem := streamItem(t, ranked, "article", dimmedOld)
	if dimmedItem.RankScore <= oldDimmedItem.RankScore {
		t.Errorf("dimmed top RankScore = %f, dimmed old RankScore = %f; want dimmed top higher",
			dimmedItem.RankScore, oldDimmedItem.RankScore)
	}

	chrono, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all", Sort: "chrono"})
	if err != nil {
		t.Fatalf("GetStream chrono: %v", err)
	}
	requireItemIDs(t, chrono, []int64{dimmedTop, plainRecent, affinityOlder, dimmedOld})
	for _, item := range chrono.Items {
		if item.IsDimmed != wantDimmed[item.ID] {
			t.Errorf("chrono item %d IsDimmed = %v, want %v", item.ID, item.IsDimmed, wantDimmed[item.ID])
		}
	}
}

// TestStreamFullTextSearchAndSavedScope proves full-text search matches both
// content_text and extracted_text, and that the saved scope is a flat saved
// article list ordered by saved_at when sorted chrono.
func TestStreamFullTextSearchAndSavedScope(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feed := seedFeed(t, d, "Search Feed")

	contentMatch := seedArticle(t, d, feed, articleSpec{
		Title:       "Nixie story",
		ContentText: "A restored nixie tube display glows on the shelf.",
		PublishedAt: now.Add(-time.Hour),
	})
	extractedMatch := seedArticle(t, d, feed, articleSpec{
		Title:         "Clock build",
		ExtractedText: "The nixie driver board arrived today.",
		PublishedAt:   now.Add(-2 * time.Hour),
	})
	nonMatch := seedArticle(t, d, feed, articleSpec{
		Title:       "Garden notes",
		ContentText: "Tomatoes and basil are thriving.",
		PublishedAt: now.Add(-3 * time.Hour),
	})

	page, err := svc.GetStream(ctx, model.StreamQuery{
		Scope:  "all",
		Filter: "all",
		Query:  "nixie",
	})
	if err != nil {
		t.Fatalf("GetStream search: %v", err)
	}
	requireItemIDs(t, page, []int64{contentMatch, extractedMatch})
	if slices.Contains(pageItemIDs(page), nonMatch) {
		t.Errorf("search page contains non-matching article %d", nonMatch)
	}

	savedNewAt := now.Add(-time.Hour)
	savedMidAt := now.Add(-2 * time.Hour)
	savedOldAt := now.Add(-3 * time.Hour)
	savedNew := seedArticle(t, d, feed, articleSpec{
		Title:       "Saved newest",
		ContentText: "Saved most recently.",
		PublishedAt: now.Add(-30 * time.Hour),
		IsSaved:     true,
		SavedAt:     &savedNewAt,
	})
	savedMid := seedArticle(t, d, feed, articleSpec{
		Title:       "Saved middle",
		ContentText: "Saved in the middle and already read.",
		PublishedAt: now.Add(-20 * time.Hour),
		IsRead:      true,
		IsSaved:     true,
		SavedAt:     &savedMidAt,
	})
	savedOld := seedArticle(t, d, feed, articleSpec{
		Title:       "Saved oldest",
		ContentText: "Saved first.",
		PublishedAt: now.Add(-10 * time.Hour),
		IsSaved:     true,
		SavedAt:     &savedOldAt,
	})
	unsaved := seedArticle(t, d, feed, articleSpec{
		Title:       "Unsaved",
		ContentText: "Never saved.",
		PublishedAt: now.Add(-40 * time.Hour),
	})

	savedPage, err := svc.GetStream(ctx, model.StreamQuery{
		Scope:  "saved",
		Sort:   "chrono",
		Filter: "unread",
	})
	if err != nil {
		t.Fatalf("GetStream saved chrono: %v", err)
	}
	// filter=unread drops the already-read saved item.
	requireItemIDs(t, savedPage, []int64{savedNew, savedOld})
	if slices.Contains(pageItemIDs(savedPage), unsaved) {
		t.Errorf("saved page contains unsaved article %d", unsaved)
	}

	savedAll, err := svc.GetStream(ctx, model.StreamQuery{
		Scope:  "saved",
		Sort:   "chrono",
		Filter: "all",
	})
	if err != nil {
		t.Fatalf("GetStream saved all chrono: %v", err)
	}
	// filter=all includes archived (read) saved items, newest saved first.
	requireItemIDs(t, savedAll, []int64{savedNew, savedMid, savedOld})
	if !savedAll.Items[1].IsRead {
		t.Error("saved all page dropped saved middle read state, want IsRead=true")
	}
}

// TestStreamSavedScopeDefaultsToChrono proves the saved scope orders by
// saved_at DESC when the caller omits sort.
func TestStreamSavedScopeDefaultsToChrono(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feed := seedFeed(t, d, "Saved Default Feed")
	firstSavedAt := now.Add(-3 * time.Hour)
	secondSavedAt := now.Add(-2 * time.Hour)
	thirdSavedAt := now.Add(-time.Hour)
	// Publication order is the reverse of save order, so a ranked default
	// would return a different ordering.
	firstSaved := seedArticle(t, d, feed, articleSpec{
		Title:       "Saved first",
		ContentText: "Saved first body.",
		PublishedAt: now.Add(-30 * time.Minute),
		IsSaved:     true,
		SavedAt:     &firstSavedAt,
	})
	secondSaved := seedArticle(t, d, feed, articleSpec{
		Title:       "Saved second",
		ContentText: "Saved second body.",
		PublishedAt: now.Add(-2 * time.Hour),
		IsSaved:     true,
		SavedAt:     &secondSavedAt,
	})
	thirdSaved := seedArticle(t, d, feed, articleSpec{
		Title:       "Saved third",
		ContentText: "Saved third body.",
		PublishedAt: now.Add(-3 * time.Hour),
		IsSaved:     true,
		SavedAt:     &thirdSavedAt,
	})

	page, err := svc.GetStream(ctx, model.StreamQuery{Scope: "saved"})
	if err != nil {
		t.Fatalf("GetStream saved default sort: %v", err)
	}
	requireItemIDs(t, page, []int64{thirdSaved, secondSaved, firstSaved})
}

// TestStreamClusterSearchMatchesMemberFields proves full-text search in the
// all scope matches a clustered member's title, content_text, and
// extracted_text, returning the cluster rather than splitting out its members.
func TestStreamClusterSearchMatchesMemberFields(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feedA := seedFeed(t, d, "Cluster Search A")
	feedB := seedFeed(t, d, "Cluster Search B")
	feedC := seedFeed(t, d, "Cluster Search C")

	titleMatch := seedArticle(t, d, feedA, articleSpec{
		Title:       "Zorblax probe returns",
		ContentText: "Routine coverage.",
		PublishedAt: now.Add(-time.Hour),
	})
	contentMatch := seedArticle(t, d, feedB, articleSpec{
		Title:       "Second outlet report",
		ContentText: "The quibble array finally powered on.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	extractedMatch := seedArticle(t, d, feedC, articleSpec{
		Title:         "Third outlet analysis",
		ExtractedText: "Engineers described a flarn cascade in detail.",
		PublishedAt:   now.Add(-3 * time.Hour),
	})
	clusterID := seedCluster(t, d, "Member field cluster", now.Add(-time.Hour), titleMatch, contentMatch, extractedMatch)

	seedArticle(t, d, feedA, articleSpec{
		Title:       "Unsearchable post",
		ContentText: "No matching terms here.",
		PublishedAt: now.Add(-4 * time.Hour),
	})

	for _, query := range []string{"zorblax", "quibble", "flarn"} {
		page, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all", Query: query})
		if err != nil {
			t.Fatalf("GetStream cluster search %q: %v", query, err)
		}
		if len(page.Items) != 1 {
			t.Fatalf("cluster search %q items = %+v, want only the matching cluster", query, page.Items)
		}
		item := page.Items[0]
		if item.Kind != "cluster" || item.ID != clusterID {
			t.Errorf("cluster search %q item = %s %d, want cluster %d", query, item.Kind, item.ID, clusterID)
		}
		if item.ArticleCount != 3 {
			t.Errorf("cluster search %q ArticleCount = %d, want 3", query, item.ArticleCount)
		}
	}
}

// TestStreamPunctuationOnlySearchReturnsEmpty proves punctuation-only queries
// yield an empty page with no FTS5 syntax error on both the cluster path (all
// scope) and the flat article path (feed scope), even though matching rows
// exist.
func TestStreamPunctuationOnlySearchReturnsEmpty(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feed := seedFeed(t, d, "Punctuation Feed")
	member := seedArticle(t, d, feed, articleSpec{
		Title:       "Punctuation cluster member",
		ContentText: "Body text with punctuation.",
		PublishedAt: now.Add(-time.Hour),
	})
	seedCluster(t, d, "Punctuation cluster", now.Add(-time.Hour), member)
	seedArticle(t, d, feed, articleSpec{
		Title:       "Punctuation standalone",
		ContentText: "Another body with punctuation.",
		PublishedAt: now.Add(-2 * time.Hour),
	})

	for _, query := range []string{"!!!", "---"} {
		allPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all", Query: query})
		if err != nil {
			t.Fatalf("GetStream all scope with query %q: %v", query, err)
		}
		if len(allPage.Items) != 0 {
			t.Errorf("all scope with query %q returned %d items, want 0: %+v", query, len(allPage.Items), allPage.Items)
		}

		feedPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "feed", ScopeID: feed, Filter: "all", Query: query})
		if err != nil {
			t.Fatalf("GetStream feed scope with query %q: %v", query, err)
		}
		if len(feedPage.Items) != 0 {
			t.Errorf("feed scope with query %q returned %d items, want 0: %+v", query, len(feedPage.Items), feedPage.Items)
		}
	}
}

// TestStreamFeedScopeAndClusterFeedback covers the feed scope's flat article
// list and explicit cluster feedback overriding the member mean.
func TestStreamFeedScopeAndClusterFeedback(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	categoryID := insertID(t, d, `INSERT INTO categories (name) VALUES (?) RETURNING id`, "News")
	feedOne := seedFeed(t, d, "Feed One")
	feedTwo := seedFeed(t, d, "Feed Two")
	execSeed(t, d,
		`UPDATE feeds SET category_id = ?, last_error = 'boom', error_count = 2, paused = true WHERE id = ?`,
		categoryID, feedOne)

	topicOne := seedTopic(t, d, "topic-one", "Topic One")
	topicTwo := seedTopic(t, d, "topic-two", "Topic Two")

	clusterOneA := seedArticle(t, d, feedOne, articleSpec{
		Title:       "Cluster one A",
		ContentText: "A substantial report from the first outlet.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	clusterOneB := seedArticle(t, d, feedOne, articleSpec{
		Title:       "Cluster one B",
		ContentText: "A shorter report from the same feed.",
		PublishedAt: now.Add(-3 * time.Hour),
	})
	standaloneUnread := seedArticle(t, d, feedOne, articleSpec{
		Title:       "Standalone unread",
		ContentText: "Only this feed carried it.",
		PublishedAt: now.Add(-4 * time.Hour),
	})
	standaloneRead := seedArticle(t, d, feedOne, articleSpec{
		Title:       "Standalone read",
		ContentText: "Already read.",
		PublishedAt: now.Add(-5 * time.Hour),
		IsRead:      true,
	})
	otherFeedArticle := seedArticle(t, d, feedTwo, articleSpec{
		Title:       "Other feed article",
		ContentText: "Not part of feed one.",
		PublishedAt: now.Add(-6 * time.Hour),
	})
	dimmedMember := seedArticle(t, d, feedTwo, articleSpec{
		Title:       "Dimmed cluster member",
		ContentText: "Member of a dimmed cluster.",
		PublishedAt: now.Add(-7 * time.Hour),
	})

	clusterOne := seedCluster(t, d, "Cluster one", now.Add(-2*time.Hour), clusterOneA, clusterOneB)
	clusterTwo := seedCluster(t, d, "Cluster two", now.Add(-7*time.Hour), dimmedMember)

	addArticleTopic(t, d, clusterOneA, topicOne, 0.9)
	addArticleTopic(t, d, standaloneUnread, topicOne, 0.8)
	addArticleTopic(t, d, standaloneRead, topicOne, 0.7)
	addArticleTopic(t, d, otherFeedArticle, topicTwo, 0.6)
	addArticleTopic(t, d, dimmedMember, topicTwo, 0.5)
	setArticleScore(t, d, clusterOneA, 0.5, false)
	setArticleScore(t, d, clusterOneB, 0.1, false)
	addFeedback(t, d, "cluster", clusterOne, 1)
	addFeedback(t, d, "cluster", clusterTwo, -1)

	feedUnread, err := svc.GetStream(ctx, model.StreamQuery{Scope: "feed", ScopeID: feedOne, Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream feed unread: %v", err)
	}
	feedUnreadIDs := pageItemIDs(feedUnread)
	slices.Sort(feedUnreadIDs)
	wantFeedUnread := []int64{clusterOneA, clusterOneB, standaloneUnread}
	slices.Sort(wantFeedUnread)
	if !slices.Equal(feedUnreadIDs, wantFeedUnread) {
		t.Errorf("feed unread article IDs = %v, want %v", feedUnreadIDs, wantFeedUnread)
	}
	for _, item := range feedUnread.Items {
		if item.Kind != "article" {
			t.Errorf("feed scope item %d kind = %q, want article", item.ID, item.Kind)
		}
	}

	feedAll, err := svc.GetStream(ctx, model.StreamQuery{Scope: "feed", ScopeID: feedOne, Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream feed all: %v", err)
	}
	feedAllIDs := pageItemIDs(feedAll)
	slices.Sort(feedAllIDs)
	wantFeedAll := []int64{clusterOneA, clusterOneB, standaloneUnread, standaloneRead}
	slices.Sort(wantFeedAll)
	if !slices.Equal(feedAllIDs, wantFeedAll) {
		t.Errorf("feed all article IDs = %v, want %v", feedAllIDs, wantFeedAll)
	}

	// Once every member of cluster one is read, topic scope filter=all still
	// includes it because a member is assigned to the topic.
	execSeed(t, d, `UPDATE articles SET is_read = true WHERE id IN (SELECT value FROM json_each(?))`,
		db.JSONInt64s([]int64{clusterOneA, clusterOneB}))

	topicAll, err := svc.GetStream(ctx, model.StreamQuery{Scope: "topic", ScopeID: topicOne, Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream topic all: %v", err)
	}
	clusterItem := streamItem(t, topicAll, "cluster", clusterOne)
	if !clusterItem.IsRead {
		t.Error("cluster IsRead = false with every member read")
	}
	if clusterItem.FeedbackValue != 1 {
		t.Errorf("cluster FeedbackValue = %d, want 1", clusterItem.FeedbackValue)
	}
	if clusterItem.AffinityScore != 1 {
		t.Errorf("cluster AffinityScore = %v, want 1 from explicit feedback override", clusterItem.AffinityScore)
	}
	if clusterItem.IsDimmed {
		t.Error("cluster IsDimmed = true with positive explicit feedback and no dimmed members")
	}
	streamItem(t, topicAll, "article", standaloneUnread)
	streamItem(t, topicAll, "article", standaloneRead)

	topicUnread, err := svc.GetStream(ctx, model.StreamQuery{Scope: "topic", ScopeID: topicOne, Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream topic unread: %v", err)
	}
	requireItemIDs(t, topicUnread, []int64{standaloneUnread})

	allPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all", Sort: "ranked"})
	if err != nil {
		t.Fatalf("GetStream all ranked: %v", err)
	}
	dimmedCluster := streamItem(t, allPage, "cluster", clusterTwo)
	if !dimmedCluster.IsDimmed {
		t.Error("cluster IsDimmed = false with explicit cluster feedback -1")
	}
	if dimmedCluster.FeedbackValue != -1 {
		t.Errorf("dimmed cluster FeedbackValue = %d, want -1", dimmedCluster.FeedbackValue)
	}
	if dimmedCluster.AffinityScore != -1 {
		t.Errorf("dimmed cluster AffinityScore = %v, want -1", dimmedCluster.AffinityScore)
	}
	last := allPage.Items[len(allPage.Items)-1]
	if last.Kind != "cluster" || last.ID != clusterTwo {
		t.Errorf("last ranked item = %s %d, want the dimmed cluster %d", last.Kind, last.ID, clusterTwo)
	}

	sidebar, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar: %v", err)
	}
	feedRow := sidebarFeed(t, sidebar, feedOne)
	if feedRow.CategoryName != "News" {
		t.Errorf("feed CategoryName = %q, want News", feedRow.CategoryName)
	}
	if feedRow.LastError != "boom" {
		t.Errorf("feed LastError = %q, want boom", feedRow.LastError)
	}
	if feedRow.ErrorCount != 2 {
		t.Errorf("feed ErrorCount = %d, want 2", feedRow.ErrorCount)
	}
	if !feedRow.Paused {
		t.Error("feed Paused = false, want true")
	}
	if len(sidebar.Categories) != 1 || sidebar.Categories[0].ID != categoryID {
		t.Errorf("sidebar categories = %+v, want the seeded category", sidebar.Categories)
	}
}

// TestStreamCursorAndGetArticle covers cursor pagination, request validation,
// and the single-article view with derived scoring state.
func TestStreamCursorAndGetArticle(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feed := seedFeed(t, d, "Cursor Feed")
	topic := seedTopic(t, d, "topic-cursor", "Cursor Topic")

	articleIDs := make([]int64, 0, 5)
	for i := 0; i < 5; i++ {
		articleIDs = append(articleIDs, seedArticle(t, d, feed, articleSpec{
			Title:       fmt.Sprintf("Cursor article %d", i),
			ContentText: fmt.Sprintf("Body text for cursor article %d.", i),
			PublishedAt: now.Add(-time.Duration(i+1) * time.Hour),
		}))
	}
	setArticleScore(t, d, articleIDs[0], 0.4, false)
	addArticleTopic(t, d, articleIDs[0], topic, 0.9)
	addFeedback(t, d, "article", articleIDs[1], -1)

	query := model.StreamQuery{Scope: "all", Filter: "all", Sort: "chrono", Limit: 2}
	firstPage, err := svc.GetStream(ctx, query)
	if err != nil {
		t.Fatalf("GetStream first page: %v", err)
	}
	if !slices.Equal(pageItemIDs(firstPage), articleIDs[0:2]) {
		t.Fatalf("first page IDs = %v, want %v", pageItemIDs(firstPage), articleIDs[0:2])
	}
	if !firstPage.HasMore || firstPage.NextCursor == "" {
		t.Errorf("first page HasMore = %v NextCursor = %q, want more with a cursor", firstPage.HasMore, firstPage.NextCursor)
	}

	query.Cursor = firstPage.NextCursor
	secondPage, err := svc.GetStream(ctx, query)
	if err != nil {
		t.Fatalf("GetStream second page: %v", err)
	}
	if !slices.Equal(pageItemIDs(secondPage), articleIDs[2:4]) {
		t.Fatalf("second page IDs = %v, want %v", pageItemIDs(secondPage), articleIDs[2:4])
	}
	if !secondPage.HasMore || secondPage.NextCursor == "" {
		t.Errorf("second page HasMore = %v NextCursor = %q, want more with a cursor", secondPage.HasMore, secondPage.NextCursor)
	}

	query.Cursor = secondPage.NextCursor
	thirdPage, err := svc.GetStream(ctx, query)
	if err != nil {
		t.Fatalf("GetStream third page: %v", err)
	}
	if !slices.Equal(pageItemIDs(thirdPage), articleIDs[4:]) {
		t.Fatalf("third page IDs = %v, want %v", pageItemIDs(thirdPage), articleIDs[4:])
	}
	if thirdPage.HasMore || thirdPage.NextCursor != "" {
		t.Errorf("third page HasMore = %v NextCursor = %q, want final page", thirdPage.HasMore, thirdPage.NextCursor)
	}

	invalidQueries := []model.StreamQuery{
		{Scope: "", Filter: "all"},
		{Scope: "bogus", Filter: "all"},
		{Scope: "all", Sort: "bogus", Filter: "all"},
		{Scope: "all", Filter: "bogus"},
		{Scope: "topic", Filter: "all"},
		{Scope: "feed", Filter: "all"},
		{Scope: "all", Filter: "all", Cursor: "!!!!"},
	}
	for _, invalid := range invalidQueries {
		if _, err := svc.GetStream(ctx, invalid); !errors.Is(err, service.ErrInvalidInput) {
			t.Errorf("GetStream(%+v) error = %v, want ErrInvalidInput", invalid, err)
		}
	}

	article, err := svc.GetArticle(ctx, articleIDs[0])
	if err != nil {
		t.Fatalf("GetArticle scored article: %v", err)
	}
	if article.FeedTitle != "Cursor Feed" {
		t.Errorf("GetArticle FeedTitle = %q, want Cursor Feed", article.FeedTitle)
	}
	if article.AffinityScore != 0.4 {
		t.Errorf("GetArticle AffinityScore = %v, want 0.4", article.AffinityScore)
	}
	if article.IsDimmed {
		t.Error("GetArticle IsDimmed = true, want false")
	}
	if article.FeedbackValue != 0 {
		t.Errorf("GetArticle FeedbackValue = %d, want 0", article.FeedbackValue)
	}
	if len(article.Topics) != 1 || article.Topics[0].ID != topic {
		t.Errorf("GetArticle Topics = %+v, want the seeded topic", article.Topics)
	}

	dimmedArticle, err := svc.GetArticle(ctx, articleIDs[1])
	if err != nil {
		t.Fatalf("GetArticle dimmed article: %v", err)
	}
	if dimmedArticle.AffinityScore != -1 {
		t.Errorf("GetArticle dimmed AffinityScore = %v, want -1", dimmedArticle.AffinityScore)
	}
	if !dimmedArticle.IsDimmed {
		t.Error("GetArticle dimmed IsDimmed = false, want true")
	}
	if dimmedArticle.FeedbackValue != -1 {
		t.Errorf("GetArticle dimmed FeedbackValue = %d, want -1", dimmedArticle.FeedbackValue)
	}

	if _, err := svc.GetArticle(ctx, 999999999); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("GetArticle missing error = %v, want ErrNotFound", err)
	}
}

// TestStreamListingUsesCompactSnippetsAndFilterAllPagination proves stream
// rows carry a bounded snippet rather than the whole article body, and that
// filter=all pagination walks a flat stream in order.
func TestStreamListingUsesCompactSnippetsAndFilterAllPagination(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feed := seedFeed(t, d, "Snippet Feed")

	longText := strings.Repeat("Long article body sentence. ", 300)
	longArticle := insertID(t, d, `
		INSERT INTO articles (feed_id, guid, url, title, content_html, content_text, published_at)
		VALUES (?, 'long-guid', 'https://example.com/long', 'Long article', ?, ?, ?)
		RETURNING id`,
		feed, longText, longText, db.FormatTime(now.Add(-time.Hour)))

	wantOrder := []int64{longArticle}
	for i := 0; i < 6; i++ {
		id := seedArticle(t, d, feed, articleSpec{
			Title:       fmt.Sprintf("Short article %d", i),
			ContentText: fmt.Sprintf("Short body %d.", i),
			PublishedAt: now.Add(-time.Duration(i+2) * time.Hour),
		})
		wantOrder = append(wantOrder, id)
	}

	page, err := svc.GetStream(ctx, model.StreamQuery{
		Scope: "feed", ScopeID: feed, Filter: "all", Sort: "chrono",
	})
	if err != nil {
		t.Fatalf("GetStream feed chrono: %v", err)
	}
	item := streamItem(t, page, "article", longArticle)
	if want := longText[:360]; item.Snippet != want {
		t.Errorf("stream item Snippet = %q, want the first 360 characters of the body", item.Snippet)
	}
	if len(item.Snippet) != 360 {
		t.Errorf("stream item Snippet length = %d, want 360", len(item.Snippet))
	}

	got := []int64{}
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		page, err := svc.GetStream(ctx, model.StreamQuery{
			Scope: "all", Filter: "all", Sort: "chrono", Limit: 3, Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("GetStream all chrono page %d: %v", pages, err)
		}
		got = append(got, pageItemIDs(page)...)
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
	}
	if !slices.Equal(got, wantOrder) {
		t.Errorf("filter=all page IDs = %v, want %v", got, wantOrder)
	}
}

// TestStreamClusterMemberSnippetsPreviewHTMLAndLeadImage proves the river
// payload carries member snippets, inline previews for short posts, and lead
// images for the final page without exposing full article bodies.
func TestStreamClusterMemberSnippetsPreviewHTMLAndLeadImage(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	feed := seedFeed(t, d, "River Feed")

	pixelURL := "https://cdn.example.com/tracking-pixel.gif"
	memberOneHTML := `<p>First outlet coverage.</p><img src="` + pixelURL + `" width="1" height="1">`
	heroURL := "https://cdn.example.com/cluster-hero.jpg"
	memberTwoHTML := `<p>Second outlet coverage with a hero photo.</p><img src="` + heroURL + `" width="800" height="450" alt="hero">`

	memberOne := seedArticle(t, d, feed, articleSpec{
		Title:       "Cluster member with a pixel",
		ContentText: "The first outlet covers the shared event with a tracking pixel.",
		ContentHTML: memberOneHTML,
		PublishedAt: now.Add(-2 * time.Hour),
	})
	memberTwo := seedArticle(t, d, feed, articleSpec{
		Title:       "Cluster member with a hero image",
		ContentText: "The second outlet covers the shared event with a real hero photograph.",
		ContentHTML: memberTwoHTML,
		PublishedAt: now.Add(-90 * time.Minute),
	})
	clusterID := seedCluster(t, d, "Shared event", now.Add(-90*time.Minute), memberOne, memberTwo)

	shortText := strings.Repeat("Linkblog. ", 19) + "Last link." // exactly 200 characters
	thumbURL := "https://cdn.example.com/linkblog-thumb.jpg"
	shortHTML := `<p>Quick link: <a href="https://example.net/story">this story</a>.</p>` +
		`<img src="` + thumbURL + `" width="640" height="360">`
	shortID := seedArticle(t, d, feed, articleSpec{
		Title:       "Short linkblog",
		ContentText: shortText,
		ContentHTML: shortHTML,
		PublishedAt: now.Add(-30 * time.Minute),
	})

	longText := strings.Repeat("Longform essay body sentence. ", 100) // exactly 3000 characters
	essayURL := "https://cdn.example.com/essay-hero.jpg"
	longHTML := strings.Repeat("<p>"+strings.Repeat("x", 90)+"</p>", 85) +
		`<img src="` + essayURL + `" width="1200" height="630">`
	longID := seedArticle(t, d, feed, articleSpec{
		Title:       "Long essay",
		ContentText: longText,
		ContentHTML: longHTML,
		PublishedAt: now.Add(-3 * time.Hour),
	})

	page, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream all/all: %v", err)
	}

	clusterItem := streamItem(t, page, "cluster", clusterID)
	if clusterItem.ImageURL != heroURL {
		t.Errorf("cluster ImageURL = %q, want the member hero image %q", clusterItem.ImageURL, heroURL)
	}
	if len(clusterItem.Articles) != 2 {
		t.Fatalf("cluster member count = %d, want 2", len(clusterItem.Articles))
	}
	membersByID := make(map[int64]model.Article, len(clusterItem.Articles))
	for _, member := range clusterItem.Articles {
		if member.Snippet == "" {
			t.Errorf("cluster member %d Snippet is empty", member.ID)
		}
		if member.ContentHTML != "" {
			t.Errorf("cluster member %d ContentHTML = %q, want empty in the stream payload", member.ID, member.ContentHTML)
		}
		membersByID[member.ID] = member
	}
	if got := membersByID[memberOne].ImageURL; got != "" {
		t.Errorf("pixel-only member ImageURL = %q, want empty", got)
	}
	if got := membersByID[memberTwo].ImageURL; got != heroURL {
		t.Errorf("hero member ImageURL = %q, want %q", got, heroURL)
	}

	shortItem := streamItem(t, page, "article", shortID)
	if shortItem.PreviewHTML == "" {
		t.Error("short linkblog PreviewHTML is empty")
	}
	if shortItem.PreviewHTML != shortHTML {
		t.Errorf("short linkblog PreviewHTML = %q, want %q", shortItem.PreviewHTML, shortHTML)
	}
	if shortItem.ImageURL != thumbURL {
		t.Errorf("short linkblog ImageURL = %q, want %q", shortItem.ImageURL, thumbURL)
	}
	if shortItem.Snippet != shortText {
		t.Errorf("short linkblog Snippet = %q, want %q", shortItem.Snippet, shortText)
	}

	longItem := streamItem(t, page, "article", longID)
	if longItem.PreviewHTML != "" {
		t.Errorf("long essay PreviewHTML length = %d, want empty", len(longItem.PreviewHTML))
	}
	if longItem.Snippet == "" {
		t.Error("long essay Snippet is empty")
	}
	if len(longItem.Snippet) != 360 {
		t.Errorf("long essay Snippet length = %d, want 360", len(longItem.Snippet))
	}
	if longItem.ImageURL != essayURL {
		t.Errorf("long essay ImageURL = %q, want %q", longItem.ImageURL, essayURL)
	}

	shortArticle, err := svc.GetArticle(ctx, shortID)
	if err != nil {
		t.Fatalf("GetArticle short linkblog: %v", err)
	}
	if shortArticle.ImageURL != thumbURL {
		t.Errorf("GetArticle short linkblog ImageURL = %q, want %q", shortArticle.ImageURL, thumbURL)
	}
	longArticle, err := svc.GetArticle(ctx, longID)
	if err != nil {
		t.Fatalf("GetArticle long essay: %v", err)
	}
	if longArticle.ImageURL != essayURL {
		t.Errorf("GetArticle long essay ImageURL = %q, want %q", longArticle.ImageURL, essayURL)
	}
}

// seedSavedArticle inserts an article with read/saved state, an optional
// source_meta JSON document, and an extraction status.
func seedSavedArticle(
	t *testing.T, d *db.DB, feedID int64, title string, publishedAt time.Time,
	isRead, isSaved bool, savedAt *time.Time, sourceMeta, extractionStatus, extractedHTML string,
) int64 {
	t.Helper()
	slug := strings.ToLower(strings.ReplaceAll(title, " ", "-"))
	return insertID(t, d, `
		INSERT INTO articles (
			feed_id, guid, url, title, extracted_html, extracted_text,
			extraction_status, source_meta, published_at, is_read, is_saved, saved_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id`,
		feedID, slug, "https://example.com/saved/"+slug, title,
		extractedHTML, title+" readable body.", extractionStatus, sourceMeta,
		db.FormatTime(publishedAt), isRead, isSaved, db.FormatNullTime(savedAt))
}

func loadManualFeedID(t *testing.T, d *db.DB) int64 {
	t.Helper()
	var id int64
	if err := d.QueryRow(context.Background(),
		`SELECT id FROM feeds WHERE kind = 'manual' ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("load manual feed: %v", err)
	}
	return id
}

// TestStreamSavedCountsAndSavedQueue proves SavedCount is the unread saved
// queue and SavedTotal is every saved item, and that the saved stream honors
// the unread filter, orders by saved_at DESC, displays the site name or domain
// instead of the system feed title, and falls back to source_meta.image_url.
func TestStreamSavedCountsAndSavedQueue(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	rssFeed := seedFeed(t, d, "RSS Feed")
	manualFeed := loadManualFeedID(t, d)

	rssUnread := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Feed unread", ContentText: "Feed unread body.", PublishedAt: now.Add(-time.Hour),
	})
	rssSavedUnreadAt := now.Add(-45 * time.Minute)
	rssSavedUnread := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Feed saved unread", ContentText: "Feed saved unread body.",
		PublishedAt: now.Add(-2 * time.Hour), IsSaved: true, SavedAt: &rssSavedUnreadAt,
	})
	rssSavedReadAt := now.Add(-time.Hour)
	rssSavedRead := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Feed saved read", ContentText: "Feed saved read body.",
		PublishedAt: now.Add(-3 * time.Hour), IsRead: true, IsSaved: true, SavedAt: &rssSavedReadAt,
	})

	manualUnreadAt := now.Add(-30 * time.Minute)
	manualUnread := seedSavedArticle(t, d, manualFeed, "Manual site story", now.Add(-4*time.Hour),
		false, true, &manualUnreadAt,
		`{"site_name":"Example Site","note":"read later","image_url":"https://cdn.example/cover.jpg"}`, "ok",
		`<p>manual body</p>`)
	manualReadAt := now.Add(-3 * time.Hour)
	manualRead := seedSavedArticle(t, d, manualFeed, "Manual domain story", now.Add(-5*time.Hour),
		true, true, &manualReadAt,
		`{"domain":"domain.example","extraction_error":"HTTP 403 Forbidden"}`, "failed", "")
	manualPlainAt := now.Add(-4 * time.Hour)
	manualPlain := seedSavedArticle(t, d, manualFeed, "Manual plain story", now.Add(-6*time.Hour),
		true, true, &manualPlainAt, `null`, "none", "")
	seedSavedArticle(t, d, manualFeed, "Manual unsaved story", now.Add(-7*time.Hour),
		false, false, nil, `null`, "none", "")

	sidebar, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar: %v", err)
	}
	if sidebar.SavedCount != 2 {
		t.Errorf("SavedCount = %d, want 2 unread saved items", sidebar.SavedCount)
	}
	if sidebar.SavedTotal != 5 {
		t.Errorf("SavedTotal = %d, want 5 saved items", sidebar.SavedTotal)
	}
	if sidebar.AllUnread != 2 {
		t.Errorf("AllUnread = %d, want 2 subscribed unread items", sidebar.AllUnread)
	}
	for _, feed := range sidebar.Feeds {
		if feed.Kind == "manual" {
			t.Errorf("sidebar leaked the manual feed: %+v", feed)
		}
	}
	all, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream all: %v", err)
	}
	if !slices.Contains(pageItemIDs(all), rssUnread) {
		t.Errorf("all stream missing rss article %d", rssUnread)
	}
	for _, id := range []int64{manualUnread, manualRead, manualPlain} {
		if slices.Contains(pageItemIDs(all), id) {
			t.Errorf("all stream leaked manual article %d", id)
		}
	}

	page, err := svc.GetStream(ctx, model.StreamQuery{Scope: "saved", Sort: "chrono", Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream saved all: %v", err)
	}
	requireItemIDs(t, page, []int64{manualUnread, rssSavedUnread, rssSavedRead, manualRead, manualPlain})

	manualItem := streamItem(t, page, "article", manualUnread)
	if manualItem.FeedTitle != "Example Site" {
		t.Errorf("manual FeedTitle = %q, want site_name Example Site", manualItem.FeedTitle)
	}
	if manualItem.FeedKind != "manual" {
		t.Errorf("manual FeedKind = %q, want manual", manualItem.FeedKind)
	}
	if manualItem.Note != "read later" {
		t.Errorf("manual Note = %q, want read later", manualItem.Note)
	}
	if manualItem.SavedAt == nil || !manualItem.SavedAt.Equal(manualUnreadAt) {
		t.Errorf("manual SavedAt = %v, want %v", manualItem.SavedAt, manualUnreadAt)
	}
	if manualItem.ExtractionStatus != "ok" {
		t.Errorf("manual ExtractionStatus = %q, want ok", manualItem.ExtractionStatus)
	}
	if manualItem.ImageURL != "https://cdn.example/cover.jpg" {
		t.Errorf("manual ImageURL = %q, want source_meta.image_url", manualItem.ImageURL)
	}
	if domainItem := streamItem(t, page, "article", manualRead); domainItem.FeedTitle != "domain.example" {
		t.Errorf("domain FeedTitle = %q, want domain.example", domainItem.FeedTitle)
	}
	if plainItem := streamItem(t, page, "article", manualPlain); plainItem.FeedTitle != "Saved" {
		t.Errorf("plain FeedTitle = %q, want Saved", plainItem.FeedTitle)
	}
	if unread := streamItem(t, page, "article", rssSavedUnread); unread.FeedTitle != "RSS Feed" {
		t.Errorf("rss FeedTitle = %q, want RSS Feed", unread.FeedTitle)
	}

	unreadPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "saved", Sort: "chrono", Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream saved unread: %v", err)
	}
	requireItemIDs(t, unreadPage, []int64{manualUnread, rssSavedUnread})

	article, err := svc.GetArticle(ctx, manualUnread)
	if err != nil {
		t.Fatalf("GetArticle manual: %v", err)
	}
	if article.FeedKind != "manual" || article.FeedTitle != "Example Site" {
		t.Errorf("GetArticle manual feed = %q/%q, want manual/Example Site", article.FeedKind, article.FeedTitle)
	}
	if article.Note != "read later" || article.ImageURL != "https://cdn.example/cover.jpg" {
		t.Errorf("GetArticle manual note/image = %q/%q", article.Note, article.ImageURL)
	}
	readArticle, err := svc.GetArticle(ctx, manualRead)
	if err != nil {
		t.Fatalf("GetArticle manual read: %v", err)
	}
	if readArticle.ExtractionError != "HTTP 403 Forbidden" {
		t.Errorf("GetArticle ExtractionError = %q, want HTTP 403 Forbidden", readArticle.ExtractionError)
	}
}

// TestStreamManualArticleWithMalformedSourceMeta proves a legacy bookmark whose
// source_meta is not JSON still lists and loads instead of breaking the shared
// feed-title expression with a SQLite malformed-JSON error.
func TestStreamManualArticleWithMalformedSourceMeta(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)
	manualFeed := loadManualFeedID(t, d)

	savedAt := time.Now().UTC()
	articleID := seedSavedArticle(t, d, manualFeed, "Broken meta story", savedAt.Add(-time.Hour),
		false, true, &savedAt, `{"site_name": broken`, "none", "")

	page, err := svc.GetStream(ctx, model.StreamQuery{Scope: "saved", Sort: "chrono", Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream with malformed source_meta: %v", err)
	}
	item := streamItem(t, page, "article", articleID)
	if item.FeedTitle != "Saved URLs" {
		t.Errorf("FeedTitle = %q, want the manual feed title for invalid source_meta", item.FeedTitle)
	}
	if _, err := svc.GetArticle(ctx, articleID); err != nil {
		t.Fatalf("GetArticle with malformed source_meta: %v", err)
	}
}

// TestStreamManualFeedIsolation proves manual-feed articles never appear in
// the all, topic, or feed streams and never contribute to unread counts.
func TestStreamManualFeedIsolation(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	rssFeed := seedFeed(t, d, "RSS Feed")
	manualFeed := loadManualFeedID(t, d)
	topicID := seedTopic(t, d, "isolation", "Isolation")

	rssArticle := seedArticle(t, d, rssFeed, articleSpec{
		Title: "RSS only", ContentText: "RSS body.", PublishedAt: now.Add(-time.Hour),
	})
	manualSavedAt := now.Add(-time.Minute)
	manualArticle := seedSavedArticle(t, d, manualFeed, "Manual only", now.Add(-2*time.Hour),
		false, true, &manualSavedAt, `{"domain":"manual.example"}`, "ok", "<p>Manual body.</p>")
	addArticleTopic(t, d, rssArticle, topicID, 0.9)
	addArticleTopic(t, d, manualArticle, topicID, 0.9)

	all, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream all: %v", err)
	}
	if slices.Contains(pageItemIDs(all), manualArticle) {
		t.Errorf("all stream leaked manual article %d", manualArticle)
	}
	topicPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "topic", ScopeID: topicID, Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream topic: %v", err)
	}
	if slices.Contains(pageItemIDs(topicPage), manualArticle) {
		t.Errorf("topic stream leaked manual article %d", manualArticle)
	}
	manualFeedPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "feed", ScopeID: manualFeed, Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream manual feed: %v", err)
	}
	if len(manualFeedPage.Items) != 0 {
		t.Errorf("manual feed stream returned %d items, want 0", len(manualFeedPage.Items))
	}
	rssFeedPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "feed", ScopeID: rssFeed, Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream rss feed: %v", err)
	}
	requireItemIDs(t, rssFeedPage, []int64{rssArticle})

	sidebar, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar: %v", err)
	}
	if sidebar.AllUnread != 1 {
		t.Errorf("AllUnread = %d, want 1 (manual excluded)", sidebar.AllUnread)
	}
	if topic := sidebarTopic(t, sidebar, topicID); topic.UnreadCount != 1 {
		t.Errorf("topic UnreadCount = %d, want 1 (manual excluded)", topic.UnreadCount)
	}
	if sidebar.SavedCount != 1 {
		t.Errorf("SavedCount = %d, want 1 manual unread saved item", sidebar.SavedCount)
	}
}

// TestStreamUnsubscribedFeedPreservesHistory proves an unsubscribed feed leaves
// the sidebar and AllUnread while its historical posts stay searchable, readable
// in All, and visible in Saved with their original feed title.
func TestStreamUnsubscribedFeedPreservesHistory(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	streams := service.NewStreamService(d)

	feedID := seedFeed(t, d, "Archive Feed")
	otherFeedID := seedFeed(t, d, "Active Feed")
	topicID := seedTopic(t, d, "history", "History")
	publishedAt := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	savedAt := publishedAt.Add(time.Minute)

	unreadID := seedArticle(t, d, feedID, articleSpec{
		Title: "Unread Archive", ContentText: "quokka migration notes", PublishedAt: publishedAt,
	})
	savedID := seedArticle(t, d, feedID, articleSpec{
		Title: "Saved Archive", ContentText: "saved quokka bookmark", PublishedAt: publishedAt.Add(time.Minute),
		IsSaved: true, SavedAt: &savedAt,
	})
	readID := seedArticle(t, d, feedID, articleSpec{
		Title: "Read Archive", ContentText: "old quokka story", PublishedAt: publishedAt.Add(2 * time.Minute),
		IsRead: true,
	})
	activeID := seedArticle(t, d, otherFeedID, articleSpec{
		Title: "Active Unread", ContentText: "active body", PublishedAt: publishedAt.Add(3 * time.Minute),
	})
	addArticleTopic(t, d, unreadID, topicID, 0.9)

	before, err := streams.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar before delete: %v", err)
	}
	sidebarFeed(t, before, feedID)
	if before.AllUnread != 3 {
		t.Fatalf("AllUnread before delete = %d, want 3", before.AllUnread)
	}
	if topic := sidebarTopic(t, before, topicID); topic.UnreadCount != 1 {
		t.Fatalf("topic UnreadCount before delete = %d, want 1", topic.UnreadCount)
	}

	feedService := service.NewFeedService(d, nil, nil, nil)
	if err := feedService.DeleteFeed(ctx, feedID); err != nil {
		t.Fatalf("DeleteFeed: %v", err)
	}

	after, err := streams.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar after delete: %v", err)
	}
	for _, feed := range after.Feeds {
		if feed.ID == feedID {
			t.Errorf("unsubscribed feed %d still in sidebar: %+v", feedID, after.Feeds)
		}
	}
	sidebarFeed(t, after, otherFeedID)
	if after.AllUnread != 2 {
		t.Errorf("AllUnread after delete = %d, want 2 (unsaved unread cleared, saved unread kept)", after.AllUnread)
	}
	if topic := sidebarTopic(t, after, topicID); topic.UnreadCount != 0 {
		t.Errorf("topic UnreadCount after delete = %d, want 0", topic.UnreadCount)
	}
	if after.SavedCount != 1 || after.SavedTotal != 1 {
		t.Errorf("saved counts after delete = (%d, %d), want (1, 1)", after.SavedCount, after.SavedTotal)
	}
	if slices.Contains(pageItemIDs(mustStream(t, streams, model.StreamQuery{Scope: "all", Filter: "unread"})), unreadID) {
		t.Errorf("unread stream still lists unsaved unread article %d from an unsubscribed feed", unreadID)
	}

	all, err := streams.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream all: %v", err)
	}
	for _, articleID := range []int64{unreadID, savedID, readID} {
		item := streamItem(t, all, "article", articleID)
		if item.FeedTitle != "Archive Feed" {
			t.Errorf("all item %d FeedTitle = %q, want Archive Feed", articleID, item.FeedTitle)
		}
	}
	if !slices.Contains(pageItemIDs(all), activeID) {
		t.Errorf("all stream missing the active feed article %d", activeID)
	}

	search, err := streams.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all", Query: "quokka"})
	if err != nil {
		t.Fatalf("GetStream search: %v", err)
	}
	for _, articleID := range []int64{unreadID, savedID, readID} {
		item := streamItem(t, search, "article", articleID)
		if item.FeedTitle != "Archive Feed" {
			t.Errorf("search item %d FeedTitle = %q, want Archive Feed", articleID, item.FeedTitle)
		}
	}

	saved, err := streams.GetStream(ctx, model.StreamQuery{Scope: "saved", Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream saved: %v", err)
	}
	savedItem := streamItem(t, saved, "article", savedID)
	if savedItem.FeedTitle != "Archive Feed" {
		t.Errorf("saved item FeedTitle = %q, want Archive Feed", savedItem.FeedTitle)
	}
	readArticle, err := streams.GetArticle(ctx, unreadID)
	if err != nil {
		t.Fatalf("GetArticle from unsubscribed feed: %v", err)
	}
	if readArticle.FeedTitle != "Archive Feed" {
		t.Errorf("GetArticle FeedTitle = %q, want Archive Feed", readArticle.FeedTitle)
	}
}

// TestStreamSocialFeedSidebarIsolationAndTitle proves edition://social-links is
// omitted from GetSidebar().Feeds while social-link articles display
// source_meta.site_name, falling back to domain and then the feed title.
func TestStreamSocialFeedSidebarIsolationAndTitle(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC()
	var socialFeedID int64
	if err := d.QueryRow(ctx,
		`SELECT id FROM feeds WHERE url = 'edition://social-links' AND kind = 'social'`).
		Scan(&socialFeedID); err != nil {
		t.Fatalf("load seeded social feed: %v", err)
	}

	siteArticle := seedSavedArticle(t, d, socialFeedID, "Social site story", now.Add(-time.Hour),
		false, false, nil, `{"site_name":"New Republic","domain":"newrepublic.com"}`, "ok", "<p>site</p>")
	domainArticle := seedSavedArticle(t, d, socialFeedID, "Social domain story", now.Add(-2*time.Hour),
		false, false, nil, `{"domain":"techdirt.com"}`, "ok", "<p>domain</p>")
	plainArticle := seedSavedArticle(t, d, socialFeedID, "Social plain story", now.Add(-3*time.Hour),
		false, false, nil, `null`, "ok", "<p>plain</p>")

	sidebar, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar: %v", err)
	}
	for _, feed := range sidebar.Feeds {
		if feed.Kind == "social" || feed.URL == "edition://social-links" {
			t.Errorf("sidebar.Feeds leaked social feed: %+v", feed)
		}
	}

	page, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "all"})
	if err != nil {
		t.Fatalf("GetStream all: %v", err)
	}
	if got := streamItem(t, page, "article", siteArticle).FeedTitle; got != "New Republic" {
		t.Errorf("social site_name FeedTitle = %q, want %q", got, "New Republic")
	}
	if got := streamItem(t, page, "article", domainArticle).FeedTitle; got != "techdirt.com" {
		t.Errorf("social domain FeedTitle = %q, want %q", got, "techdirt.com")
	}
	if got := streamItem(t, page, "article", plainArticle).FeedTitle; got != "Social Links" {
		t.Errorf("social plain FeedTitle = %q, want %q", got, "Social Links")
	}

	// GetArticle shares feedTitleColumn.
	gotArticle, err := svc.GetArticle(ctx, siteArticle)
	if err != nil {
		t.Fatalf("GetArticle site: %v", err)
	}
	if gotArticle.FeedTitle != "New Republic" {
		t.Errorf("GetArticle FeedTitle = %q, want %q", gotArticle.FeedTitle, "New Republic")
	}
	gotPlain, err := svc.GetArticle(ctx, plainArticle)
	if err != nil {
		t.Fatalf("GetArticle plain: %v", err)
	}
	if gotPlain.FeedTitle != "Social Links" {
		t.Errorf("GetArticle plain FeedTitle = %q, want %q", gotPlain.FeedTitle, "Social Links")
	}
}

// mustStream is a test convenience for a stream query that must succeed.
func mustStream(t *testing.T, svc *service.StreamService, q model.StreamQuery) *model.StreamPage {
	t.Helper()
	page, err := svc.GetStream(context.Background(), q)
	if err != nil {
		t.Fatalf("GetStream %+v: %v", q, err)
	}
	return page
}

func TestStreamSocialScopeSidebarCountsRankBoostAndVoices(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	socialSvc := service.NewSocialService(d, nil, nil, false)
	svc := service.NewStreamService(d).WithSocial(socialSvc)

	now := time.Now().UTC()
	rssFeed := seedFeed(t, d, "RSS Social Test")
	var socialFeedID, manualFeedID int64
	_ = d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'social'`).Scan(&socialFeedID)
	_ = d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'manual'`).Scan(&manualFeedID)

	// Initially no enabled social source -> SocialConnected=false.
	sb0, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar initial: %v", err)
	}
	if sb0.SocialConnected {
		t.Error("SocialConnected = true before connecting source, want false")
	}

	// Seed enabled social source.
	execSeed(t, d, `INSERT INTO social_sources (platform, account_id, handle, enabled) VALUES ('bluesky', 'did:me', 'me.bsky.social', 1)`)

	// Seed social accounts: 2 followed active, 1 followed muted, 1 unfollowed.
	f1 := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('bluesky', 'did:f1', 'f1.example', 1, 0) RETURNING id`)
	f2 := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('bluesky', 'did:f2', 'f2.example', 1, 0) RETURNING id`)
	fm := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('bluesky', 'did:fm', 'fm.example', 1, 1) RETURNING id`)
	net := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('bluesky', 'did:net', 'net.example', 0, 0) RETURNING id`)

	socialOnlyUnread := seedSavedArticle(t, d, socialFeedID, "Social Link Unread", now.Add(-time.Hour),
		false, false, nil, `{"site_name":"Example News"}`, "ok", "<p>body</p>")
	rssFollowedUnread := seedArticle(t, d, rssFeed, articleSpec{
		Title: "RSS Followed Unread", ContentText: "RSS body", PublishedAt: now.Add(-time.Hour),
	})
	rssPlainUnread := seedArticle(t, d, rssFeed, articleSpec{
		Title: "RSS Plain Unread", ContentText: "RSS plain", PublishedAt: now.Add(-time.Hour),
	})
	rssUnfollowedUnread := seedArticle(t, d, rssFeed, articleSpec{
		Title: "RSS Unfollowed", ContentText: "Unfollowed", PublishedAt: now.Add(-2 * time.Hour),
	})
	rssMutedUnread := seedArticle(t, d, rssFeed, articleSpec{
		Title: "RSS Muted", ContentText: "Muted", PublishedAt: now.Add(-2 * time.Hour),
	})
	clusterSocialArt := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Cluster Shared", ContentText: "Cluster body", PublishedAt: now.Add(-30 * time.Minute),
	})
	socialClusterID := seedCluster(t, d, "Social Cluster", now.Add(-30*time.Minute), clusterSocialArt)
	manualArt := seedSavedArticle(t, d, manualFeedID, "Manual Only", now.Add(-time.Hour), false, true, &now, `null`, "ok", "<p>m</p>")

	p1 := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, posted_at) VALUES ('bluesky', 'sp1', ?, 'https://bsky.app/profile/f1/post/1', 'Great engineering deep dive worth reading today.', ?) RETURNING id`, f1, db.FormatTime(now))
	p2 := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, posted_at) VALUES ('bluesky', 'sp2', ?, 'https://bsky.app/profile/f2/post/2', 'Second followed commentary with lots of context.', ?) RETURNING id`, f2, db.FormatTime(now))
	pm := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, posted_at) VALUES ('bluesky', 'spm', ?, 'https://bsky.app/profile/fm/post/m', 'Muted author commentary.', ?) RETURNING id`, fm, db.FormatTime(now))
	pn := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, like_count, ingest_origin, posted_at) VALUES ('bluesky', 'spn', ?, 'https://bsky.app/profile/net/post/n', 'Network commentary.', 10, 'backlink', ?) RETURNING id`, net, db.FormatTime(now))
	execSeed(t, d, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, is_substantive) VALUES
		(?, ?, 'https://ex/rss', 'link', 1),
		(?, ?, 'https://ex/rss', 'link', 1),
		(?, ?, 'https://ex/cluster', 'link', 1),
		(?, ?, 'https://ex/muted', 'link', 1),
		(?, ?, 'https://ex/net', 'link', 1)`,
		p1, rssFollowedUnread, p2, rssFollowedUnread, p1, clusterSocialArt, pm, rssMutedUnread, pn, rssUnfollowedUnread)

	// Check Sidebar SocialConnected & SocialUnread (socialOnlyUnread + rssFollowedUnread + socialClusterID = 3).
	sb, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar: %v", err)
	}
	if !sb.SocialConnected {
		t.Error("SocialConnected = false, want true")
	}
	if sb.SocialUnread != 3 {
		t.Errorf("SocialUnread = %d, want 3 (social article + followed rss article + followed cluster)", sb.SocialUnread)
	}

	// Check scope="social".
	socialPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "social", Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream social: %v", err)
	}
	gotSocial := pageItemIDs(socialPage)
	slices.Sort(gotSocial)
	wantSocial := []int64{socialClusterID, socialOnlyUnread, rssFollowedUnread}
	slices.Sort(wantSocial)
	if !slices.Equal(gotSocial, wantSocial) {
		t.Fatalf("scope=social IDs = %v, want %v", gotSocial, wantSocial)
	}
	for _, bad := range []int64{rssPlainUnread, rssUnfollowedUnread, rssMutedUnread, manualArt} {
		if slices.Contains(gotSocial, bad) {
			t.Errorf("scope=social leaked article %d", bad)
		}
	}

	// Check RankScore boost and Voices hydration on scope="all" and chrono feed page.
	allPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "all", Filter: "unread", Sort: "ranked"})
	if err != nil {
		t.Fatalf("GetStream all ranked: %v", err)
	}
	sharedItem := streamItem(t, allPage, "article", rssFollowedUnread)
	plainItem := streamItem(t, allPage, "article", rssPlainUnread)
	wantBoost := 0.25 * math.Log1p(2)
	if diff := (sharedItem.RankScore - plainItem.RankScore) - wantBoost; math.Abs(diff) > 1e-4 {
		t.Errorf("RankScore boost = %v, want ~%v (shared=%v plain=%v)", sharedItem.RankScore-plainItem.RankScore, wantBoost, sharedItem.RankScore, plainItem.RankScore)
	}
	if sharedItem.Voices == nil || len(sharedItem.Voices.InlineVoices) != 2 || sharedItem.Voices.FollowedCount != 2 {
		t.Errorf("sharedItem Voices = %+v, want 2 inline followed voices", sharedItem.Voices)
	}
	if plainItem.Voices != nil {
		t.Errorf("plainItem Voices = %+v, want nil", plainItem.Voices)
	}

	feedChrono, err := svc.GetStream(ctx, model.StreamQuery{Scope: "feed", ScopeID: rssFeed, Sort: "chrono", Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream feed chrono: %v", err)
	}
	chronoItem := streamItem(t, feedChrono, "article", rssFollowedUnread)
	if chronoItem.Voices == nil || len(chronoItem.Voices.InlineVoices) != 2 {
		t.Errorf("chrono feed Voices = %+v, want 2 inline voices", chronoItem.Voices)
	}
}

func TestStreamPerPlatformSocialLinkFeeds(t *testing.T) {
	for _, tc := range []struct {
		url      string
		wantPlat string
		wantOK   bool
	}{
		{url: "edition://social-links/x", wantPlat: "x", wantOK: true},
		{url: "edition://social-links/threads", wantPlat: "threads", wantOK: true},
		{url: "edition://social-links/X", wantPlat: "x", wantOK: true},
		{url: "edition://social-links", wantPlat: "", wantOK: false},
		{url: "edition://social-links/", wantPlat: "", wantOK: false},
		{url: "https://techmeme.com/feed.xml", wantPlat: "", wantOK: false},
	} {
		gotPlat, gotOK := service.SocialLinkPlatform(tc.url)
		if gotPlat != tc.wantPlat || gotOK != tc.wantOK {
			t.Errorf("SocialLinkPlatform(%q) = (%q, %v), want (%q, %v)", tc.url, gotPlat, gotOK, tc.wantPlat, tc.wantOK)
		}
	}

	d := db.NewTestDB(t)
	ctx := context.Background()
	socialSvc := service.NewSocialService(d, nil, nil, false)
	svc := service.NewStreamService(d).WithSocial(socialSvc)
	now := time.Now().UTC()

	var legacySocialFeedID, manualFeedID int64
	if err := d.QueryRow(ctx, `SELECT id FROM feeds WHERE url = 'edition://social-links' AND kind = 'social'`).Scan(&legacySocialFeedID); err != nil {
		t.Fatalf("load legacy social feed: %v", err)
	}
	manualFeedID = loadManualFeedID(t, d)
	rssFeed := seedFeed(t, d, "Techmeme")

	var xFeedID, linkedinFeedID, blueskyFeedID int64
	tx, err := d.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if xFeedID, err = socialSvc.EnsurePlatformLinkFeedTx(ctx, tx, "x"); err != nil {
		t.Fatalf("ensure x feed: %v", err)
	}
	if linkedinFeedID, err = socialSvc.EnsurePlatformLinkFeedTx(ctx, tx, "linkedin"); err != nil {
		t.Fatalf("ensure linkedin feed: %v", err)
	}
	if blueskyFeedID, err = socialSvc.EnsurePlatformLinkFeedTx(ctx, tx, "bluesky"); err != nil {
		t.Fatalf("ensure bluesky feed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit tx: %v", err)
	}

	// Enabled Feedback source has X (bookmarks + search) enabled and LinkedIn disabled; Bluesky source is enabled.
	execSeed(t, d, `INSERT INTO social_sources (platform, account_id, handle, config_json, enabled) VALUES
		('feedback', 'https://fb.example', 'Feedback', '{"disabled_sources":["linkedin/comments"],"discovered_sources":[{"platform":"x","kind":"bookmarks","title":"X Bookmarks","slug":"bookmarks"},{"platform":"x","kind":"search","title":"X Search","slug":"search"},{"platform":"linkedin","kind":"mentions","title":"LinkedIn Comments","slug":"comments"}]}', 1),
		('bluesky', 'did:me', 'me.bsky.social', '{}', 1)`)

	// Seed authors: unfollowed X bookmark/search authors, muted X author, unfollowed Bluesky backlink author.
	xBookmarker := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('x', 'x-bm', 'bookmarker', 0, 0) RETURNING id`)
	xSearcher := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('x', 'x-srch', 'searcher', 0, 0) RETURNING id`)
	xMuted := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('x', 'x-muted', 'mutedx', 1, 1) RETURNING id`)
	bskyBacklink := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('bluesky', 'did:backlink', 'stranger.bsky.social', 0, 0) RETURNING id`)

	// Articles across RSS, X Links, and Manual.
	rssLinkedByX := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Techmeme X Link", ContentText: "RSS story linked on X bookmarks.", PublishedAt: now.Add(-1 * time.Hour),
	})
	xPromotedUnread := seedSavedArticle(t, d, xFeedID, "Promoted X Story", now.Add(-2*time.Hour),
		false, false, nil, `{"site_name":"Ars Technica","domain":"arstechnica.com"}`, "ok", "<p>promoted</p>")
	xPromotedRead := seedSavedArticle(t, d, xFeedID, "Read X Story", now.Add(-3*time.Hour),
		true, false, nil, `{"site_name":"Techdirt","domain":"techdirt.com"}`, "ok", "<p>read</p>")
	rssBacklink := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Bluesky Backlink Story", ContentText: "Matched only via backlink.", PublishedAt: now.Add(-4 * time.Hour),
	})
	rssMuted := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Muted X Story", ContentText: "Linked only by muted X author.", PublishedAt: now.Add(-5 * time.Hour),
	})
	rssSemanticOnly := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Semantic X Story", ContentText: "Matched semantically by unfollowed X post.", PublishedAt: now.Add(-6 * time.Hour),
	})
	rssClusteredByX := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Clustered X Link", ContentText: "Cluster member linked on X bookmarks.", PublishedAt: now.Add(-45 * time.Minute),
	})
	xClusterID := seedCluster(t, d, "X Feedback Cluster", now.Add(-45*time.Minute), rssClusteredByX)
	rssBacklinkClusterMember := seedArticle(t, d, rssFeed, articleSpec{
		Title: "Clustered Backlink Story", ContentText: "Cluster member matched only by backlink.", PublishedAt: now.Add(-5 * time.Hour),
	})
	backlinkClusterID := seedCluster(t, d, "Backlink Cluster", now.Add(-5*time.Hour), rssBacklinkClusterMember)
	manualLinkedByX := seedSavedArticle(t, d, manualFeedID, "Manual Linked Story", now.Add(-90*time.Minute),
		false, true, &now, `{"site_name":"Manual Site"}`, "ok", "<p>manual</p>")

	pXLink := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, ingest_origin, source_kind, posted_at) VALUES ('x', 'xp1', ?, 'https://x.com/bookmarker/status/1', 'Great deep dive on this Techmeme piece.', 'timeline', 'bookmarks', ?) RETURNING id`, xBookmarker, db.FormatTime(now))
	pXSearch := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, ingest_origin, source_kind, posted_at) VALUES ('x', 'xp2', ?, 'https://x.com/searcher/status/2', 'Sharing the new Ars Technica piece.', 'timeline', 'search', ?) RETURNING id`, xSearcher, db.FormatTime(now))
	pXMuted := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, ingest_origin, source_kind, posted_at) VALUES ('x', 'xpm', ?, 'https://x.com/mutedx/status/3', 'Muted X link commentary.', 'timeline', 'following', ?) RETURNING id`, xMuted, db.FormatTime(now))
	pXSem := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, ingest_origin, source_kind, posted_at) VALUES ('x', 'xps', ?, 'https://x.com/bookmarker/status/4', 'Linkless bookmark note.', 'timeline', 'bookmarks', ?) RETURNING id`, xBookmarker, db.FormatTime(now))
	pBacklink := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, ingest_origin, posted_at) VALUES ('bluesky', 'bp1', ?, 'https://bsky.app/profile/stranger/post/1', 'Backlink hit on story.', 'backlink', ?) RETURNING id`, bskyBacklink, db.FormatTime(now))

	execSeed(t, d, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, is_substantive) VALUES
		(?, ?, 'https://example.com/articles/techmeme-x-link', 'link', 1),
		(?, ?, 'https://example.com/articles/techmeme-x-link', 'quote_link', 1),
		(?, ?, 'https://example.com/saved/promoted-x-story', 'link', 1),
		(?, ?, 'https://example.com/articles/manual-linked-story', 'link', 1),
		(?, ?, 'https://example.com/articles/muted-x-story', 'link', 1),
		(?, ?, 'https://example.com/articles/semantic-x-story', 'semantic', 1),
		(?, ?, 'https://example.com/articles/bluesky-backlink-story', 'link', 1),
		(?, ?, 'https://example.com/articles/clustered-x-link', 'link', 1),
		(?, ?, 'https://example.com/articles/clustered-backlink-story', 'link', 1)`,
		pXLink, rssLinkedByX,
		pXSearch, rssLinkedByX,
		pXSearch, xPromotedUnread,
		pXLink, manualLinkedByX,
		pXMuted, rssMuted,
		pXSem, rssSemanticOnly,
		pBacklink, rssBacklink,
		pXLink, rssClusteredByX,
		pBacklink, rssBacklinkClusterMember)

	// 1. Sidebar visibility & unread counts.
	sidebar, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar: %v", err)
	}
	var seenX, seenBluesky bool
	for _, f := range sidebar.Feeds {
		if f.URL == "edition://social-links" || f.ID == legacySocialFeedID {
			t.Errorf("sidebar.Feeds leaked legacy edition://social-links: %+v", f)
		}
		if f.ID == linkedinFeedID {
			t.Errorf("sidebar.Feeds showed empty disabled LinkedIn Links feed: %+v", f)
		}
		if f.ID == xFeedID {
			seenX = true
			if f.Paused {
				t.Errorf("X Links Paused = true, want false")
			}
			if f.UnreadCount != 3 {
				t.Errorf("X Links UnreadCount = %d, want 3 (rssLinkedByX + xPromotedUnread + rssClusteredByX)", f.UnreadCount)
			}
			if f.CategoryName != "Social Links" {
				t.Errorf("X Links CategoryName = %q, want Social Links", f.CategoryName)
			}
		}
		if f.ID == blueskyFeedID {
			seenBluesky = true
			if f.Paused {
				t.Errorf("Bluesky Links Paused = true, want false")
			}
			if f.UnreadCount != 0 {
				t.Errorf("Bluesky Links UnreadCount = %d, want 0 (backlink excluded)", f.UnreadCount)
			}
		}
	}
	if !seenX {
		t.Fatalf("sidebar.Feeds missing X Links (%d): %+v", xFeedID, sidebar.Feeds)
	}
	if !seenBluesky {
		t.Fatalf("sidebar.Feeds missing enabled Bluesky Links (%d): %+v", blueskyFeedID, sidebar.Feeds)
	}
	if sidebar.SocialUnread != 3 {
		t.Errorf("sidebar.SocialUnread = %d, want 3 (xPromotedUnread + rssLinkedByX + xClusterID)", sidebar.SocialUnread)
	}
	var xDBPaused bool
	if err := d.QueryRow(ctx, `SELECT paused FROM feeds WHERE id = ?`, xFeedID).Scan(&xDBPaused); err != nil || !xDBPaused {
		t.Errorf("feeds.paused in SQLite for X Links = (%v, %v), want true (poller defense-in-depth)", xDBPaused, err)
	}

	// 2. GetStream(scope="feed", id=xFeedID) in both ranked and chrono returns promoted + RSS-deduped articles.
	for _, sortMode := range []string{"ranked", "chrono"} {
		page, err := svc.GetStream(ctx, model.StreamQuery{
			Scope:   "feed",
			ScopeID: xFeedID,
			Sort:    sortMode,
			Filter:  "unread",
		})
		if err != nil {
			t.Fatalf("GetStream X Links (%s unread): %v", sortMode, err)
		}
		got := pageItemIDs(page)
		slices.Sort(got)
		want := []int64{rssLinkedByX, rssClusteredByX, xPromotedUnread}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("X Links (%s unread) IDs = %v, want %v", sortMode, got, want)
		}
		for _, bad := range []int64{xPromotedRead, rssBacklink, rssBacklinkClusterMember, rssMuted, rssSemanticOnly, manualLinkedByX} {
			if slices.Contains(got, bad) {
				t.Errorf("X Links (%s unread) leaked article %d", sortMode, bad)
			}
		}
	}

	// 3. GetStream(scope="social") includes non-followed Feedback links while excluding backlink, muted, semantic, manual.
	socialPage, err := svc.GetStream(ctx, model.StreamQuery{Scope: "social", Filter: "unread"})
	if err != nil {
		t.Fatalf("GetStream social: %v", err)
	}
	if len(socialPage.Items) != 3 {
		t.Fatalf("scope=social items = %d, want 3: %+v", len(socialPage.Items), socialPage.Items)
	}
	streamItem(t, socialPage, "cluster", xClusterID)
	streamItem(t, socialPage, "article", rssLinkedByX)
	streamItem(t, socialPage, "article", xPromotedUnread)
	for _, it := range socialPage.Items {
		if it.Kind == "cluster" && it.ID == backlinkClusterID {
			t.Errorf("scope=social leaked backlink cluster %d", backlinkClusterID)
		}
	}

	// 4. Disconnected platform feed with unread > 0 becomes visible in sidebar.Feeds.
	liUnread := seedSavedArticle(t, d, linkedinFeedID, "LinkedIn Leftover", now.Add(-30*time.Minute),
		false, false, nil, `{"site_name":"Example Blog"}`, "ok", "<p>li</p>")
	sidebarAfter, err := svc.GetSidebar(ctx)
	if err != nil {
		t.Fatalf("GetSidebar with unread linkedin: %v", err)
	}
	liFeed := sidebarFeed(t, sidebarAfter, linkedinFeedID)
	if liFeed.UnreadCount != 1 {
		t.Errorf("LinkedIn Links UnreadCount = %d, want 1", liFeed.UnreadCount)
	}
	_ = liUnread
}

func openBenchDB(b *testing.B) *db.DB {
	b.Helper()
	path := filepath.Join(b.TempDir(), "bench.db")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	d, err := db.Open(ctx, path)
	if err != nil {
		b.Fatalf("open bench database: %v", err)
	}
	if err := db.Migrate(ctx, d); err != nil {
		_ = d.Close()
		b.Fatalf("migrate bench database: %v", err)
	}
	b.Cleanup(func() {
		_ = d.Close()
	})
	return d
}

func TestStreamChronoPagingOver2000Clusters(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	const totalClusters = 2150
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	feedID := seedFeed(t, d, "Archive Feed")

	tx, err := d.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	artStmt, err := tx.Prepare(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, content_text, published_at, is_read)
		VALUES (?, ?, ?, ?, ?, ?, 0)
		RETURNING id`)
	if err != nil {
		t.Fatalf("prepare article stmt: %v", err)
	}
	defer artStmt.Close()

	clusterStmt, err := tx.Prepare(ctx, `
		INSERT INTO story_clusters (headline, overview_html, first_published_at, last_published_at)
		VALUES (?, ?, ?, ?)
		RETURNING id`)
	if err != nil {
		t.Fatalf("prepare cluster stmt: %v", err)
	}
	defer clusterStmt.Close()

	linkStmt, err := tx.Prepare(ctx, `
		INSERT INTO story_cluster_articles (cluster_id, article_id)
		VALUES (?, ?)`)
	if err != nil {
		t.Fatalf("prepare cluster link stmt: %v", err)
	}
	defer linkStmt.Close()

	wantIDs := make(map[int64]struct{}, totalClusters)
	for i := range totalClusters {
		ts := base.Add(-time.Duration(i) * time.Minute)
		// Force tied timestamps across the 2000-row candidate boundary to verify
		// SQL tie-breaking matches chronoLess (sc.id ASC).
		if i >= 1995 && i <= 2005 {
			ts = base.Add(-2000 * time.Minute)
		}
		tsStr := db.FormatTime(ts)
		var artID int64
		if err := artStmt.QueryRowContext(ctx,
			feedID,
			fmt.Sprintf("chrono-art-%d", i),
			fmt.Sprintf("https://example.com/chrono/%d", i),
			fmt.Sprintf("Chrono article %d", i),
			"Short summary text.",
			tsStr,
		).Scan(&artID); err != nil {
			t.Fatalf("insert article %d: %v", i, err)
		}
		var clusterID int64
		if err := clusterStmt.QueryRowContext(ctx,
			fmt.Sprintf("Chrono cluster %d", i),
			"<p>overview</p>",
			tsStr,
			tsStr,
		).Scan(&clusterID); err != nil {
			t.Fatalf("insert cluster %d: %v", i, err)
		}
		if _, err := linkStmt.ExecContext(ctx, clusterID, artID); err != nil {
			t.Fatalf("link cluster %d: %v", i, err)
		}
		wantIDs[clusterID] = struct{}{}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit tx: %v", err)
	}

	seen := make(map[int64]struct{}, totalClusters)
	ordered := make([]model.StreamItem, 0, totalClusters)
	cursor := ""
	pages := 0
	for {
		page, err := svc.GetStream(ctx, model.StreamQuery{
			Scope:  "all",
			Sort:   "chrono",
			Filter: "all",
			Limit:  200,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("GetStream page %d (cursor=%q): %v", pages, cursor, err)
		}
		pages++
		for _, item := range page.Items {
			if item.Kind != "cluster" {
				t.Fatalf("unexpected item kind %q for id %d", item.Kind, item.ID)
			}
			if _, dup := seen[item.ID]; dup {
				t.Fatalf("duplicate cluster id %d on page %d", item.ID, pages)
			}
			seen[item.ID] = struct{}{}
			ordered = append(ordered, item)
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor == "" {
			t.Fatalf("page %d reported HasMore with empty NextCursor", pages)
		}
		cursor = page.NextCursor
		if pages > 20 {
			t.Fatalf("exceeded expected page count paging %d clusters", totalClusters)
		}
	}

	if len(ordered) != totalClusters {
		t.Fatalf("got %d total items across %d pages, want %d", len(ordered), pages, totalClusters)
	}
	for id := range wantIDs {
		if _, ok := seen[id]; !ok {
			t.Fatalf("missing cluster id %d from paged results", id)
		}
	}
	for i := 1; i < len(ordered); i++ {
		prev, curr := ordered[i-1], ordered[i]
		if prev.PublishedAt.Before(curr.PublishedAt) {
			t.Fatalf("out of order at index %d: %v before %v", i, prev.PublishedAt, curr.PublishedAt)
		}
		if prev.PublishedAt.Equal(curr.PublishedAt) && prev.ID >= curr.ID {
			t.Fatalf("bad tie-break at index %d: id %d before id %d at %v", i, prev.ID, curr.ID, curr.PublishedAt)
		}
	}
}

func TestStreamRankedUnchangedBelowCandidateLimit(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	now := time.Now().UTC().Truncate(time.Second)
	feedA := seedFeed(t, d, "Feed A")
	feedB := seedFeed(t, d, "Feed B")
	feedC := seedFeed(t, d, "Feed C")

	// Seed 120 recent neutral clusters (well below streamCandidateMinimum = 2000).
	const recentCount = 120
	recentIDs := make([]int64, 0, recentCount)
	for i := range recentCount {
		ts := now.Add(-time.Duration(i) * time.Minute)
		artID := seedArticle(t, d, feedA, articleSpec{
			Title:       fmt.Sprintf("Recent article %d", i),
			ContentText: "Routine news update.",
			PublishedAt: ts,
		})
		cid := seedCluster(t, d, fmt.Sprintf("Recent cluster %d", i), ts, artID)
		recentIDs = append(recentIDs, cid)
	}

	// Seed an older cluster (30 days ago) with high affinity (+1 feedback) and 3 distinct feeds.
	oldTS := now.Add(-720 * time.Hour)
	oldA := seedArticle(t, d, feedA, articleSpec{Title: "Old promoted A", ContentText: "Deep report A.", PublishedAt: oldTS})
	oldB := seedArticle(t, d, feedB, articleSpec{Title: "Old promoted B", ContentText: "Deep report B.", PublishedAt: oldTS.Add(-time.Minute)})
	oldC := seedArticle(t, d, feedC, articleSpec{Title: "Old promoted C", ContentText: "Deep report C.", PublishedAt: oldTS.Add(-2 * time.Minute)})
	oldClusterID := seedCluster(t, d, "Old high-affinity story", oldTS, oldA, oldB, oldC)
	addFeedback(t, d, "cluster", oldClusterID, 1)

	for _, filter := range []string{"unread", "all"} {
		page, err := svc.GetStream(ctx, model.StreamQuery{
			Scope:  "all",
			Sort:   "ranked",
			Filter: filter,
			Limit:  200,
		})
		if err != nil {
			t.Fatalf("GetStream ranked filter=%s: %v", filter, err)
		}
		if len(page.Items) != recentCount+1 {
			t.Fatalf("filter=%s: got %d items, want %d", filter, len(page.Items), recentCount+1)
		}
		if page.Items[0].Kind != "cluster" || page.Items[0].ID != oldClusterID {
			t.Fatalf("filter=%s: top ranked item = (%s, %d), want older high-affinity cluster %d",
				filter, page.Items[0].Kind, page.Items[0].ID, oldClusterID)
		}
		// Remaining recent neutral clusters must follow in descending recency order.
		gotRecent := make([]int64, 0, recentCount)
		for _, item := range page.Items[1:] {
			gotRecent = append(gotRecent, item.ID)
		}
		if !slices.Equal(gotRecent, recentIDs) {
			t.Fatalf("filter=%s: recent cluster order mismatch (got first 5=%v, want first 5=%v)",
				filter, gotRecent[:min(5, len(gotRecent))], recentIDs[:min(5, len(recentIDs))])
		}
	}
}

func BenchmarkGetStreamAllLargeArchive(b *testing.B) {
	d := openBenchDB(b)
	ctx := context.Background()
	svc := service.NewStreamService(d)

	const (
		numFeeds       = 5
		numClusters    = 10000
		membersPerClus = 2
		numUnclustered = 20000 // total articles = 10000*2 + 20000 = 40000
	)
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	feedIDs := make([]int64, numFeeds)
	for i := range numFeeds {
		if err := d.WriteQueryRow(ctx,
			`INSERT INTO feeds (url, title) VALUES (?, ?) RETURNING id`,
			fmt.Sprintf("https://example.com/bench-feed-%d.xml", i),
			fmt.Sprintf("Bench Feed %d", i),
		).Scan(&feedIDs[i]); err != nil {
			b.Fatalf("insert feed %d: %v", i, err)
		}
	}

	tx, err := d.Begin(ctx)
	if err != nil {
		b.Fatalf("begin tx: %v", err)
	}
	artStmt, err := tx.Prepare(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, content_text, published_at, is_read)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		RETURNING id`)
	if err != nil {
		b.Fatalf("prepare article stmt: %v", err)
	}
	clusterStmt, err := tx.Prepare(ctx, `
		INSERT INTO story_clusters (headline, overview_html, first_published_at, last_published_at)
		VALUES (?, ?, ?, ?)
		RETURNING id`)
	if err != nil {
		b.Fatalf("prepare cluster stmt: %v", err)
	}
	linkStmt, err := tx.Prepare(ctx, `
		INSERT INTO story_cluster_articles (cluster_id, article_id)
		VALUES (?, ?)`)
	if err != nil {
		b.Fatalf("prepare link stmt: %v", err)
	}

	artIdx := 0
	for i := range numClusters {
		ts := base.Add(-time.Duration(i) * time.Minute)
		tsStr := db.FormatTime(ts)
		var clusterID int64
		if err := clusterStmt.QueryRowContext(ctx,
			fmt.Sprintf("Story cluster %d", i),
			"<p>Cluster overview.</p>",
			tsStr,
			tsStr,
		).Scan(&clusterID); err != nil {
			b.Fatalf("insert cluster %d: %v", i, err)
		}
		for j := range membersPerClus {
			var artID int64
			if err := artStmt.QueryRowContext(ctx,
				feedIDs[(i+j)%numFeeds],
				fmt.Sprintf("bench-c-%d-%d", i, j),
				fmt.Sprintf("https://example.com/bench/c/%d/%d", i, j),
				fmt.Sprintf("Clustered article %d %d", i, j),
				"Benchmark article summary text.",
				tsStr,
				i%3 == 0,
			).Scan(&artID); err != nil {
				b.Fatalf("insert clustered article %d/%d: %v", i, j, err)
			}
			if _, err := linkStmt.ExecContext(ctx, clusterID, artID); err != nil {
				b.Fatalf("link article %d/%d: %v", i, j, err)
			}
			artIdx++
		}
	}
	for i := range numUnclustered {
		ts := base.Add(-time.Duration(i) * time.Minute)
		tsStr := db.FormatTime(ts)
		var artID int64
		if err := artStmt.QueryRowContext(ctx,
			feedIDs[i%numFeeds],
			fmt.Sprintf("bench-u-%d", i),
			fmt.Sprintf("https://example.com/bench/u/%d", i),
			fmt.Sprintf("Standalone article %d", i),
			"Benchmark standalone summary text.",
			tsStr,
			i%2 == 0,
		).Scan(&artID); err != nil {
			b.Fatalf("insert unclustered article %d: %v", i, err)
		}
		artIdx++
	}
	_ = artStmt.Close()
	_ = clusterStmt.Close()
	_ = linkStmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit tx: %v", err)
	}
	if artIdx != 40000 {
		b.Fatalf("seeded %d articles, want 40000", artIdx)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		page, err := svc.GetStream(ctx, model.StreamQuery{
			Scope:  "all",
			Filter: "all",
			Sort:   "ranked",
			Limit:  50,
		})
		if err != nil {
			b.Fatalf("GetStream: %v", err)
		}
		if len(page.Items) != 50 {
			b.Fatalf("got %d items, want 50", len(page.Items))
		}
	}
}
