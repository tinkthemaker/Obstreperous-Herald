package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/obra/edition/internal/api"
	"github.com/obra/edition/internal/config"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
	"github.com/obra/edition/internal/social"
)

type appSocialEmbedder struct {
	mu    sync.Mutex
	calls []string
}

func (e *appSocialEmbedder) Embed(_ context.Context, _ string, texts []string) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, texts...)
	out := make([][]float32, len(texts))
	for i := range texts {
		if strings.Contains(texts[i], "Real Extracted Title") || strings.Contains(texts[i], "Social Only Piece") {
			out[i] = []float32{0.0, 0.0, 1.0, 0.0}
		} else {
			out[i] = []float32{0.9, 0.2, 0.1, 0.05}
		}
	}
	return out, nil
}

type appSocialDecider struct{}

func (d *appSocialDecider) Decide(_ context.Context, _ string, _ string, prompts map[string]string) (map[string]float64, error) {
	out := make(map[string]float64, len(prompts))
	for k := range prompts {
		if strings.HasPrefix(k, "cand_") {
			out[k] = 0.92
		} else {
			out[k] = 0.1
		}
	}
	return out, nil
}

type appSocialTransport struct {
	articleHTML string
}

func (t *appSocialTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Hostname() == "news.example" {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(t.articleHTML)),
			Request:    req,
		}, nil
	}
	return nil, fmt.Errorf("unexpected external request in test: %s", req.URL.String())
}

func appSocialRequest(t *testing.T, client *http.Client, method, url string, cookie *http.Cookie, bearer string, body any) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, url, err)
		}
		rdr = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", "http://localhost")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, url, err)
	}
	payload, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read %s %s: %v", method, url, err)
	}
	return resp, payload
}

func drainAppQueue(t *testing.T, ctx context.Context, application *App) {
	t.Helper()
	for i := 0; i < 64; i++ {
		ran, err := application.Queue.RunOnce(ctx)
		if err != nil {
			t.Fatalf("Queue.RunOnce: %v", err)
		}
		if !ran {
			return
		}
	}
	t.Fatal("queue did not drain within 64 jobs")
}

