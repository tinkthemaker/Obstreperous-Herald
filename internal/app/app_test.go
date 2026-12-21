package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/api"
	"github.com/obra/edition/internal/config"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

func TestAppJSONFeedWiringEndToEndAndSSRF(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	const secretTok = "app-e2e-secret-token"

	fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/feeds/"+secretTok+"/all.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/feed+json")
		w.Header().Set("ETag", `"fb-app-1"`)
		_, _ = fmt.Fprintf(w, `{
			"version": "https://jsonfeed.org/version/1.1",
			"title": "Feedback E2E",
			"items": [
				{
					"id": "urn:feedback:x:901",
					"url": "https://x.com/alice/status/901",
					"external_url": "https://news.example/rss-story",
					"content_text": "Substantive engineering analysis of the SQLite WAL benchmark results.",
					"date_published": %q,
					"authors": [{"name": "Alice (@alice)", "url": "https://x.com/alice"}],
					"_feedback": {
						"platform": "x",
						"remote_id": "901",
						"author_handle": "alice",
						"author_name": "Alice",
						"outbound_urls": [{"resolved_url": "https://news.example/rss-story", "title": "SQLite WAL Story"}],
						"metrics": {"likes": 17}
					}
				},
				{
					"id": "urn:feedback:threads:902",
					"url": "https://www.threads.net/@bob/post/902",
					"content_text": "Linkless reaction: distributed SQLite WAL checkpoints completely changed how we run readers.",
					"date_published": %q,
					"authors": [{"name": "Bob", "url": "https://www.threads.net/@bob"}],
					"_feedback": {
						"platform": "threads",
						"remote_id": "902",
						"author_handle": "bob",
						"author_name": "Bob",
						"metrics": {"likes": 6}
					}
				}
			]
		}`, now.Add(-5*time.Minute).Format(time.RFC3339), now.Add(-4*time.Minute).Format(time.RFC3339))
	}))
	defer fbSrv.Close()

	// 1. AllowPrivateFeeds=false rejects loopback JSON Feed URL via NewSafeHTTPClient.
	dBlocked := db.NewTestDB(t)
	blockedApp, err := New(ctx, config.Config{
		SessionSecret:     "app-jf-blocked-secret",
		AllowPrivateFeeds: false,
		Timezone:          "UTC",
	}, WithDB(dBlocked))
	if err != nil {
		t.Fatalf("app.New blocked: %v", err)
	}
	if _, err := blockedApp.Social.ConnectJSONFeed(ctx, service.ConnectJSONFeedInput{
		FeedURL: fbSrv.URL + "/feeds/" + secretTok + "/all.json",
	}); err == nil {
		t.Fatal("expected AllowPrivateFeeds=false to block loopback jsonfeed URL")
	} else if strings.Contains(err.Error(), secretTok) {
		t.Fatalf("blocked ConnectJSONFeed error leaked secret token: %v", err)
	}

	// 2. AllowPrivateFeeds=true connects, polls, attaches RSS story, clusters linkless post, and skips backlink/follows scheduling.
	d := db.NewTestDB(t)
	var rssFeedID, rssArtID int64
	if err := d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://news.example/feed.xml', 'News RSS') RETURNING id`).Scan(&rssFeedID); err != nil {
		t.Fatalf("insert rss feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, extraction_status, published_at)
		VALUES (?, 'rss-1', 'https://news.example/rss-story', 'https://news.example/rss-story', 'SQLite WAL Story', 'Deep benchmark of SQLite WAL checkpoints.', 'ok', ?)
		RETURNING id`, rssFeedID, db.FormatTime(now.Add(-1*time.Hour))).Scan(&rssArtID); err != nil {
		t.Fatalf("insert rss article: %v", err)
	}
	vec := db.EncodeVector([]float32{0.9, 0.2, 0.1, 0.05})
	if _, err := d.Exec(ctx, `INSERT INTO article_embeddings (article_id, model, dims, embedding) VALUES (?, 'test-embed', 4, ?)`, rssArtID, vec); err != nil {
		t.Fatalf("insert article embedding: %v", err)
	}

	application, err := New(ctx, config.Config{
		Password:          "hunter2",
		SessionSecret:     "app-jf-e2e-secret",
		APIToken:          "ed_app_jf_e2e_token",
		EmbedModel:        "test-embed",
		DeciderModel:      "test-decider",
		LLMModel:          "test-llm",
		AllowPrivateFeeds: true,
		Timezone:          "UTC",
	},
		WithDB(d),
		WithLunaRouteClients(&appSocialEmbedder{}, &appSocialDecider{}, &appSavedLLM{}),
	)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	apiSrv := httptest.NewServer(application.Handler)
	defer apiSrv.Close()
	client := apiSrv.Client()

	loginResp, loginBody := appSocialRequest(t, client, http.MethodPost, apiSrv.URL+"/api/auth/login", nil, "", map[string]string{
		"password": "hunter2",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", loginResp.StatusCode, loginBody)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == api.SessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("missing session cookie")
	}

	resp, body := appSocialRequest(t, client, http.MethodPost, apiSrv.URL+"/api/social/sources/jsonfeed", sessionCookie, "", map[string]any{
		"feed_url": fbSrv.URL + "/feeds/" + secretTok + "/all.json",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/social/sources/jsonfeed status = %d, body = %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), secretTok) {
		t.Fatalf("API response leaked secret token: %s", body)
	}

	drainAppQueue(t, ctx, application)

	var failedJobs int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE status = 'failed'`).Scan(&failedJobs)
	if failedJobs != 0 {
		t.Fatalf("failed jobs = %d, want 0", failedJobs)
	}

	resp, body = appSocialRequest(t, client, http.MethodGet,
		fmt.Sprintf("%s/api/stories/article/%d/voices", apiSrv.URL, rssArtID),
		nil, "ed_app_jf_e2e_token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET voices status = %d, body = %s", resp.StatusCode, body)
	}
	var voices model.StoryVoicesSummary
	if err := json.Unmarshal(body, &voices); err != nil {
		t.Fatalf("decode voices: %v", err)
	}
	if voices.FollowedCount != 2 || len(voices.InlineVoices) != 2 {
		t.Errorf("voices = %+v, want FollowedCount=2 and 2 inline voices (1 link + 1 semantic)", voices)
	}

	// Periodic scheduler must NOT schedule follows sync or backlink lookups for jsonfeed-only setups.
	_, _ = d.Exec(ctx, `DELETE FROM jobs`)
	if err := application.enqueueDueSocialJobs(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("enqueueDueSocialJobs: %v", err)
	}
	var followOrBacklink int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind IN (?, ?)`, service.JobKindSocialFollowsSync, service.JobKindSocialBacklink).Scan(&followOrBacklink)
	if followOrBacklink != 0 {
		t.Errorf("scheduled follow/backlink jobs for jsonfeed = %d, want 0", followOrBacklink)
	}
	var pollJobs int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = ?`, service.JobKindSocialTimelinePoll).Scan(&pollJobs)
	if pollJobs != 1 {
		t.Errorf("scheduled timeline poll jobs = %d, want 1", pollJobs)
	}
}

