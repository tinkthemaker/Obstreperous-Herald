package service_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/service"
)

func TestStreamServiceGetSyncFullAndIncrementalDelta(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	d := db.NewTestDB(t)
	streamSvc := service.NewStreamService(d).
		WithEditions(service.NewEditionService(d, nil, false))

	feedID := queryID(t, ctx, d,
		`INSERT INTO feeds (url, title) VALUES ('https://sync.example/rss', 'Sync Feed') RETURNING id`)
	topicID := queryID(t, ctx, d,
		`INSERT INTO topics (slug, name, description, status) VALUES ('tech', 'Tech', 'Tech news', 'active') RETURNING id`)

	now := time.Now().UTC()
	// 1. Recent cluster with 2 member articles.
	clusterID := queryID(t, ctx, d, `
		INSERT INTO story_clusters (headline, overview_html, first_published_at, last_published_at, article_count, distinct_feed_count, created_at, updated_at)
		VALUES ('Cluster Story', '<p>Neutral overview.</p>', ?, ?, 2, 1, ?, ?) RETURNING id`,
		db.FormatTime(now.Add(-2*time.Hour)), db.FormatTime(now.Add(-2*time.Hour)),
		db.FormatTime(now.Add(-2*time.Hour)), db.FormatTime(now.Add(-2*time.Hour)))
	a1 := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, title, content_html, content_text, extracted_html, extracted_text, extraction_status, published_at, fetched_at, state_updated_at)
		VALUES (?, 'g1', 'https://sync.example/1', 'Member One', '<p><img src="https://sync.example/hero.jpg"/>Short</p>', 'Short', '<p>Full extracted one</p>', 'Full extracted one', 'ok', ?, ?, ?)
		RETURNING id`, feedID, db.FormatTime(now.Add(-2*time.Hour)), db.FormatTime(now.Add(-2*time.Hour)), db.FormatTime(now.Add(-2*time.Hour)))
	a2 := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, title, content_html, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'g2', 'https://sync.example/2', 'Member Two', '<p>Member two body</p>', 'Member two body', ?, ?, ?)
		RETURNING id`, feedID, db.FormatTime(now.Add(-90*time.Minute)), db.FormatTime(now.Add(-90*time.Minute)), db.FormatTime(now.Add(-90*time.Minute)))
	if _, err := d.Exec(ctx,
		`INSERT INTO story_cluster_articles (cluster_id, article_id, added_at) VALUES (?, ?, ?), (?, ?, ?)`,
		clusterID, a1, db.FormatTime(now.Add(-2*time.Hour)),
		clusterID, a2, db.FormatTime(now.Add(-2*time.Hour))); err != nil {
		t.Fatalf("attach cluster members: %v", err)
	}
	if _, err := d.Exec(ctx,
		`INSERT INTO article_topics (article_id, topic_id, confidence, assigned_at) VALUES (?, ?, 0.9, ?)`,
		a1, topicID, db.FormatTime(now.Add(-2*time.Hour))); err != nil {
		t.Fatalf("tag article: %v", err)
	}

	// 2. Old saved article (> 30 days old) MUST still be included in full sync!
	oldSaved := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, title, content_html, content_text, is_read, is_saved, saved_at, published_at, fetched_at, state_updated_at)
		VALUES (?, 'g-saved', 'https://sync.example/saved', 'Timeless Saved Post', '<p>Saved body</p>', 'Saved body', true, true, ?, ?, ?, ?)
		RETURNING id`, feedID, db.FormatTime(now.Add(-60*24*time.Hour)),
		db.FormatTime(now.Add(-60*24*time.Hour)), db.FormatTime(now.Add(-60*24*time.Hour)), db.FormatTime(now.Add(-60*24*time.Hour)))

	// 3. Recent standalone unread article.
	standalone := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, title, content_html, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'g3', 'https://sync.example/3', 'Standalone Post', '<p>Standalone short</p>', 'Standalone short', ?, ?, ?)
		RETURNING id`, feedID, db.FormatTime(now.Add(-30*time.Minute)), db.FormatTime(now.Add(-30*time.Minute)), db.FormatTime(now.Add(-30*time.Minute)))

	// A dated edition exists before the full sync, so the full snapshot must
	// carry it.
	fullEdition := queryID(t, ctx, d, `
		INSERT INTO editions (
			cadence, title, period_start, period_end,
			summary_md, summary_html, source_article_count, created_at
		) VALUES ('edition', 'Full Sync Edition', ?, ?,
			'Full sync summary.', '<p>Full sync summary.</p>', 1, ?)
		RETURNING id`, db.FormatTime(now.Add(-26*time.Hour)), db.FormatTime(now.Add(-20*time.Hour)), db.FormatTime(now.Add(-time.Minute)))

	// Initial full sync.
	full, err := streamSvc.GetSync(ctx, nil, 100)
	if err != nil {
		t.Fatalf("GetSync full: %v", err)
	}
	if !full.Full {
		t.Fatal("initial sync Full = false, want true")
	}
	if full.ServerTime.IsZero() {
		t.Fatal("initial sync ServerTime is zero")
	}
	if full.Sidebar == nil || len(full.Sidebar.Feeds) != 1 {
		t.Fatalf("initial sync sidebar = %+v", full.Sidebar)
	}
	if len(full.Clusters) != 1 || full.Clusters[0].ID != clusterID {
		t.Fatalf("initial sync clusters = %+v, want cluster %d", full.Clusters, clusterID)
	}
	if len(full.Clusters[0].ArticleIDs) != 2 {
		t.Fatalf("cluster ArticleIDs = %v, want 2 members", full.Clusters[0].ArticleIDs)
	}
	if full.Clusters[0].ImageURL != "https://sync.example/hero.jpg" {
		t.Fatalf("cluster ImageURL = %q, want hero.jpg", full.Clusters[0].ImageURL)
	}
	if full.LatestEdition == nil || full.LatestEdition.ID != fullEdition {
		t.Fatalf("full sync LatestEdition = %+v, want edition %d", full.LatestEdition, fullEdition)
	}

	gotIDs := make(map[int64]bool, len(full.Articles))
	for _, a := range full.Articles {
		gotIDs[a.ID] = true
		if a.ID == a1 {
			if a.ExtractedHTML != "<p>Full extracted one</p>" {
				t.Errorf("a1 ExtractedHTML = %q", a.ExtractedHTML)
			}
			if len(a.Topics) != 1 || a.Topics[0].Slug != "tech" {
				t.Errorf("a1 Topics = %+v, want tech", a.Topics)
			}
		}
		if a.ID == standalone && a.PreviewHTML == "" {
			t.Errorf("standalone PreviewHTML is empty for short post")
		}
	}
	for _, wantID := range []int64{a1, a2, oldSaved, standalone} {
		if !gotIDs[wantID] {
			t.Errorf("full sync missing expected article %d (got %v)", wantID, gotIDs)
		}
	}

	// Delta sync immediately after -> nothing changed.
	deltaEmpty, err := streamSvc.GetSync(ctx, &full.ServerTime, 100)
	if err != nil {
		t.Fatalf("GetSync empty delta: %v", err)
	}
	if deltaEmpty.Full {
		t.Fatal("delta sync Full = true, want false")
	}
	if len(deltaEmpty.Articles) != 0 || len(deltaEmpty.Clusters) != 0 {
		t.Fatalf("empty delta returned articles=%d clusters=%d, want 0 and 0", len(deltaEmpty.Articles), len(deltaEmpty.Clusters))
	}
	if len(deltaEmpty.ActiveClusterIDs) != 1 || deltaEmpty.ActiveClusterIDs[0] != clusterID {
		t.Fatalf("ActiveClusterIDs = %v, want [%d]", deltaEmpty.ActiveClusterIDs, clusterID)
	}
	if deltaEmpty.LatestEdition != nil {
		t.Fatalf("unchanged delta LatestEdition = %+v, want nil", deltaEmpty.LatestEdition)
	}

	// A new edition created after the delta cursor must ride the next delta.
	deltaEdition := queryID(t, ctx, d, `
		INSERT INTO editions (
			cadence, title, period_start, period_end,
			summary_md, summary_html, source_article_count
		) VALUES ('edition', 'Delta Edition', ?, ?,
			'Delta summary.', '<p>Delta summary.</p>', 1)
		RETURNING id`, db.FormatTime(now.Add(-12*time.Hour)), db.FormatTime(now.Add(-6*time.Hour)))
	deltaWithEdition, err := streamSvc.GetSync(ctx, &deltaEmpty.ServerTime, 100)
	if err != nil {
		t.Fatalf("GetSync delta with new edition: %v", err)
	}
	if deltaWithEdition.LatestEdition == nil || deltaWithEdition.LatestEdition.ID != deltaEdition {
		t.Fatalf("delta LatestEdition = %+v, want edition %d", deltaWithEdition.LatestEdition, deltaEdition)
	}

	// Mutate one article (mark standalone read) and verify delta returns ONLY that article.
	if _, err := d.Exec(ctx,
		`UPDATE articles SET is_read = true, read_at = ?, state_updated_at = ? WHERE id = ?`,
		db.Now(), db.Now(), standalone); err != nil {
		t.Fatalf("mark standalone read: %v", err)
	}
	deltaChanged, err := streamSvc.GetSync(ctx, &deltaEmpty.ServerTime, 100)
	if err != nil {
		t.Fatalf("GetSync changed delta: %v", err)
	}
	if len(deltaChanged.Articles) != 1 || deltaChanged.Articles[0].ID != standalone || !deltaChanged.Articles[0].IsRead {
		t.Fatalf("changed delta articles = %+v, want only standalone (%d) marked read", deltaChanged.Articles, standalone)
	}

	// Clearing feedback (value=0) on an already-read article and on a cluster
	// must be picked up by incremental delta sync.
	mutSvc := service.NewMutationService(d, nil)
	if _, err := mutSvc.SetFeedback(ctx, "article", standalone, -1); err != nil {
		t.Fatalf("set standalone feedback -1: %v", err)
	}
	if _, err := mutSvc.SetFeedback(ctx, "cluster", clusterID, -1); err != nil {
		t.Fatalf("set cluster feedback -1: %v", err)
	}
	// Advance past the 5s overlap window by shifting the cursor forward for the test.
	afterFeedback := time.Now().UTC().Add(10 * time.Second)
	if _, err := mutSvc.SetFeedback(ctx, "article", standalone, 0); err != nil {
		t.Fatalf("clear standalone feedback: %v", err)
	}
	if _, err := mutSvc.SetFeedback(ctx, "cluster", clusterID, 0); err != nil {
		t.Fatalf("clear cluster feedback: %v", err)
	}
	// Use a cursor just before the clear (simulating steady-state sync).
	beforeClear := time.Now().UTC().Add(-1 * time.Second)
	deltaCleared, err := streamSvc.GetSync(ctx, &beforeClear, 100)
	if err != nil {
		t.Fatalf("GetSync cleared feedback delta: %v", err)
	}
	foundStandalone := false
	for _, a := range deltaCleared.Articles {
		if a.ID == standalone && a.FeedbackValue == 0 {
			foundStandalone = true
		}
	}
	if !foundStandalone {
		t.Fatalf("cleared feedback delta missing standalone %d with feedback 0: %+v", standalone, deltaCleared.Articles)
	}
	foundCluster := false
	for _, c := range deltaCleared.Clusters {
		if c.ID == clusterID && c.FeedbackValue == 0 {
			foundCluster = true
		}
	}
	if !foundCluster {
		t.Fatalf("cleared feedback delta missing cluster %d with feedback 0: %+v", clusterID, deltaCleared.Clusters)
	}

	// Verify the 5s overlap lookback picks up a write whose timestamp is 2s before cursor.
	lookbackCursor := afterFeedback
	if _, err := d.Exec(ctx,
		`UPDATE articles SET state_updated_at = ? WHERE id = ?`,
		db.FormatTime(lookbackCursor.Add(-2*time.Second)), a2); err != nil {
		t.Fatalf("set lookback timestamp: %v", err)
	}
	deltaLookback, err := streamSvc.GetSync(ctx, &lookbackCursor, 100)
	if err != nil {
		t.Fatalf("GetSync lookback delta: %v", err)
	}
	foundA2 := false
	for _, a := range deltaLookback.Articles {
		if a.ID == a2 {
			foundA2 = true
		}
	}
	if !foundA2 {
		t.Fatalf("5s lookback delta missed article %d written 2s before cursor", a2)
	}
}