func TestSocialEndToEndPipelineWithBluesky(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	now := time.Now().UTC()

	var bskyURL string
	bskySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xrpc/com.atproto.identity.resolveHandle":
			_ = json.NewEncoder(w).Encode(map[string]string{"did": "did:plc:me"})
		case "/did:plc:me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "did:plc:me",
				"alsoKnownAs": []string{"at://me.bsky.social"},
				"service": []map[string]any{{
					"id":              "#atproto_pds",
					"type":            "AtprotoPersonalDataServer",
					"serviceEndpoint": bskyURL,
				}},
			})
		case "/xrpc/com.atproto.server.createSession":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"did":        "did:plc:me",
				"handle":     "me.bsky.social",
				"accessJwt":  "tok-1",
				"refreshJwt": "ref-1",
			})
		case "/xrpc/app.bsky.graph.getFollows":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"follows": []map[string]any{
					{"did": "did:plc:alice", "handle": "alice.bsky.social", "displayName": "Alice"},
					{"did": "did:plc:bob", "handle": "bob.bsky.social", "displayName": "Bob"},
					{"did": "did:plc:carol", "handle": "carol.bsky.social", "displayName": "Carol"},
				},
			})
		case "/xrpc/app.bsky.feed.getTimeline":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"feed": []map[string]any{
					{
						"post": map[string]any{
							"uri":       "at://did:plc:alice/app.bsky.feed.post/rss1",
							"indexedAt": db.FormatTime(now.Add(-5 * time.Minute)),
							"likeCount": 14,
							"author":    map[string]any{"did": "did:plc:alice", "handle": "alice.bsky.social", "displayName": "Alice"},
							"record": map[string]any{
								"text":      "Alice commentary on the SQLite WAL checkpoint benchmark results.",
								"createdAt": db.FormatTime(now.Add(-5 * time.Minute)),
							},
							"embed": map[string]any{
								"$type":    "app.bsky.embed.external#view",
								"external": map[string]any{"uri": "https://news.example/rss-story?utm_source=bsky", "title": "SQLite WAL Story"},
							},
						},
					},
					{
						"post": map[string]any{
							"uri":       "at://did:plc:bob/app.bsky.feed.post/rss2",
							"indexedAt": db.FormatTime(now.Add(-6 * time.Minute)),
							"likeCount": 9,
							"author":    map[string]any{"did": "did:plc:bob", "handle": "bob.bsky.social", "displayName": "Bob"},
							"record": map[string]any{
								"text":      "Bob also breaks down the concurrency numbers in this SQLite piece.",
								"createdAt": db.FormatTime(now.Add(-6 * time.Minute)),
							},
							"embed": map[string]any{
								"$type":    "app.bsky.embed.external#view",
								"external": map[string]any{"uri": "https://news.example/rss-story", "title": "SQLite WAL Story"},
							},
						},
					},
					{
						"post": map[string]any{
							"uri":       "at://did:plc:carol/app.bsky.feed.post/rss3",
							"indexedAt": db.FormatTime(now.Add(-7 * time.Minute)),
							"likeCount": 7,
							"author":    map[string]any{"did": "did:plc:carol", "handle": "carol.bsky.social", "displayName": "Carol"},
							"record": map[string]any{
								"text":      "Carol adds production experience running SQLite in single-writer mode.",
								"createdAt": db.FormatTime(now.Add(-7 * time.Minute)),
							},
							"embed": map[string]any{
								"$type":    "app.bsky.embed.external#view",
								"external": map[string]any{"uri": "https://news.example/rss-story", "title": "SQLite WAL Story"},
							},
						},
					},
					{
						"post": map[string]any{
							"uri":       "at://did:plc:alice/app.bsky.feed.post/social1",
							"indexedAt": db.FormatTime(now.Add(-4 * time.Minute)),
							"likeCount": 5,
							"author":    map[string]any{"did": "did:plc:alice", "handle": "alice.bsky.social", "displayName": "Alice"},
							"record": map[string]any{
								"text":      "Brand new writeup shared only on Bluesky with insightful systems notes.",
								"createdAt": db.FormatTime(now.Add(-4 * time.Minute)),
							},
							"embed": map[string]any{
								"$type":    "app.bsky.embed.external#view",
								"external": map[string]any{"uri": "https://news.example/social-only", "title": "Social Only Piece"},
							},
						},
					},
					{
						"post": map[string]any{
							"uri":       "at://did:plc:alice/app.bsky.feed.post/linkless1",
							"indexedAt": db.FormatTime(now.Add(-3 * time.Minute)),
							"likeCount": 2,
							"author":    map[string]any{"did": "did:plc:alice", "handle": "alice.bsky.social", "displayName": "Alice"},
							"record": map[string]any{
								"text":      "Linkless reaction: distributed SQLite WAL checkpoints completely changed how we operate single-node readers.",
								"createdAt": db.FormatTime(now.Add(-3 * time.Minute)),
							},
						},
					},
				},
			})
		case "/xrpc/app.bsky.feed.searchPosts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hitsTotal": 18,
				"posts": []map[string]any{{
					"uri":       "at://did:plc:net1/app.bsky.feed.post/n1",
					"indexedAt": db.FormatTime(now.Add(-2 * time.Minute)),
					"likeCount": 25,
					"author":    map[string]any{"did": "did:plc:net1", "handle": "net1.bsky.social", "displayName": "Network Researcher"},
					"record": map[string]any{
						"text":      "Substantive network backlink analysis corroborating the WAL benchmark findings.",
						"createdAt": db.FormatTime(now.Add(-2 * time.Minute)),
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer bskySrv.Close()
	bskyURL = bskySrv.URL

	// Seed an existing RSS feed, article, and article embedding for Phase 1 dedup & Phase 2 matching.
	var rssFeedID int64
	if err := d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://news.example/feed.xml', 'News RSS') RETURNING id`).Scan(&rssFeedID); err != nil {
		t.Fatalf("insert rss feed: %v", err)
	}
	var rssArtID int64
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, extraction_status, published_at)
		VALUES (?, 'rss-1', 'https://news.example/rss-story', 'https://news.example/rss-story', 'SQLite WAL Story', 'Deep benchmark of SQLite WAL checkpoints under concurrent writes.', 'ok', ?)
		RETURNING id`, rssFeedID, db.FormatTime(now.Add(-1*time.Hour))).Scan(&rssArtID); err != nil {
		t.Fatalf("insert rss article: %v", err)
	}
	vec := db.EncodeVector([]float32{0.9, 0.2, 0.1, 0.05})
	if _, err := d.Exec(ctx, `INSERT INTO article_embeddings (article_id, model, dims, embedding) VALUES (?, 'test-embed', 4, ?)`, rssArtID, vec); err != nil {
		t.Fatalf("insert article embedding: %v", err)
	}

	application, err := New(ctx, config.Config{
		Password:          "hunter2",
		SessionSecret:     "app-social-test-session-secret",
		APIToken:          "ed_app_social_e2e_token",
		LunaRouteBaseURL:  "http://127.0.0.1:1",
		EmbedModel:        "test-embed",
		DeciderModel:      "test-decider",
		LLMModel:          "test-llm",
		AllowPrivateFeeds: true,
		Timezone:          "UTC",
	},
		WithDB(d),
		WithHTTPClient(&http.Client{Transport: &appSocialTransport{articleHTML: appSavedPage()}}),
		WithBlueskyOptions(social.BlueskyOptions{
			HTTPClient:      bskySrv.Client(),
			IdentityURL:     bskySrv.URL,
			PLCDirectoryURL: bskySrv.URL,
			DefaultPDSURL:   bskySrv.URL,
		}),
		WithLunaRouteClients(&appSocialEmbedder{}, &appSocialDecider{}, &appSavedLLM{}),
	)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	apiSrv := httptest.NewServer(application.Handler)
	defer apiSrv.Close()
	client := apiSrv.Client()

	// Log in via session cookie for session-only social endpoints.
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

	// 1. Connect Bluesky source via POST /api/social/sources/bluesky.
	resp, body := appSocialRequest(t, client, http.MethodPost, apiSrv.URL+"/api/social/sources/bluesky", sessionCookie, "", map[string]any{
		"handle":       "me.bsky.social",
		"app_password": "app-password-123",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/social/sources/bluesky status = %d, body = %s", resp.StatusCode, body)
	}
	var connectOut struct {
		Source model.SocialSource `json:"source"`
	}
	if err := json.Unmarshal(body, &connectOut); err != nil {
		t.Fatalf("decode connect source: %v", err)
	}
	srcID := connectOut.Source.ID

	// 2. Drain background jobs (social_follows_sync, social_timeline_poll, hydrate, social_embed_post, social_cluster_post, rank_refresh).
	drainAppQueue(t, ctx, application)

	var failedJobs int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE status = 'failed'`).Scan(&failedJobs); err != nil {
		t.Fatalf("count failed jobs: %v", err)
	}
	if failedJobs != 0 {
		t.Fatalf("failed jobs = %d, want 0", failedJobs)
	}
	var rankRefreshDone int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND status = 'done'`, jobs.KindRankRefresh).Scan(&rankRefreshDone); err != nil {
		t.Fatalf("count rank_refresh jobs: %v", err)
	}
	if rankRefreshDone < 1 {
		t.Errorf("completed rank_refresh jobs = %d, want >= 1", rankRefreshDone)
	}

	// Verify RSS article was NOT duplicated, and social-only article was promoted into edition://social-links.
	var totalArticles int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM articles`).Scan(&totalArticles)
	if totalArticles != 2 {
		t.Errorf("total articles = %d, want 2 (1 RSS + 1 promoted social-only)", totalArticles)
	}
	var socialOnlyID int64
	var socialFeedKind string
	if err := d.QueryRow(ctx, `
		SELECT a.id, f.kind FROM articles a JOIN feeds f ON f.id = a.feed_id
		WHERE a.canonical_url = 'https://news.example/social-only'`).Scan(&socialOnlyID, &socialFeedKind); err != nil {
		t.Fatalf("load promoted social-only article: %v", err)
	}
	if socialFeedKind != "social" {
		t.Errorf("promoted feed kind = %q, want social", socialFeedKind)
	}

	// Verify Phase 2 linkless reaction was embedded and semantically attached to rssArtID.
	var linklessPostID int64
	_ = d.QueryRow(ctx, `SELECT id FROM social_posts WHERE remote_id = 'at://did:plc:alice/app.bsky.feed.post/linkless1'`).Scan(&linklessPostID)
	var embedCount, semanticCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM social_post_embeddings WHERE social_post_id = ?`, linklessPostID).Scan(&embedCount)
	_ = d.QueryRow(ctx, `SELECT count(*) FROM social_post_attachments WHERE social_post_id = ? AND article_id = ? AND match_kind = 'semantic'`, linklessPostID, rssArtID).Scan(&semanticCount)
	if embedCount != 1 || semanticCount != 1 {
		t.Errorf("Phase 2 linkless post embedCount=%d semanticCount=%d, want 1/1", embedCount, semanticCount)
	}

	// 3. GET /api/stories/article/{rssArtID}/voices?refresh=1 returns full uncapped voices (3 followed + 1 network = 4).
	resp, body = appSocialRequest(t, client, http.MethodGet,
		fmt.Sprintf("%s/api/stories/article/%d/voices?refresh=1", apiSrv.URL, rssArtID),
		nil, "ed_app_social_e2e_token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET voices status = %d, body = %s", resp.StatusCode, body)
	}
	var voicesOut model.StoryVoicesSummary
	if err := json.Unmarshal(body, &voicesOut); err != nil {
		t.Fatalf("decode voices: %v", err)
	}
	if len(voicesOut.InlineVoices) != 4 || voicesOut.TotalVoices != 18 || voicesOut.FollowedCount != 3 {
		t.Errorf("full voices = %+v, want 4 inline voices, TotalVoices=18, FollowedCount=3", voicesOut)
	}

	// 4. GET /api/stream?scope=social returns both stories, with inline voices capped at 3 on stream cards.
	resp, body = appSocialRequest(t, client, http.MethodGet,
		apiSrv.URL+"/api/stream?scope=social&filter=unread&sort=ranked",
		nil, "ed_app_social_e2e_token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET social stream status = %d, body = %s", resp.StatusCode, body)
	}
	var page model.StreamPage
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode stream: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("social stream items = %d, want 2", len(page.Items))
	}
	var rssStreamVoices *model.StoryVoicesSummary
	for _, it := range page.Items {
		if it.ID == rssArtID {
			rssStreamVoices = it.Voices
		}
	}
	if rssStreamVoices == nil || len(rssStreamVoices.InlineVoices) != 3 {
		t.Errorf("stream rss voices = %+v, want 3 inline voices (capped)", rssStreamVoices)
	}

	// 5. Mute Alice and verify her voices disappear from both /voices and stream.
	var aliceID int64
	_ = d.QueryRow(ctx, `SELECT id FROM social_accounts WHERE remote_id = 'did:plc:alice'`).Scan(&aliceID)
	resp, body = appSocialRequest(t, client, http.MethodPost,
		fmt.Sprintf("%s/api/social/accounts/%d/mute", apiSrv.URL, aliceID),
		sessionCookie, "", map[string]any{"muted": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mute alice status = %d, body = %s", resp.StatusCode, body)
	}
	resp, body = appSocialRequest(t, client, http.MethodGet,
		fmt.Sprintf("%s/api/stories/article/%d/voices", apiSrv.URL, rssArtID),
		nil, "ed_app_social_e2e_token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET voices after mute status = %d, body = %s", resp.StatusCode, body)
	}
	var mutedVoices model.StoryVoicesSummary
	_ = json.Unmarshal(body, &mutedVoices)
	for _, v := range mutedVoices.InlineVoices {
		if v.AccountID == aliceID {
			t.Errorf("muted account alice still present in voices: %+v", v)
		}
	}

	// 6. Disconnect Bluesky source -> 200 {"status":"ok"} while preserving promoted social-only article.
	resp, body = appSocialRequest(t, client, http.MethodDelete,
		fmt.Sprintf("%s/api/social/sources/%d", apiSrv.URL, srcID),
		sessionCookie, "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE social source status = %d, body = %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"ok"`) {
		t.Errorf("disconnect body = %s, want status ok", body)
	}
	var preserved int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE id = ?`, socialOnlyID).Scan(&preserved)
	if preserved != 1 {
		t.Errorf("promoted social-only article count after disconnect = %d, want 1", preserved)
	}
}

func TestEnqueueDueSocialJobs(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	application, err := New(ctx, config.Config{
		SessionSecret: "app-social-scheduler-secret",
		Timezone:      "UTC",
	}, WithDB(d))
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	// Seed 4 social sources:
	// 1. Enabled, never synced, follows_and_network -> due for poll + follows + enables backlinks
	// 2. Enabled, fresh (synced 5m ago, follows 1h ago) -> NOT due
	// 3. Enabled, stale (synced 11m ago, follows 13h ago) -> due for poll + follows
	// 4. Disabled, never synced -> NOT due
	var src1, src2, src3, src4 int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO social_sources (platform, account_id, handle, config_json, enabled) VALUES ('bluesky', 'did:1', 's1.example', '{"voice_scope":"follows_and_network"}', 1) RETURNING id`).Scan(&src1)
	_ = d.WriteQueryRow(ctx, `INSERT INTO social_sources (platform, account_id, handle, config_json, last_synced_at, follows_synced_at, enabled) VALUES ('bluesky', 'did:2', 's2.example', '{"voice_scope":"follows_only"}', ?, ?, 1) RETURNING id`,
		db.FormatTime(now.Add(-5*time.Minute)), db.FormatTime(now.Add(-1*time.Hour))).Scan(&src2)
	_ = d.WriteQueryRow(ctx, `INSERT INTO social_sources (platform, account_id, handle, config_json, last_synced_at, follows_synced_at, enabled) VALUES ('bluesky', 'did:3', 's3.example', '{"voice_scope":"follows_only"}', ?, ?, 1) RETURNING id`,
		db.FormatTime(now.Add(-11*time.Minute)), db.FormatTime(now.Add(-13*time.Hour))).Scan(&src3)
	_ = d.WriteQueryRow(ctx, `INSERT INTO social_sources (platform, account_id, handle, config_json, enabled) VALUES ('bluesky', 'did:4', 's4.example', '{"voice_scope":"follows_and_network"}', 0) RETURNING id`).Scan(&src4)

	// Seed 20 multi-source cluster canonical URLs (plus 1 single-source cluster and 1 fresh-cached URL).
	var feed1, feed2 int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://f1.example/rss', 'F1') RETURNING id`).Scan(&feed1)
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://f2.example/rss', 'F2') RETURNING id`).Scan(&feed2)

	for i := 0; i < 20; i++ {
		var cID int64
		_ = d.WriteQueryRow(ctx, `INSERT INTO story_clusters (headline, first_published_at, last_published_at, article_count, distinct_feed_count) VALUES (?, ?, ?, 2, 2) RETURNING id`,
			fmt.Sprintf("Cluster %d", i), db.FormatTime(now.Add(-time.Duration(i+1)*time.Hour)), db.FormatTime(now.Add(-time.Duration(i+1)*time.Hour))).Scan(&cID)
		u := fmt.Sprintf("https://story.example/c-%d", i)
		var aID int64
		_ = d.WriteQueryRow(ctx, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, published_at) VALUES (?, ?, ?, ?, 'Title', ?) RETURNING id`,
			feed1, u, u, u, db.FormatTime(now.Add(-time.Duration(i+1)*time.Hour))).Scan(&aID)
		_, _ = d.Exec(ctx, `INSERT INTO story_cluster_articles (cluster_id, article_id) VALUES (?, ?)`, cID, aID)
	}
	// Mark c-0 as having fresh backlink cache -> must be skipped.
	_, _ = d.Exec(ctx, `INSERT INTO social_backlink_cache (platform, canonical_url, hits_total, fetched_at, expires_at) VALUES ('bluesky', 'https://story.example/c-0', 5, ?, ?)`,
		db.FormatTime(now.Add(-5*time.Minute)), db.FormatTime(now.Add(30*time.Minute)))
	// Mark c-1 as having expired backlink cache -> must be re-enqueued.
	_, _ = d.Exec(ctx, `INSERT INTO social_backlink_cache (platform, canonical_url, hits_total, fetched_at, expires_at) VALUES ('bluesky', 'https://story.example/c-1', 5, ?, ?)`,
		db.FormatTime(now.Add(-2*time.Hour)), db.FormatTime(now.Add(-1*time.Minute)))

	// Single-source cluster must NOT be enriched.
	var singleCID, singleAID int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO story_clusters (headline, first_published_at, last_published_at, article_count, distinct_feed_count) VALUES ('Single', ?, ?, 1, 1) RETURNING id`,
		db.FormatTime(now.Add(-10*time.Minute)), db.FormatTime(now.Add(-10*time.Minute))).Scan(&singleCID)
	_ = d.WriteQueryRow(ctx, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, published_at) VALUES (?, 'single', 'https://story.example/single', 'https://story.example/single', 'Single', ?) RETURNING id`,
		feed2, db.FormatTime(now.Add(-10*time.Minute))).Scan(&singleAID)
	_, _ = d.Exec(ctx, `INSERT INTO story_cluster_articles (cluster_id, article_id) VALUES (?, ?)`, singleCID, singleAID)

	if err := application.enqueueDueSocialJobs(ctx, now); err != nil {
		t.Fatalf("enqueueDueSocialJobs: %v", err)
	}
	// Calling again in same tick dedupes cleanly.
	if err := application.enqueueDueSocialJobs(ctx, now); err != nil {
		t.Fatalf("enqueueDueSocialJobs second call: %v", err)
	}

	var pollPayloads, followPayloads, backlinkPayloads []string
	rows, err := d.Query(ctx, `SELECT kind, payload FROM jobs WHERE status = 'pending' ORDER BY id ASC`)
	if err != nil {
		t.Fatalf("query jobs: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, payload string
		_ = rows.Scan(&kind, &payload)
		switch kind {
		case service.JobKindSocialTimelinePoll:
			pollPayloads = append(pollPayloads, payload)
		case service.JobKindSocialFollowsSync:
			followPayloads = append(followPayloads, payload)
		case service.JobKindSocialBacklink:
			backlinkPayloads = append(backlinkPayloads, payload)
		}
	}

	if len(pollPayloads) != 2 || len(followPayloads) != 2 {
		t.Fatalf("enqueued poll=%v follows=%v, want 2 each (sources %d and %d only)", pollPayloads, followPayloads, src1, src3)
	}
	joinedPolls := strings.Join(pollPayloads, ",")
	if strings.Contains(joinedPolls, fmt.Sprintf("%d", src2)) || strings.Contains(joinedPolls, fmt.Sprintf("%d", src4)) {
		t.Errorf("unexpected source in pollPayloads: %v", pollPayloads)
	}
	if len(backlinkPayloads) != 15 {
		t.Fatalf("backlink jobs = %d, want cap of 15", len(backlinkPayloads))
	}
	joinedBacklinks := strings.Join(backlinkPayloads, ",")
	if strings.Contains(joinedBacklinks, "https://story.example/c-0") {
		t.Errorf("freshly cached URL c-0 was enqueued: %v", backlinkPayloads)
	}
	if !strings.Contains(joinedBacklinks, "https://story.example/c-1") {
		t.Errorf("expired cache URL c-1 was not enqueued: %v", backlinkPayloads)
	}
	if strings.Contains(joinedBacklinks, "https://story.example/single") {
		t.Errorf("single-source cluster URL was enqueued: %v", backlinkPayloads)
	}

	// If no enabled source has follows_and_network, backlink enrichment enqueues 0 jobs.
	_, _ = d.Exec(ctx, `UPDATE social_sources SET config_json = '{"voice_scope":"follows_only"}' WHERE id = ?`, src1)
	_, _ = d.Exec(ctx, `DELETE FROM jobs`)
	if err := application.enqueueDueSocialJobs(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("enqueueDueSocialJobs follows_only: %v", err)
	}
	var backlinkCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = ?`, service.JobKindSocialBacklink).Scan(&backlinkCount)
	if backlinkCount != 0 {
		t.Errorf("backlink jobs when follows_only = %d, want 0", backlinkCount)
	}

	// Enabling both Bluesky and HN with follows_and_network enqueues separate per-platform backlink jobs.
	if _, err := d.Exec(ctx, `UPDATE social_sources SET config_json = '{"voice_scope":"follows_and_network"}' WHERE id = ?`, src1); err != nil {
		t.Fatalf("re-enable bluesky voice_scope: %v", err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO social_sources (platform, account_id, handle, auth_mode, enabled, config_json) VALUES ('hn', 'hn-public', 'hn', 'public', 1, '{"voice_scope":"follows_and_network"}')`); err != nil {
		t.Fatalf("insert hn social source: %v", err)
	}
	_, _ = d.Exec(ctx, `DELETE FROM jobs`)
	if err := application.enqueueDueSocialJobs(ctx, now.Add(48*time.Hour)); err != nil {
		t.Fatalf("enqueueDueSocialJobs multi-platform: %v", err)
	}
	multiRows, err := d.Query(ctx, `SELECT payload FROM jobs WHERE kind = ?`, service.JobKindSocialBacklink)
	if err != nil {
		t.Fatalf("query multi-platform backlink jobs: %v", err)
	}
	defer multiRows.Close()
	seenPlats := map[string]int{}
	for multiRows.Next() {
		var payload string
		_ = multiRows.Scan(&payload)
		var p struct {
			Platform string `json:"platform"`
		}
		if err := json.Unmarshal([]byte(payload), &p); err == nil {
			seenPlats[p.Platform]++
		}
	}
	if seenPlats["bluesky"] == 0 || seenPlats["hn"] == 0 {
		t.Fatalf("expected backlink jobs for both bluesky and hn, got %v", seenPlats)
	}
}

type appFeedbackTransport struct {
	articleHTML string
	fallback    http.RoundTripper
}

func (t *appFeedbackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Hostname() == "news.example" {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(t.articleHTML)),
			Request:    req,
		}, nil
	}
	return t.fallback.RoundTrip(req)
}

func TestSocialEndToEndPipelineWithFeedback(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	now := time.Now().UTC()
	const fbTok = "app-e2e-fb-tok-99"

	fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feeds/" + fbTok + "/sources.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":   1,
				"generator": "Feedback",
				"sources": []map[string]any{
					{"id": 1, "platform": "x", "kind": "following", "title": "X Following", "slug": "following", "stored_item_count": 1},
					{"id": 2, "platform": "linkedin", "kind": "mentions", "title": "LinkedIn Comments", "slug": "comments", "stored_item_count": 1},
				},
			})
		case "/feeds/" + fbTok + "/x/following.json":
			w.Header().Set("Content-Type", "application/feed+json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "https://jsonfeed.org/version/1.1",
				"title":   "X Following",
				"items": []map[string]any{{
					"id":             "x-1",
					"url":            "https://x.com/alice/status/1",
					"content_text":   "Alice sharing a brand new systems writeup exclusively via Feedback.",
					"date_published": db.FormatTime(now.Add(-5 * time.Minute)),
					"_feedback": map[string]any{
						"platform":      "x",
						"remote_id":     "x-1",
						"author_handle": "alice",
						"author_name":   "Alice",
						"outbound_urls": []map[string]any{{"resolved_url": "https://news.example/social-only", "title": "Social Only Piece"}},
					},
				}},
			})
		case "/feeds/" + fbTok + "/linkedin/comments.json":
			w.Header().Set("Content-Type", "application/feed+json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "https://jsonfeed.org/version/1.1",
				"title":   "LinkedIn Comments",
				"items": []map[string]any{{
					"id":             "li-1",
					"url":            "https://www.linkedin.com/feed/update/urn:li:activity:1",
					"content_text":   "Linkless LinkedIn mention: distributed SQLite WAL checkpoints completely changed how we operate single-node readers.",
					"date_published": db.FormatTime(now.Add(-2 * time.Hour)),
					"_feedback": map[string]any{
						"platform":             "linkedin",
						"remote_id":            "li-1",
						"author_handle":        "li-commenter",
						"author_name":          "LI Commenter",
						"is_reply":             true,
						"reply_root_remote_id": "urn:li:activity:stranger",
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fbSrv.Close()

	var rssFeedID, rssArtID int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://news.example/feed.xml', 'News RSS') RETURNING id`).Scan(&rssFeedID)
	_ = d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, extraction_status, published_at)
		VALUES (?, 'rss-1', 'https://news.example/rss-story', 'https://news.example/rss-story', 'SQLite WAL Story', 'Deep benchmark of SQLite WAL checkpoints.', 'ok', ?)
		RETURNING id`, rssFeedID, db.FormatTime(now.Add(-1*time.Hour))).Scan(&rssArtID)
	vec := db.EncodeVector([]float32{0.9, 0.2, 0.1, 0.05})
	_, _ = d.Exec(ctx, `INSERT INTO article_embeddings (article_id, model, dims, embedding) VALUES (?, 'test-embed', 4, ?)`, rssArtID, vec)

	fbTransport := fbSrv.Client().Transport
	if fbTransport == nil {
		fbTransport = http.DefaultTransport
	}
	application, err := New(ctx, config.Config{
		Password:          "hunter2",
		SessionSecret:     "app-feedback-e2e-secret",
		APIToken:          "ed_app_feedback_e2e",
		LunaRouteBaseURL:  "http://127.0.0.1:1",
		EmbedModel:        "test-embed",
		DeciderModel:      "test-decider",
		LLMModel:          "test-llm",
		AllowPrivateFeeds: true,
		Timezone:          "UTC",
	},
		WithDB(d),
		WithHTTPClient(&http.Client{Transport: &appFeedbackTransport{
			articleHTML: appSavedPage(),
			fallback:    fbTransport,
		}}),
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
		t.Fatalf("login failed: %d %s", loginResp.StatusCode, loginBody)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == api.SessionCookieName {
			sessionCookie = c
		}
	}

	resp, body := appSocialRequest(t, client, http.MethodPost, apiSrv.URL+"/api/social/sources/feedback", sessionCookie, "", map[string]any{
		"url": fbSrv.URL + "/feeds/" + fbTok + "/all.opml",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/social/sources/feedback status = %d, body = %s", resp.StatusCode, body)
	}

	drainAppQueue(t, ctx, application)

	var failedJobs int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE status = 'failed'`).Scan(&failedJobs)
	if failedJobs != 0 {
		t.Fatalf("failed jobs = %d, want 0", failedJobs)
	}

	var xFeedURL string
	if err := d.QueryRow(ctx, `SELECT f.url FROM articles a JOIN feeds f ON f.id = a.feed_id WHERE a.canonical_url = 'https://news.example/social-only'`).Scan(&xFeedURL); err != nil {
		t.Fatalf("promoted social-only article missing: %v", err)
	}
	if xFeedURL != "edition://social-links/x" {
		t.Errorf("promoted feed url = %q, want edition://social-links/x", xFeedURL)
	}

	// Linkless LinkedIn mention should have embedded, semantically attached to rssArtID, and surfaced inline in GetVoices with 0 likes.
	resp, body = appSocialRequest(t, client, http.MethodGet, fmt.Sprintf("%s/api/stories/article/%d/voices", apiSrv.URL, rssArtID), nil, "ed_app_feedback_e2e", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET voices status = %d, body = %s", resp.StatusCode, body)
	}
	var voices model.StoryVoicesSummary
	_ = json.Unmarshal(body, &voices)
	if len(voices.InlineVoices) != 1 || voices.InlineVoices[0].Handle != "li-commenter" || voices.InlineVoices[0].IsFollowed {
		t.Errorf("voices = %+v, want 1 unfollowed inline voice li-commenter", voices)
	}

	// Scheduler enqueues only timeline_poll for Feedback (no follows_sync, no backlink).
	_, _ = d.Exec(ctx, `UPDATE social_sources SET last_synced_at = NULL`)
	_, _ = d.Exec(ctx, `DELETE FROM jobs`)
	if err := application.enqueueDueSocialJobs(ctx, now.Add(20*time.Minute)); err != nil {
		t.Fatalf("enqueueDueSocialJobs: %v", err)
	}
	var polls, follows, backlinks int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = ?`, service.JobKindSocialTimelinePoll).Scan(&polls)
	_ = d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = ?`, service.JobKindSocialFollowsSync).Scan(&follows)
	_ = d.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind = ?`, service.JobKindSocialBacklink).Scan(&backlinks)
	if polls != 1 || follows != 0 || backlinks != 0 {
		t.Errorf("scheduled jobs = (poll=%d, follows=%d, backlinks=%d), want (1, 0, 0)", polls, follows, backlinks)
	}
}