func TestAppRunServerCleansFinishedJobsWithRetentionDisabled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	d := db.NewTestDB(t)
	now := time.Now().UTC()

	var feedID, articleID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://example.com/cleanup.xml', 'Cleanup Feed') RETURNING id`,
	).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, published_at, is_read)
		VALUES (?, 'old-read', 'https://example.com/old-read', 'Old Read', ?, 1) RETURNING id`,
		feedID, db.FormatTime(now.Add(-90*24*time.Hour))).Scan(&articleID); err != nil {
		t.Fatalf("insert article: %v", err)
	}

	insertJob := func(kind, status string, age time.Duration) int64 {
		t.Helper()
		ts := db.FormatTime(now.Add(-age))
		var id int64
		if err := d.WriteQueryRow(ctx, `
			INSERT INTO jobs (kind, status, payload, created_at, run_after)
			VALUES (?, ?, '{}', ?, ?) RETURNING id`,
			kind, status, ts, ts).Scan(&id); err != nil {
			t.Fatalf("insert job %s/%s: %v", kind, status, err)
		}
		return id
	}

	doneOld := insertJob("done_old", "done", jobs.DoneJobMaxAge+24*time.Hour)
	doneRecent := insertJob("done_recent", "done", 24*time.Hour)
	failedOld := insertJob("failed_old", "failed", jobs.FailedJobMaxAge+24*time.Hour)
	failed8d := insertJob("failed_8d", "failed", 8*24*time.Hour)
	var pendingOld int64
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO jobs (kind, status, payload, created_at, run_after)
		VALUES ('pending_old', 'pending', '{}', ?, ?) RETURNING id`,
		db.FormatTime(now.Add(-40*24*time.Hour)), db.FormatTime(now.Add(time.Hour))).Scan(&pendingOld); err != nil {
		t.Fatalf("insert pending_old job: %v", err)
	}

	application, err := New(ctx, config.Config{
		Addr:          "127.0.0.1:0",
		SessionSecret: "app-job-cleanup-test-secret",
		Timezone:      "UTC",
	}, WithDB(d))
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if application.Cfg.RetentionEnabled() {
		t.Fatal("expected default config to have retention disabled")
	}

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	runErr := make(chan error, 1)
	go func() {
		runErr <- application.RunServer(runCtx)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		var remaining int
		if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE id IN (?, ?)`, doneOld, failedOld).Scan(&remaining); err != nil {
			t.Fatalf("count old finished jobs: %v", err)
		}
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			stop()
			<-runErr
			t.Fatalf("RunServer did not clean up old finished jobs; %d remain", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("RunServer returned error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunServer did not stop after cancel")
	}

	var articleCount int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE id = ?`, articleID).Scan(&articleCount); err != nil {
		t.Fatalf("count article: %v", err)
	}
	if articleCount != 1 {
		t.Errorf("old read article count = %d, want 1 (job cleanup must never delete articles)", articleCount)
	}
	for name, id := range map[string]int64{
		"doneRecent": doneRecent,
		"failed8d":   failed8d,
		"pendingOld": pendingOld,
	} {
		var count int
		if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE id = ?`, id).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if count != 1 {
			t.Errorf("%s (id=%d) was deleted, want preserved", name, id)
		}
	}
}