// TestStreamServiceSyncManualSavedAndHydrationDelta proves full sync carries
// manually saved articles with their extracted body while excluding unsaved
// manual rows from the recent window, and that a post-hydration
// state_updated_at bump rides the next delta.
func TestStreamServiceSyncManualSavedAndHydrationDelta(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	d := db.NewTestDB(t)
	streamSvc := service.NewStreamService(d)

	var manualFeed int64
	if err := d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'manual'`).Scan(&manualFeed); err != nil {
		t.Fatalf("load manual feed: %v", err)
	}
	now := time.Now().UTC()
	manualSaved := queryID(t, ctx, d, `
		INSERT INTO articles (
			feed_id, guid, url, title, extracted_html, extracted_text, extraction_status,
			source_meta, published_at, is_read, is_saved, saved_at, state_updated_at
		) VALUES (?, 'manual-guid', 'https://manual.example/saved', 'Manual Saved',
			'<p>First saved body</p>', 'First saved body', 'ok',
			'{"image_url":"https://manual.example/cover.jpg"}', ?, false, true, ?, ?)
		RETURNING id`,
		manualFeed, db.FormatTime(now.Add(-48*time.Hour)), db.FormatTime(now.Add(-time.Hour)),
		db.FormatTime(now.Add(-time.Hour)))
	manualRecentUnsaved := queryID(t, ctx, d, `
		INSERT INTO articles (
			feed_id, guid, url, title, extracted_text, extraction_status,
			published_at, is_read, is_saved, state_updated_at
		) VALUES (?, 'manual-recent', 'https://manual.example/recent', 'Manual Recent',
			'Recent unsaved body', 'ok', ?, false, false, ?)
		RETURNING id`,
		manualFeed, db.FormatTime(now.Add(-time.Minute)), db.FormatTime(now.Add(-time.Minute)))

	full, err := streamSvc.GetSync(ctx, nil, 100)
	if err != nil {
		t.Fatalf("GetSync full: %v", err)
	}
	var savedFound bool
	for _, article := range full.Articles {
		if article.ID == manualRecentUnsaved {
			t.Errorf("full sync recent_ids included unsaved manual article %d", manualRecentUnsaved)
		}
		if article.ID != manualSaved {
			continue
		}
		savedFound = true
		if article.FeedKind != "manual" {
			t.Errorf("manual saved FeedKind = %q, want manual", article.FeedKind)
		}
		if article.ExtractedHTML != "<p>First saved body</p>" {
			t.Errorf("manual saved ExtractedHTML = %q", article.ExtractedHTML)
		}
		if article.ImageURL != "https://manual.example/cover.jpg" {
			t.Errorf("manual saved ImageURL = %q, want source_meta.image_url", article.ImageURL)
		}
	}
	if !savedFound {
		t.Fatalf("full sync missing manual saved article %d", manualSaved)
	}

	if _, err := d.Exec(ctx, `
		UPDATE articles SET extracted_html = '<p>Hydrated body</p>',
			extracted_text = 'Hydrated body', state_updated_at = ?
		WHERE id = ?`, db.Now(), manualSaved); err != nil {
		t.Fatalf("bump hydration state: %v", err)
	}
	delta, err := streamSvc.GetSync(ctx, &full.ServerTime, 100)
	if err != nil {
		t.Fatalf("GetSync delta: %v", err)
	}
	var deltaFound bool
	for _, article := range delta.Articles {
		if article.ID == manualSaved {
			deltaFound = true
			if article.ExtractedHTML != "<p>Hydrated body</p>" {
				t.Errorf("delta ExtractedHTML = %q, want hydrated body", article.ExtractedHTML)
			}
		}
	}
	if !deltaFound {
		t.Fatalf("delta sync missed post-hydration update for article %d", manualSaved)
	}
}

func TestStreamServiceSyncSocialFeedAndSidebarCounts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	d := db.NewTestDB(t)
	streamSvc := service.NewStreamService(d).WithSocial(service.NewSocialService(d, nil, nil, false))

	var socialFeed int64
	if err := d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'social'`).Scan(&socialFeed); err != nil {
		t.Fatalf("load social feed: %v", err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO social_sources (platform, account_id, handle, enabled) VALUES ('bluesky', 'did:me', 'me.bsky.social', 1)`); err != nil {
		t.Fatalf("seed social source: %v", err)
	}
	now := time.Now().UTC()
	socialArt := queryID(t, ctx, d, `
		INSERT INTO articles (
			feed_id, guid, url, canonical_url, title, content_text, extraction_status,
			source_meta, published_at, fetched_at, state_updated_at
		) VALUES (?, 'https://social.example/post', 'https://social.example/post', 'https://social.example/post',
			'Social Sync Story', 'Short social link.', 'ok', '{"site_name":"Social Site"}', ?, ?, ?)
		RETURNING id`,
		socialFeed, db.FormatTime(now.Add(-time.Hour)), db.FormatTime(now.Add(-time.Hour)), db.FormatTime(now.Add(-time.Hour)))

	full, err := streamSvc.GetSync(ctx, nil, 100)
	if err != nil {
		t.Fatalf("GetSync full: %v", err)
	}
	for _, f := range full.Sidebar.Feeds {
		if f.Kind == "social" || f.URL == "edition://social-links" {
			t.Errorf("Sync Sidebar.Feeds leaked social feed: %+v", f)
		}
	}
	if !full.Sidebar.SocialConnected || full.Sidebar.SocialUnread != 1 {
		t.Errorf("Sync Sidebar social = (%v, %d), want (true, 1)", full.Sidebar.SocialConnected, full.Sidebar.SocialUnread)
	}
	var found bool
	for _, a := range full.Articles {
		if a.ID == socialArt {
			found = true
			if a.FeedKind != "social" || a.FeedTitle != "Social Site" {
				t.Errorf("synced social article FeedKind/FeedTitle = %q/%q, want social/Social Site", a.FeedKind, a.FeedTitle)
			}
		}
	}
	if !found {
		t.Fatalf("full sync missing edition://social-links article %d", socialArt)
	}
}

func TestSyncSnapshotPerPlatformSocialLinkFeeds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	d := db.NewTestDB(t)
	socialSvc := service.NewSocialService(d, nil, nil, false)
	streamSvc := service.NewStreamService(d).WithSocial(socialSvc)

	var legacyFeedID, manualFeedID, xFeedID, threadsFeedID, linkedinFeedID int64
	if err := d.QueryRow(ctx, `SELECT id FROM feeds WHERE url = 'edition://social-links'`).Scan(&legacyFeedID); err != nil {
		t.Fatalf("load legacy social feed: %v", err)
	}
	if err := d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'manual'`).Scan(&manualFeedID); err != nil {
		t.Fatalf("load manual feed: %v", err)
	}
	tx, err := d.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if xFeedID, err = socialSvc.EnsurePlatformLinkFeedTx(ctx, tx, "x"); err != nil {
		t.Fatalf("ensure x feed: %v", err)
	}
	if threadsFeedID, err = socialSvc.EnsurePlatformLinkFeedTx(ctx, tx, "threads"); err != nil {
		t.Fatalf("ensure threads feed: %v", err)
	}
	if linkedinFeedID, err = socialSvc.EnsurePlatformLinkFeedTx(ctx, tx, "linkedin"); err != nil {
		t.Fatalf("ensure linkedin feed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit tx: %v", err)
	}

	if _, err := d.Exec(ctx, `INSERT INTO social_sources (platform, account_id, handle, config_json, enabled) VALUES
		('feedback', 'https://fb.example', 'Feedback', '{"disabled_sources":["linkedin/comments"],"discovered_sources":[{"platform":"x","kind":"following","title":"X Following","slug":"following"},{"platform":"threads","kind":"bookmarks","title":"Threads Bookmarks","slug":"bookmarks"},{"platform":"linkedin","kind":"mentions","title":"LinkedIn Comments","slug":"comments"}]}', 1)`); err != nil {
		t.Fatalf("seed feedback source: %v", err)
	}

	rssFeed := queryID(t, ctx, d, `INSERT INTO feeds (url, title) VALUES ('https://techmeme.example/rss', 'Techmeme') RETURNING id`)
	now := time.Now().UTC()
	oldTime := now.Add(-24 * time.Hour)

	xPromoted := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, source_meta, published_at, fetched_at, state_updated_at)
		VALUES (?, 'xp', 'https://story.example/xp', 'https://story.example/xp', 'X Promoted', 'Body', '{"site_name":"Ars"}', ?, ?, ?) RETURNING id`,
		xFeedID, db.FormatTime(now.Add(-time.Hour)), db.FormatTime(now.Add(-time.Hour)), db.FormatTime(now.Add(-time.Hour)))
	rssShared := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'rss-shared', 'https://story.example/shared', 'https://story.example/shared', 'Shared RSS', 'Body', ?, ?, ?) RETURNING id`,
		rssFeed, db.FormatTime(now.Add(-2*time.Hour)), db.FormatTime(now.Add(-2*time.Hour)), db.FormatTime(now.Add(-2*time.Hour)))
	rssBacklink := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'rss-backlink', 'https://story.example/backlink', 'https://story.example/backlink', 'Backlink RSS', 'Body', ?, ?, ?) RETURNING id`,
		rssFeed, db.FormatTime(now.Add(-3*time.Hour)), db.FormatTime(now.Add(-3*time.Hour)), db.FormatTime(now.Add(-3*time.Hour)))
	rssOlder := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'rss-older', 'https://story.example/older', 'https://story.example/older', 'Older RSS', 'Body', ?, ?, ?) RETURNING id`,
		rssFeed, db.FormatTime(oldTime), db.FormatTime(oldTime), db.FormatTime(oldTime))
	manualSaved := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, is_saved, saved_at, published_at, fetched_at, state_updated_at)
		VALUES (?, 'manual-1', 'https://story.example/manual', 'https://story.example/manual', 'Manual Saved', 1, ?, ?, ?, ?) RETURNING id`,
		manualFeedID, db.FormatTime(now), db.FormatTime(now), db.FormatTime(now), db.FormatTime(now))

	acctX := queryID(t, ctx, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('x', 'x1', 'xuser', 1, 0) RETURNING id`)
	acctThreads := queryID(t, ctx, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('threads', 't1', 'tuser', 0, 0) RETURNING id`)
	acctLinkedIn := queryID(t, ctx, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('linkedin', 'li1', 'liuser', 0, 0) RETURNING id`)
	acctMuted := queryID(t, ctx, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('linkedin', 'l1', 'lmuted', 0, 1) RETURNING id`)
	acctBsky := queryID(t, ctx, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted) VALUES ('bluesky', 'b1', 'buser', 0, 0) RETURNING id`)

	pX1 := queryID(t, ctx, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at) VALUES ('x', 'px1', ?, 'https://x.com/xuser/status/1', 'timeline', ?) RETURNING id`, acctX, db.FormatTime(now))
	pX2 := queryID(t, ctx, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at) VALUES ('x', 'px2', ?, 'https://x.com/xuser/status/2', 'timeline', ?) RETURNING id`, acctX, db.FormatTime(now))
	pThreads := queryID(t, ctx, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at) VALUES ('threads', 'pt1', ?, 'https://threads.net/@tuser/post/1', 'timeline', ?) RETURNING id`, acctThreads, db.FormatTime(now))
	pLinkedInSem := queryID(t, ctx, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at) VALUES ('linkedin', 'pl1', ?, 'https://linkedin.com/feed/sem', 'timeline', ?) RETURNING id`, acctLinkedIn, db.FormatTime(now))
	pMuted := queryID(t, ctx, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at) VALUES ('linkedin', 'plm', ?, 'https://linkedin.com/feed/1', 'timeline', ?) RETURNING id`, acctMuted, db.FormatTime(now))
	pBsky := queryID(t, ctx, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at) VALUES ('bluesky', 'pb1', ?, 'https://bsky.app/profile/buser/post/1', 'backlink', ?) RETURNING id`, acctBsky, db.FormatTime(now))

	if _, err := d.Exec(ctx, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind) VALUES
		(?, ?, 'https://story.example/xp', 'link'),
		(?, ?, 'https://story.example/shared', 'link'),
		(?, ?, 'https://story.example/shared', 'quote_link'),
		(?, ?, 'https://story.example/shared', 'quote_link'),
		(?, ?, 'https://story.example/shared', 'semantic'),
		(?, ?, 'https://story.example/shared', 'link'),
		(?, ?, 'https://story.example/shared', 'link'),
		(?, ?, 'https://story.example/backlink', 'link'),
		(?, ?, 'https://story.example/manual', 'link')`,
		pX1, xPromoted,
		pX1, rssShared, pX2, rssShared, pThreads, rssShared, pLinkedInSem, rssShared, pMuted, rssShared, pBsky, rssShared,
		pBsky, rssBacklink,
		pX1, manualSaved); err != nil {
		t.Fatalf("seed social attachments: %v", err)
	}

	full, err := streamSvc.GetSync(ctx, nil, 100)
	if err != nil {
		t.Fatalf("GetSync full: %v", err)
	}
	feedUnreads := make(map[int64]int)
	for _, f := range full.Sidebar.Feeds {
		if f.ID == legacyFeedID || f.URL == "edition://social-links" {
			t.Errorf("Sync Sidebar.Feeds leaked legacy social feed: %+v", f)
		}
		if f.ID == linkedinFeedID {
			t.Errorf("Sync Sidebar.Feeds included disabled empty linkedin feed: %+v", f)
		}
		feedUnreads[f.ID] = f.UnreadCount
	}
	if got, ok := feedUnreads[xFeedID]; !ok || got != 2 {
		t.Errorf("Sync X Links = (%d, %v), want (2, true)", got, ok)
	}
	if got, ok := feedUnreads[threadsFeedID]; !ok || got != 1 {
		t.Errorf("Sync Threads Links = (%d, %v), want (1, true)", got, ok)
	}

	byID := make(map[int64][]string, len(full.Articles))
	for _, a := range full.Articles {
		byID[a.ID] = a.SocialLinkPlatforms
	}
	if got := byID[rssShared]; !slices.Equal(got, []string{"threads", "x"}) {
		t.Errorf("rssShared SocialLinkPlatforms = %v, want [threads x]", got)
	}
	if got := byID[rssBacklink]; len(got) != 0 {
		t.Errorf("rssBacklink SocialLinkPlatforms = %v, want empty", got)
	}
	if got := byID[manualSaved]; len(got) != 0 {
		t.Errorf("manualSaved SocialLinkPlatforms = %v, want empty", got)
	}

	// Attaching a Threads link post after full.ServerTime surfaces rssOlder in delta sync with SocialLinkPlatforms=["threads"].
	afterSync := full.ServerTime.Add(time.Second)
	if _, err := d.Exec(ctx, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, created_at) VALUES (?, ?, 'https://story.example/older', 'link', ?)`,
		pThreads, rssOlder, db.FormatTime(afterSync)); err != nil {
		t.Fatalf("seed delta attachment: %v", err)
	}
	delta, err := streamSvc.GetSync(ctx, &full.ServerTime, 100)
	if err != nil {
		t.Fatalf("GetSync delta: %v", err)
	}
	var foundOlder bool
	for _, a := range delta.Articles {
		if a.ID == rssOlder {
			foundOlder = true
			if !slices.Equal(a.SocialLinkPlatforms, []string{"threads"}) {
				t.Errorf("delta rssOlder SocialLinkPlatforms = %v, want [threads]", a.SocialLinkPlatforms)
			}
		}
	}
	if !foundOlder {
		t.Fatalf("delta sync missed rssOlder (%d) after new social attachment", rssOlder)
	}

	// Muting acctThreads surfaces rssOlder in the next delta sync with SocialLinkPlatforms cleared.
	if _, err := socialSvc.SetAccountMuted(ctx, acctThreads, true); err != nil {
		t.Fatalf("SetAccountMuted(threads): %v", err)
	}
	deltaMute, err := streamSvc.GetSync(ctx, &delta.ServerTime, 100)
	if err != nil {
		t.Fatalf("GetSync delta after mute: %v", err)
	}
	var foundMutedOlder bool
	for _, a := range deltaMute.Articles {
		if a.ID == rssOlder {
			foundMutedOlder = true
			if len(a.SocialLinkPlatforms) != 0 {
				t.Errorf("delta after mute rssOlder SocialLinkPlatforms = %v, want empty", a.SocialLinkPlatforms)
			}
		}
	}
	if !foundMutedOlder {
		t.Fatalf("delta sync after mute missed rssOlder (%d)", rssOlder)
	}
}

func TestSyncSnapshotDeltaSkipsAccountRefreshAndIncludesMute(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	d := db.NewTestDB(t)
	now := time.Now().UTC()
	socialSvc := service.NewSocialService(d, nil, nil, false).WithClock(func() time.Time { return now })
	streamSvc := service.NewStreamService(d).WithSocial(socialSvc)

	rssFeed := queryID(t, ctx, d, `INSERT INTO feeds (url, title) VALUES ('https://techmeme.example/rss', 'Techmeme') RETURNING id`)
	past := now.Add(-10 * time.Minute)

	rssLinked := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'rss-linked', 'https://story.example/linked', 'https://story.example/linked', 'Linked RSS', 'Body', ?, ?, ?) RETURNING id`,
		rssFeed, db.FormatTime(past), db.FormatTime(past), db.FormatTime(past))
	rssUnrelated := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'rss-unrelated', 'https://story.example/unrelated', 'https://story.example/unrelated', 'Unrelated RSS', 'Body', ?, ?, ?) RETURNING id`,
		rssFeed, db.FormatTime(past), db.FormatTime(past), db.FormatTime(past))

	acctX := queryID(t, ctx, d, `
		INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted, updated_at)
		VALUES ('x', 'x-refresh', 'xuser', 1, 0, ?) RETURNING id`, db.FormatTime(past))
	pX := queryID(t, ctx, d, `
		INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at, fetched_at)
		VALUES ('x', 'px-refresh', ?, 'https://x.com/xuser/status/99', 'timeline', ?, ?) RETURNING id`,
		acctX, db.FormatTime(past), db.FormatTime(past))
	if _, err := d.Exec(ctx, `
		INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, created_at)
		VALUES (?, ?, 'https://story.example/linked', 'link', ?)`,
		pX, rssLinked, db.FormatTime(past)); err != nil {
		t.Fatalf("seed social attachment: %v", err)
	}

	since := now.Add(-2 * time.Minute)

	// Simulate periodic timeline/follows refresh bumping social_accounts.updated_at without muting or new attachments.
	if _, err := d.Exec(ctx, `UPDATE social_accounts SET updated_at = ? WHERE id = ?`, db.FormatTime(now), acctX); err != nil {
		t.Fatalf("bump social_accounts.updated_at: %v", err)
	}
	deltaRefresh, err := streamSvc.GetSync(ctx, &since, 100)
	if err != nil {
		t.Fatalf("GetSync delta after account refresh: %v", err)
	}
	if len(deltaRefresh.Articles) != 0 {
		t.Fatalf("delta after account updated_at refresh returned %d articles, want 0: %+v", len(deltaRefresh.Articles), deltaRefresh.Articles)
	}

	// Muting acctX via SetAccountMuted emits rssLinked with SocialLinkPlatforms cleared, leaving rssUnrelated out.
	if _, err := socialSvc.SetAccountMuted(ctx, acctX, true); err != nil {
		t.Fatalf("SetAccountMuted(true): %v", err)
	}
	deltaMute, err := streamSvc.GetSync(ctx, &since, 100)
	if err != nil {
		t.Fatalf("GetSync delta after mute: %v", err)
	}
	if len(deltaMute.Articles) != 1 || deltaMute.Articles[0].ID != rssLinked {
		t.Fatalf("delta after mute articles = %+v, want only rssLinked (%d)", deltaMute.Articles, rssLinked)
	}
	if len(deltaMute.Articles[0].SocialLinkPlatforms) != 0 {
		t.Errorf("delta after mute SocialLinkPlatforms = %v, want empty", deltaMute.Articles[0].SocialLinkPlatforms)
	}
	for _, a := range deltaMute.Articles {
		if a.ID == rssUnrelated {
			t.Errorf("delta after mute unexpectedly included unrelated article %d", rssUnrelated)
		}
	}

	// Unmuting acctX later emits rssLinked again with SocialLinkPlatforms=["x"].
	sinceUnmute := now.Add(10 * time.Second)
	socialSvc.WithClock(func() time.Time { return sinceUnmute.Add(time.Second) })
	if _, err := socialSvc.SetAccountMuted(ctx, acctX, false); err != nil {
		t.Fatalf("SetAccountMuted(false): %v", err)
	}
	deltaUnmute, err := streamSvc.GetSync(ctx, &sinceUnmute, 100)
	if err != nil {
		t.Fatalf("GetSync delta after unmute: %v", err)
	}
	if len(deltaUnmute.Articles) != 1 || deltaUnmute.Articles[0].ID != rssLinked {
		t.Fatalf("delta after unmute articles = %+v, want only rssLinked (%d)", deltaUnmute.Articles, rssLinked)
	}
	if !slices.Equal(deltaUnmute.Articles[0].SocialLinkPlatforms, []string{"x"}) {
		t.Errorf("delta after unmute SocialLinkPlatforms = %v, want [x]", deltaUnmute.Articles[0].SocialLinkPlatforms)
	}
}

func TestSyncSnapshotFollowedSharerCountAndDeltaPropagation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	d := db.NewTestDB(t)
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	socialSvc := service.NewSocialService(d, nil, nil, false).WithClock(func() time.Time { return now })
	streamSvc := service.NewStreamService(d).WithSocial(socialSvc)

	rssFeed := queryID(t, ctx, d, `INSERT INTO feeds (url, title) VALUES ('https://rank.example/rss', 'Rank Feed') RETURNING id`)
	past := now.Add(-1 * time.Hour)

	standalone := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'rank-standalone', 'https://rank.example/standalone', 'https://rank.example/standalone', 'Standalone', 'Body', ?, ?, ?) RETURNING id`,
		rssFeed, db.FormatTime(past), db.FormatTime(past), db.FormatTime(past))
	member := queryID(t, ctx, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at, fetched_at, state_updated_at)
		VALUES (?, 'rank-member', 'https://rank.example/member', 'https://rank.example/member', 'Member', 'Body', ?, ?, ?) RETURNING id`,
		rssFeed, db.FormatTime(past), db.FormatTime(past), db.FormatTime(past))
	clusterID := queryID(t, ctx, d, `
		INSERT INTO story_clusters (headline, first_published_at, last_published_at, article_count, distinct_feed_count, created_at, updated_at)
		VALUES ('Rank Cluster', ?, ?, 1, 1, ?, ?) RETURNING id`,
		db.FormatTime(past), db.FormatTime(past), db.FormatTime(past), db.FormatTime(past))
	if _, err := d.Exec(ctx, `INSERT INTO story_cluster_articles (cluster_id, article_id, added_at) VALUES (?, ?, ?)`,
		clusterID, member, db.FormatTime(past)); err != nil {
		t.Fatalf("attach member: %v", err)
	}

	sourceID := queryID(t, ctx, d, `
		INSERT INTO social_sources (platform, account_id, handle, enabled, created_at, updated_at)
		VALUES ('bluesky', 'did:me', 'me.bsky.social', 1, ?, ?) RETURNING id`,
		db.FormatTime(past), db.FormatTime(past))
	acct1 := queryID(t, ctx, d, `
		INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted, updated_at)
		VALUES ('bluesky', 'did:1', 'one.bsky.social', 1, 0, ?) RETURNING id`, db.FormatTime(past))
	acct2 := queryID(t, ctx, d, `
		INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted, updated_at)
		VALUES ('bluesky', 'did:2', 'two.bsky.social', 1, 0, ?) RETURNING id`, db.FormatTime(past))
	if _, err := d.Exec(ctx, `INSERT INTO social_follows (source_id, account_id, synced_at) VALUES (?, ?, ?), (?, ?, ?)`,
		sourceID, acct1, db.FormatTime(past), sourceID, acct2, db.FormatTime(past)); err != nil {
		t.Fatalf("seed follows: %v", err)
	}
	acctUnfollowed := queryID(t, ctx, d, `
		INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted, updated_at)
		VALUES ('bluesky', 'did:u', 'unfollowed.bsky.social', 0, 0, ?) RETURNING id`, db.FormatTime(past))

	p1 := queryID(t, ctx, d, `
		INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at, fetched_at)
		VALUES ('bluesky', 'p1', ?, 'https://bsky.example/p1', 'timeline', ?, ?) RETURNING id`,
		acct1, db.FormatTime(past), db.FormatTime(past))
	p2 := queryID(t, ctx, d, `
		INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at, fetched_at)
		VALUES ('bluesky', 'p2', ?, 'https://bsky.example/p2', 'backlink', ?, ?) RETURNING id`,
		acct2, db.FormatTime(past), db.FormatTime(past))
	pU := queryID(t, ctx, d, `
		INSERT INTO social_posts (platform, remote_id, author_id, post_url, ingest_origin, posted_at, fetched_at)
		VALUES ('bluesky', 'pu', ?, 'https://bsky.example/pu', 'backlink', ?, ?) RETURNING id`,
		acctUnfollowed, db.FormatTime(past), db.FormatTime(past))

	// Initial attachment: acct1 links standalone and member.
	if _, err := d.Exec(ctx, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, created_at) VALUES
		(?, ?, 'https://rank.example/standalone', 'link', ?),
		(?, ?, 'https://rank.example/member', 'link', ?),
		(?, ?, 'https://rank.example/standalone', 'link', ?)`,
		p1, standalone, db.FormatTime(past),
		p1, member, db.FormatTime(past),
		pU, standalone, db.FormatTime(past)); err != nil {
		t.Fatalf("seed initial attachments: %v", err)
	}

	full, err := streamSvc.GetSync(ctx, nil, 100)
	if err != nil {
		t.Fatalf("GetSync full: %v", err)
	}
	artCounts := make(map[int64]int)
	for _, a := range full.Articles {
		artCounts[a.ID] = a.FollowedSharerCount
	}
	if artCounts[standalone] != 1 {
		t.Fatalf("full standalone FollowedSharerCount = %d, want 1", artCounts[standalone])
	}
	if len(full.Clusters) != 1 || full.Clusters[0].FollowedSharerCount != 1 {
		t.Fatalf("full clusters = %+v, want cluster with FollowedSharerCount=1", full.Clusters)
	}

	// 1. New backlink attachment on standalone surfaces standalone in delta sync with count=2.
	t1 := now
	since1 := now.Add(-10 * time.Second)
	if _, err := d.Exec(ctx, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, created_at) VALUES (?, ?, 'https://rank.example/standalone', 'link', ?)`,
		p2, standalone, db.FormatTime(t1)); err != nil {
		t.Fatalf("insert backlink attachment: %v", err)
	}
	deltaBacklink, err := streamSvc.GetSync(ctx, &since1, 100)
	if err != nil {
		t.Fatalf("GetSync delta backlink: %v", err)
	}
	if len(deltaBacklink.Articles) != 1 || deltaBacklink.Articles[0].ID != standalone || deltaBacklink.Articles[0].FollowedSharerCount != 2 {
		t.Fatalf("delta backlink articles = %+v, want standalone (%d) with FollowedSharerCount=2", deltaBacklink.Articles, standalone)
	}

	// 2. Direct cluster attachment from acct2 surfaces clusterID in delta sync with count=2.
	t2 := now.Add(20 * time.Second)
	since2 := t2.Add(-1 * time.Second)
	if _, err := d.Exec(ctx, `INSERT INTO social_post_attachments (social_post_id, cluster_id, canonical_url, match_kind, created_at) VALUES (?, ?, '', 'semantic', ?)`,
		p2, clusterID, db.FormatTime(t2)); err != nil {
		t.Fatalf("insert direct cluster attachment: %v", err)
	}
	deltaCluster, err := streamSvc.GetSync(ctx, &since2, 100)
	if err != nil {
		t.Fatalf("GetSync delta direct cluster: %v", err)
	}
	if len(deltaCluster.Clusters) != 1 || deltaCluster.Clusters[0].ID != clusterID || deltaCluster.Clusters[0].FollowedSharerCount != 2 {
		t.Fatalf("delta direct cluster = %+v, want cluster %d with FollowedSharerCount=2", deltaCluster.Clusters, clusterID)
	}

	// 3. Muting acct2 (which has a backlink on standalone and a direct semantic cluster attachment) updates both.
	t3 := now.Add(40 * time.Second)
	since3 := t3.Add(-1 * time.Second)
	socialSvc.WithClock(func() time.Time { return t3 })
	if _, err := socialSvc.SetAccountMuted(ctx, acct2, true); err != nil {
		t.Fatalf("SetAccountMuted(acct2, true): %v", err)
	}
	deltaMute, err := streamSvc.GetSync(ctx, &since3, 100)
	if err != nil {
		t.Fatalf("GetSync delta mute: %v", err)
	}
	var gotStandaloneMute, gotClusterMute bool
	for _, a := range deltaMute.Articles {
		if a.ID == standalone {
			gotStandaloneMute = true
			if a.FollowedSharerCount != 1 {
				t.Errorf("after mute standalone FollowedSharerCount = %d, want 1", a.FollowedSharerCount)
			}
		}
	}
	for _, c := range deltaMute.Clusters {
		if c.ID == clusterID {
			gotClusterMute = true
			if c.FollowedSharerCount != 1 {
				t.Errorf("after mute cluster FollowedSharerCount = %d, want 1", c.FollowedSharerCount)
			}
		}
	}
	if !gotStandaloneMute || !gotClusterMute {
		t.Fatalf("delta mute missing targets: standalone=%v cluster=%v", gotStandaloneMute, gotClusterMute)
	}

	// 4. Disabling the source flips is_followed=0 via recomputeFollowedTx and triggers delta sync on articles and direct clusters.
	t4 := now.Add(60 * time.Second)
	since4 := t4.Add(-1 * time.Second)
	socialSvc.WithClock(func() time.Time { return t4 })
	falseVal := false
	if _, err := socialSvc.UpdateSource(ctx, sourceID, service.SocialSourcePatch{Enabled: &falseVal}); err != nil {
		t.Fatalf("UpdateSource disable: %v", err)
	}
	deltaUnfollow, err := streamSvc.GetSync(ctx, &since4, 100)
	if err != nil {
		t.Fatalf("GetSync delta unfollow: %v", err)
	}
	var gotStandaloneUnfollow, gotClusterUnfollow bool
	for _, a := range deltaUnfollow.Articles {
		if a.ID == standalone {
			gotStandaloneUnfollow = true
			if a.FollowedSharerCount != 0 {
				t.Errorf("after unfollow standalone FollowedSharerCount = %d, want 0", a.FollowedSharerCount)
			}
		}
	}
	for _, c := range deltaUnfollow.Clusters {
		if c.ID == clusterID {
			gotClusterUnfollow = true
			if c.FollowedSharerCount != 0 {
				t.Errorf("after unfollow cluster FollowedSharerCount = %d, want 0", c.FollowedSharerCount)
			}
		}
	}
	if !gotStandaloneUnfollow || !gotClusterUnfollow {
		t.Fatalf("delta unfollow missing targets: standalone=%v cluster=%v", gotStandaloneUnfollow, gotClusterUnfollow)
	}

	// 5. Routine account updated_at refresh without flipping follow/mute stays a no-op in delta sync.
	t5 := now.Add(80 * time.Second)
	since5 := t5.Add(-1 * time.Second)
	if _, err := d.Exec(ctx, `UPDATE social_accounts SET updated_at = ? WHERE id = ?`, db.FormatTime(t5), acct1); err != nil {
		t.Fatalf("bump account updated_at: %v", err)
	}
	deltaNoop, err := streamSvc.GetSync(ctx, &since5, 100)
	if err != nil {
		t.Fatalf("GetSync delta noop: %v", err)
	}
	if len(deltaNoop.Articles) != 0 || len(deltaNoop.Clusters) != 0 {
		t.Fatalf("delta noop returned articles=%d clusters=%d, want 0 and 0", len(deltaNoop.Articles), len(deltaNoop.Clusters))
	}
}
