package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
	"github.com/obra/edition/internal/social"
)

type socialJob struct {
	kind      string
	dedupeKey string
	payload   json.RawMessage
}

type socialEnqueuer struct {
	mu   sync.Mutex
	jobs []socialJob
}

func (e *socialEnqueuer) Enqueue(_ context.Context, kind, dedupeKey string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.jobs = append(e.jobs, socialJob{kind: kind, dedupeKey: dedupeKey, payload: raw})
	return nil
}

func (e *socialEnqueuer) snapshot() []socialJob {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]socialJob(nil), e.jobs...)
}

type fakeBlueskyConnector struct {
	platform       string
	caps           social.Capabilities
	resolveFn      func(ctx context.Context, handle string) (string, string, string, error)
	createSessFn   func(ctx context.Context, pdsURL, identifier, appPassword string) (*social.BlueskyCredentials, error)
	syncFollowsFn  func(ctx context.Context, src social.SourceConfig) ([]social.NormalizedAccount, error)
	pollTimelineFn func(ctx context.Context, src social.SourceConfig, cursor string, since *time.Time) (social.TimelinePage, error)
	backlinksFn    func(ctx context.Context, src social.SourceConfig, canonicalURL string, limit int) (social.BacklinkResult, error)

	backlinkCalls int
}

func (f *fakeBlueskyConnector) Platform() string {
	if f.platform != "" {
		return f.platform
	}
	return "bluesky"
}
func (f *fakeBlueskyConnector) Capabilities() social.Capabilities { return f.caps }
func (f *fakeBlueskyConnector) ResolveIdentity(ctx context.Context, handle string) (string, string, string, error) {
	return f.resolveFn(ctx, handle)
}
func (f *fakeBlueskyConnector) CreateSession(ctx context.Context, pdsURL, identifier, appPassword string) (*social.BlueskyCredentials, error) {
	return f.createSessFn(ctx, pdsURL, identifier, appPassword)
}
func (f *fakeBlueskyConnector) SyncFollows(ctx context.Context, src social.SourceConfig) ([]social.NormalizedAccount, error) {
	return f.syncFollowsFn(ctx, src)
}
func (f *fakeBlueskyConnector) PollTimeline(ctx context.Context, src social.SourceConfig, cursor string, since *time.Time) (social.TimelinePage, error) {
	return f.pollTimelineFn(ctx, src, cursor, since)
}
func (f *fakeBlueskyConnector) SearchBacklinks(ctx context.Context, src social.SourceConfig, canonicalURL string, limit int) (social.BacklinkResult, error) {
	f.backlinkCalls++
	return f.backlinksFn(ctx, src, canonicalURL, limit)
}

func TestSavedSocialTargetPreferenceAndNonDestructiveDelete(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewSavedService(d, http.DefaultClient, nil, service.NewStreamService(d), false)

	var socialFeedID int64
	if err := d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'social'`).Scan(&socialFeedID); err != nil {
		t.Fatalf("load social feed: %v", err)
	}
	rssFeedID := seedFeed(t, d, "Tech RSS")

	sharedURL := "https://example.com/shared-story"
	socialID := insertID(t, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, extraction_status, published_at)
		VALUES (?, ?, ?, ?, 'Social Copy', 'ok', ?) RETURNING id`,
		socialFeedID, sharedURL, sharedURL, sharedURL, db.Now())
	rssID := insertID(t, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, extraction_status, published_at)
		VALUES (?, 'rss-g1', ?, ?, 'RSS Copy', 'ok', ?) RETURNING id`,
		rssFeedID, sharedURL, sharedURL, db.Now())

	// RSS must win over social even though socialID < rssID.
	res, err := svc.SaveURL(ctx, service.SaveURLInput{URL: sharedURL, Wait: boolPtr(false)})
	if err != nil {
		t.Fatalf("SaveURL shared: %v", err)
	}
	if res.Article.ID != rssID {
		t.Fatalf("SaveURL picked article %d (social=%d), want rss=%d", res.Article.ID, socialID, rssID)
	}

	// Saving a social-only article keeps it in edition://social-links and DeleteSaved preserves the row.
	socialOnlyURL := "https://example.com/social-only"
	socialOnlyID := insertID(t, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, extraction_status, published_at)
		VALUES (?, ?, ?, ?, 'Social Only', 'ok', ?) RETURNING id`,
		socialFeedID, socialOnlyURL, socialOnlyURL, socialOnlyURL, db.Now())

	savedSocial, err := svc.SaveURL(ctx, service.SaveURLInput{URL: socialOnlyURL, Note: "keep link", Wait: boolPtr(false)})
	if err != nil {
		t.Fatalf("SaveURL social-only: %v", err)
	}
	if savedSocial.Article.ID != socialOnlyID || savedSocial.Article.FeedKind != "social" {
		t.Fatalf("saved social article = %+v, want id=%d kind=social", savedSocial.Article, socialOnlyID)
	}
	if err := svc.DeleteSaved(ctx, socialOnlyID); err != nil {
		t.Fatalf("DeleteSaved social-only: %v", err)
	}
	var feedID int64
	var isSaved bool
	if err := d.QueryRow(ctx, `SELECT feed_id, is_saved FROM articles WHERE id = ?`, socialOnlyID).Scan(&feedID, &isSaved); err != nil {
		t.Fatalf("social article was deleted by DeleteSaved: %v", err)
	}
	if feedID != socialFeedID || isSaved {
		t.Errorf("after DeleteSaved: feedID=%d isSaved=%v, want %d false", feedID, isSaved, socialFeedID)
	}
}

func TestClassifyVoice(t *testing.T) {
	title := "New SQLite Release Improves Concurrent Writes"
	snippet := "The SQLite team published version 3.50 with faster WAL checkpoints and reduced lock contention."

	cases := []struct {
		name string
		text string
		want bool
	}{
		{"short bare link", "https://example.com/sqlite", false},
		{"short commentary under 24 runes", "Worth reading! https://example.com/sqlite", false},
		{"pure emoji over 24 runes", "🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥🔥", false},
		{"trailing via and hashtag stripped", "Great read! https://example.com/x via @alice.bsky.social #sqlite #db", false},
		{"headline echo", "New SQLite Release Improves Concurrent Writes https://example.com/x #news", false},
		{"snippet echo", "Published version 3.50 with faster WAL checkpoints and reduced lock contention", false},
		{"substantive commentary", "We tested this WAL checkpoint fix in production and saw tail write latency drop by half.", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := service.ClassifyVoice(tc.text, title, snippet); got != tc.want {
				t.Errorf("ClassifyVoice(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestSocialConnectUpdateDisconnectMuteAndNoSecretLeak(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	queue := &socialEnqueuer{}
	const secretPass = "app-pw-never-leak-xyz"

	conn := &fakeBlueskyConnector{
		caps: social.Capabilities{HasTimeline: true, HasFollows: true, HasBacklinks: true},
		resolveFn: func(_ context.Context, handle string) (string, string, string, error) {
			if handle == "bad.handle" {
				return "", "", "", errors.New("not found")
			}
			return "did:plc:me1", "https://pds.example", "me.bsky.social", nil
		},
		createSessFn: func(_ context.Context, pdsURL, identifier, appPassword string) (*social.BlueskyCredentials, error) {
			if appPassword != secretPass {
				return nil, fmt.Errorf("atproto HTTP 401 (AuthenticationRequired): bad password %s", appPassword)
			}
			return &social.BlueskyCredentials{
				Handle:      "me.bsky.social",
				DID:         "did:plc:me1",
				PDSURL:      pdsURL,
				AppPassword: appPassword,
				AccessJWT:   "access-secret",
				RefreshJWT:  "refresh-secret",
			}, nil
		},
	}

	svc := service.NewSocialService(d, map[string]social.SocialConnector{"bluesky": conn}, queue, false)

	// Validation & error redaction.
	if _, err := svc.ConnectBluesky(ctx, service.ConnectBlueskyInput{Handle: "", AppPassword: secretPass}); !errors.Is(err, service.ErrInvalidInput) {
		t.Errorf("empty handle err = %v, want ErrInvalidInput", err)
	}
	if _, err := svc.ConnectBluesky(ctx, service.ConnectBlueskyInput{Handle: "me.bsky.social", AppPassword: secretPass, VoiceScope: "invalid"}); !errors.Is(err, service.ErrInvalidInput) {
		t.Errorf("invalid voice_scope err = %v, want ErrInvalidInput", err)
	}
	if _, err := svc.ConnectBluesky(ctx, service.ConnectBlueskyInput{Handle: "bad.handle", AppPassword: secretPass}); !errors.Is(err, service.ErrInvalidInput) {
		t.Errorf("bad handle err = %v, want ErrInvalidInput", err)
	}
	_, badPwErr := svc.ConnectBluesky(ctx, service.ConnectBlueskyInput{Handle: "me.bsky.social", AppPassword: "wrong-secret-pw"})
	if !errors.Is(badPwErr, service.ErrInvalidInput) || strings.Contains(badPwErr.Error(), "wrong-secret-pw") {
		t.Fatalf("bad password err = %v, want ErrInvalidInput without leaking password", badPwErr)
	}

	// Successful connect with defaults.
	src, err := svc.ConnectBluesky(ctx, service.ConnectBlueskyInput{
		Handle:      "@Me.Bsky.Social",
		AppPassword: secretPass,
	})
	if err != nil {
		t.Fatalf("ConnectBluesky: %v", err)
	}
	if src.Platform != "bluesky" || src.AccountID != "did:plc:me1" || src.Handle != "me.bsky.social" ||
		src.Config.VoiceScope != "follows_and_network" || !src.Config.IncludeReposts || src.Config.IncludeReplies || !src.Config.ShowInlineDesktop {
		t.Fatalf("unexpected source: %+v", src)
	}
	jobsQueued := queue.snapshot()
	if len(jobsQueued) != 2 || jobsQueued[0].kind != service.JobKindSocialFollowsSync || jobsQueued[1].kind != service.JobKindSocialTimelinePoll || jobsQueued[0].dedupeKey != "" {
		t.Fatalf("unexpected enqueued jobs on connect: %+v", jobsQueued)
	}

	// Credentials must be encrypted at rest (secret string absent from raw BLOB).
	var enc []byte
	if err := d.QueryRow(ctx, `SELECT credentials_enc FROM social_sources WHERE id = ?`, src.ID).Scan(&enc); err != nil {
		t.Fatalf("read credentials_enc: %v", err)
	}
	if len(enc) == 0 || strings.Contains(string(enc), secretPass) || strings.Contains(string(enc), "refresh-secret") {
		t.Fatalf("credentials_enc not properly encrypted")
	}

	// ListSources returns sources and muted accounts without leaking credentials.
	sources, muted, err := svc.ListSources(ctx)
	if err != nil {
		t.Fatalf("ListSources: %v", err)
	}
	if len(sources) != 1 || len(muted) != 0 {
		t.Fatalf("ListSources = (%d sources, %d muted), want (1, 0)", len(sources), len(muted))
	}
	rawJSON, _ := json.Marshal(sources)
	if strings.Contains(string(rawJSON), secretPass) || strings.Contains(string(rawJSON), "refresh-secret") {
		t.Fatalf("ListSources JSON leaked credentials: %s", rawJSON)
	}

	// Seed a followed account + social article to test UpdateSource, SetAccountMuted, and DisconnectSource.
	acctID := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('bluesky', 'did:plc:f1', 'f1.bsky.social', 1) RETURNING id`)
	execSeed(t, d, `INSERT INTO social_follows (source_id, account_id, synced_at) VALUES (?, ?, ?)`, src.ID, acctID, db.Now())
	var socialFeedID int64
	_ = d.QueryRow(ctx, `SELECT id FROM feeds WHERE kind = 'social'`).Scan(&socialFeedID)
	artID := insertID(t, d, `INSERT INTO articles (feed_id, guid, url, title, published_at) VALUES (?, 'g1', 'https://example.com/keep', 'Keep Me', ?) RETURNING id`, socialFeedID, db.Now())

	// Disable source -> clears is_followed.
	falseVal := false
	scopeOnly := "follows_only"
	updated, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{Enabled: &falseVal, VoiceScope: &scopeOnly})
	if err != nil {
		t.Fatalf("UpdateSource: %v", err)
	}
	if updated.Enabled || updated.Config.VoiceScope != "follows_only" {
		t.Fatalf("updated source = %+v", updated)
	}
	var isFollowed bool
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE id = ?`, acctID).Scan(&isFollowed)
	if isFollowed {
		t.Error("is_followed remained true after disabling source")
	}

	// Re-enable source -> restores is_followed.
	trueVal := true
	if _, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{Enabled: &trueVal}); err != nil {
		t.Fatalf("UpdateSource re-enable: %v", err)
	}
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE id = ?`, acctID).Scan(&isFollowed)
	if !isFollowed {
		t.Error("is_followed remained false after re-enabling source")
	}

	// TriggerSync enqueues sync jobs.
	if err := svc.TriggerSync(ctx, src.ID); err != nil {
		t.Fatalf("TriggerSync: %v", err)
	}
	if len(queue.snapshot()) != 4 {
		t.Errorf("jobs after TriggerSync = %d, want 4", len(queue.snapshot()))
	}

	// Mute account.
	mutedAcct, err := svc.SetAccountMuted(ctx, acctID, true)
	if err != nil || !mutedAcct.Muted {
		t.Fatalf("SetAccountMuted = (%+v, %v), want muted=true", mutedAcct, err)
	}
	_, mutedList, err := svc.ListSources(ctx)
	if err != nil || len(mutedList) != 1 || mutedList[0].ID != acctID {
		t.Fatalf("mutedList = %+v, err=%v", mutedList, err)
	}

	// DisconnectSource clears follows, leaves articles intact.
	if err := svc.DisconnectSource(ctx, src.ID); err != nil {
		t.Fatalf("DisconnectSource: %v", err)
	}
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE id = ?`, acctID).Scan(&isFollowed)
	if isFollowed {
		t.Error("is_followed remained true after DisconnectSource")
	}
	var artCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE id = ?`, artID).Scan(&artCount)
	if artCount != 1 {
		t.Error("DisconnectSource deleted social article, want preserved")
	}
}

func TestSocialIngestDeduplicationPromotionSSRFAndLinklessEmbed(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	queue := &socialEnqueuer{}
	svc := service.NewSocialService(d, nil, queue, true)

	// >100 external posts rejected.
	tooMany := make([]model.SocialIngestPost, 101)
	if _, err := svc.IngestExternalPosts(ctx, tooMany); !errors.Is(err, service.ErrInvalidInput) {
		t.Fatalf("101 posts err = %v, want ErrInvalidInput", err)
	}

	// Seed an existing RSS article & a muted author.
	rssFeedID := seedFeed(t, d, "Existing RSS")
	existingURL := "https://publisher.example/story?utm_source=bsky"
	canonicalExisting := "https://publisher.example/story"
	rssArticleID := insertID(t, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at)
		VALUES (?, 'rss-story', ?, ?, 'Existing RSS Story', 'Full RSS report on databases.', ?) RETURNING id`,
		rssFeedID, canonicalExisting, canonicalExisting, db.Now())

	mutedAcctID := insertID(t, d, `
		INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted)
		VALUES ('bluesky', 'did:plc:muted', 'muted.example', 1, 1) RETURNING id`)
	_ = mutedAcctID

	now := time.Now().UTC()
	res, err := svc.IngestExternalPosts(ctx, []model.SocialIngestPost{
		{
			Platform: "bluesky",
			RemoteID: "at://did:plc:alice/app.bsky.feed.post/1",
			PostURL:  "https://bsky.app/profile/alice.example/post/1",
			Author: model.SocialIngestAuthor{
				RemoteID: "did:plc:alice", Handle: "@Alice.Example", DisplayName: "Alice", IsFollowed: true,
			},
			Text:       "Fascinating engineering breakdown in this existing RSS story and also a brand new link!",
			RepostedBy: []string{"Bob.Example", "bob.example"},
			OutboundURLs: []model.SocialIngestLink{
				{URL: existingURL},
				{URL: "https://newsite.example/article/?utm_medium=social", Title: "Card Title", Description: "Card Desc", ImageURL: "https://cdn.example/card.jpg"},
				{URL: "http://127.0.0.1:8080/internal"},
				{URL: "http://localhost/admin"},
				{URL: "https://10.0.0.5/secret"},
				{URL: "https://svc.internal/metrics"},
			},
			PostedAt: now.Add(-10 * time.Minute),
		},
		{
			Platform: "bluesky",
			RemoteID: "at://did:plc:muted/app.bsky.feed.post/2",
			PostURL:  "https://bsky.app/profile/muted.example/post/2",
			Author:   model.SocialIngestAuthor{RemoteID: "did:plc:muted", Handle: "muted.example"},
			Text:     "Muted author sharing a new link that must not promote.",
			OutboundURLs: []model.SocialIngestLink{
				{URL: "https://should-not-promote.example/post"},
			},
			PostedAt: now.Add(-9 * time.Minute),
		},
		{
			Platform: "bluesky",
			RemoteID: "at://did:plc:alice/app.bsky.feed.post/linkless-long",
			PostURL:  "https://bsky.app/profile/alice.example/post/linkless-long",
			Author:   model.SocialIngestAuthor{RemoteID: "did:plc:alice", Handle: "alice.example", IsFollowed: true},
			Text:     "This is a substantive linkless observation about database replication internals that exceeds fifty runes.",
			PostedAt: now.Add(-8 * time.Minute),
		},
		{
			Platform: "bluesky",
			RemoteID: "at://did:plc:alice/app.bsky.feed.post/linkless-short",
			PostURL:  "https://bsky.app/profile/alice.example/post/linkless-short",
			Author:   model.SocialIngestAuthor{RemoteID: "did:plc:alice", Handle: "alice.example", IsFollowed: true},
			Text:     "Too short https://ignored.example/x",
			PostedAt: now.Add(-7 * time.Minute),
		},
		{
			Platform:          "bluesky",
			RemoteID:          "at://did:plc:alice/app.bsky.feed.post/reply-unfollowed",
			PostURL:           "https://bsky.app/profile/alice.example/post/reply-unfollowed",
			Author:            model.SocialIngestAuthor{RemoteID: "did:plc:alice", Handle: "alice.example", IsFollowed: true},
			Text:              "This reply is over fifty runes long but replies to an unfollowed root post.",
			IsReply:           true,
			ReplyRootRemoteID: "at://did:plc:stranger/app.bsky.feed.post/root",
			PostedAt:          now.Add(-6 * time.Minute),
		},
		{
			Platform:          "bluesky",
			RemoteID:          "at://did:plc:alice/app.bsky.feed.post/reply-self",
			PostURL:           "https://bsky.app/profile/alice.example/post/reply-self",
			Author:            model.SocialIngestAuthor{RemoteID: "did:plc:alice", Handle: "alice.example", IsFollowed: true},
			Text:              "Self-thread continuation over fifty runes that must be embedded for Phase 2 matching.",
			IsReply:           true,
			ReplyRootRemoteID: "at://did:plc:alice/app.bsky.feed.post/linkless-long",
			PostedAt:          now.Add(-5 * time.Minute),
		},
	})
	if err != nil {
		t.Fatalf("IngestExternalPosts: %v", err)
	}
	if res.Ingested != 6 || res.ArticlesCreated != 1 || res.AttachmentsCreated != 2 {
		t.Fatalf("IngestResult = %+v, want {Ingested:6 ArticlesCreated:1 AttachmentsCreated:2}", res)
	}

	// Verify RSS article was attached without creating duplicate article, and private/muted URLs were not created.
	var totalArticles int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM articles`).Scan(&totalArticles)
	if totalArticles != 2 {
		t.Errorf("total articles = %d, want 2 (1 RSS + 1 promoted social link)", totalArticles)
	}
	var attachCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM social_post_attachments WHERE article_id = ?`, rssArticleID).Scan(&attachCount)
	if attachCount != 1 {
		t.Errorf("RSS article attachments = %d, want 1", attachCount)
	}

	// Verify promoted social article metadata.
	var promotedTitle, metaRaw, feedKind string
	if err := d.QueryRow(ctx, `
		SELECT a.title, a.source_meta, f.kind FROM articles a JOIN feeds f ON f.id = a.feed_id
		WHERE a.canonical_url = 'https://newsite.example/article'`).Scan(&promotedTitle, &metaRaw, &feedKind); err != nil {
		t.Fatalf("load promoted social article: %v", err)
	}
	if feedKind != "social" || promotedTitle != "Card Title" {
		t.Errorf("promoted feedKind/title = %q/%q, want social/Card Title", feedKind, promotedTitle)
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(metaRaw), &meta)
	if meta["domain"] != "newsite.example" || meta["title_source"] != "card" || meta["image_url"] != "https://cdn.example/card.jpg" {
		t.Errorf("promoted source_meta = %+v", meta)
	}

	// Verify jobs: 1 hydrate + 2 social_embed_post (linkless-long and reply-self).
	var hydrateJobs, embedPostJobs int
	for _, j := range queue.snapshot() {
		if j.kind == jobs.KindHydrate {
			hydrateJobs++
		}
		if j.kind == service.JobKindSocialEmbedPost {
			embedPostJobs++
		}
	}
	if hydrateJobs != 1 || embedPostJobs != 2 {
		t.Errorf("enqueued hydrate=%d embedPost=%d, want 1 and 2; jobs=%+v", hydrateJobs, embedPostJobs, queue.snapshot())
	}

	// Verify reposted_by_json deduplicated and lowercased, and merges on re-ingest.
	if _, err := svc.IngestExternalPosts(ctx, []model.SocialIngestPost{
		{
			Platform:   "bluesky",
			RemoteID:   "at://did:plc:alice/app.bsky.feed.post/1",
			PostURL:    "https://bsky.app/profile/alice.example/post/1",
			Author:     model.SocialIngestAuthor{RemoteID: "did:plc:alice", Handle: "alice.example"},
			Text:       "Fascinating engineering breakdown in this existing RSS story and also a brand new link!",
			RepostedBy: []string{"carol.example", "BOB.EXAMPLE"},
			PostedAt:   now.Add(-10 * time.Minute),
		},
	}); err != nil {
		t.Fatalf("re-ingest post: %v", err)
	}
	var repostedByRaw string
	_ = d.QueryRow(ctx, `SELECT reposted_by_json FROM social_posts WHERE remote_id = 'at://did:plc:alice/app.bsky.feed.post/1'`).Scan(&repostedByRaw)
	if repostedByRaw != `["bob.example","carol.example"]` {
		t.Errorf("reposted_by_json = %s, want [\"bob.example\",\"carol.example\"]", repostedByRaw)
	}
}

func TestSocialSyncPollAndBacklinkWithRealBlueskyConnector(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	queue := &socialEnqueuer{}
	now := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xrpc/com.atproto.identity.resolveHandle":
			_ = json.NewEncoder(w).Encode(map[string]string{"did": "did:plc:me"})
		case "/did:plc:me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "did:plc:me",
				"alsoKnownAs": []string{"at://me.bsky.social"},
				"service": []map[string]any{{
					"id": "#atproto_pds", "type": "AtprotoPersonalDataServer", "serviceEndpoint": srvURL,
				}},
			})
		case "/xrpc/com.atproto.server.createSession":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"did": "did:plc:me", "handle": "me.bsky.social", "accessJwt": "tok-1", "refreshJwt": "ref-1",
			})
		case "/xrpc/app.bsky.graph.getFollows":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"follows": []map[string]any{
					{"did": "did:plc:f1", "handle": "f1.bsky.social", "displayName": "Follower One"},
				},
			})
		case "/xrpc/app.bsky.feed.getTimeline":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"feed": []map[string]any{
					{
						"post": map[string]any{
							"uri": "at://did:plc:f1/app.bsky.feed.post/p1", "indexedAt": "2026-12-07T01:50:00Z",
							"author": map[string]any{"did": "did:plc:f1", "handle": "f1.bsky.social"},
							"record": map[string]any{"text": "Interesting article worth discussing here.", "createdAt": "2026-12-07T01:50:00Z"},
							"embed": map[string]any{
								"$type":    "app.bsky.embed.external#view",
								"external": map[string]any{"uri": "https://news.example/piece", "title": "News Piece"},
							},
						},
					},
					{
						// Reply to unfollowed root -> filtered out when IncludeReplies=false
						"post": map[string]any{
							"uri": "at://did:plc:f1/app.bsky.feed.post/p2", "indexedAt": "2026-12-07T01:51:00Z",
							"author": map[string]any{"did": "did:plc:f1", "handle": "f1.bsky.social"},
							"record": map[string]any{
								"text": "Reply to stranger", "createdAt": "2026-12-07T01:51:00Z",
								"reply": map[string]any{"root": map[string]any{"uri": "at://did:plc:stranger/app.bsky.feed.post/r0"}},
							},
						},
					},
					{
						// Self-thread reply -> kept even when IncludeReplies=false
						"post": map[string]any{
							"uri": "at://did:plc:f1/app.bsky.feed.post/p3", "indexedAt": "2026-12-07T01:52:00Z",
							"author": map[string]any{"did": "did:plc:f1", "handle": "f1.bsky.social"},
							"record": map[string]any{
								"text": "Self thread note with enough detail to be substantive.", "createdAt": "2026-12-07T01:52:00Z",
								"reply": map[string]any{"root": map[string]any{"uri": "at://did:plc:f1/app.bsky.feed.post/p1"}},
							},
						},
					},
				},
			})
		case "/xrpc/app.bsky.feed.searchPosts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hitsTotal": 12,
				"posts": []map[string]any{{
					"uri": "at://did:plc:net1/app.bsky.feed.post/n1", "indexedAt": "2026-12-07T01:40:00Z",
					"likeCount": 10, "quoteCount": 2,
					"author": map[string]any{"did": "did:plc:net1", "handle": "net1.bsky.social", "displayName": "Net One"},
					"record": map[string]any{"text": "Backlink commentary that uses no outbound embed in search result.", "createdAt": "2026-12-07T01:40:00Z"},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	bsky := social.NewBlueskyConnector(social.BlueskyOptions{
		HTTPClient:      srv.Client(),
		IdentityURL:     srv.URL,
		PLCDirectoryURL: srv.URL,
		DefaultPDSURL:   srv.URL,
	})
	svc := service.NewSocialService(d, map[string]social.SocialConnector{"bluesky": bsky}, queue, false).
		WithClock(func() time.Time { return now })

	src, err := svc.ConnectBluesky(ctx, service.ConnectBlueskyInput{Handle: "me.bsky.social", AppPassword: "pw"})
	if err != nil {
		t.Fatalf("ConnectBluesky: %v", err)
	}
	if err := svc.RunSyncFollows(ctx, src.ID); err != nil {
		t.Fatalf("RunSyncFollows: %v", err)
	}
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("RunPollTimeline: %v", err)
	}
	// p1 and p3 kept; p2 (reply to stranger) filtered out.
	var postCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM social_posts`).Scan(&postCount)
	if postCount != 2 {
		t.Errorf("social_posts count = %d, want 2 (self-thread kept, stranger reply skipped)", postCount)
	}

	// RunBacklinkFetch attaches variant/linkless backlink post to the article matching canonical URL.
	if err := svc.RunBacklinkFetch(ctx, "https://news.example/piece?utm_source=x"); err != nil {
		t.Fatalf("RunBacklinkFetch: %v", err)
	}
	var artID int64
	_ = d.QueryRow(ctx, `SELECT id FROM articles WHERE canonical_url = 'https://news.example/piece'`).Scan(&artID)
	voices, err := svc.GetVoices(ctx, "article", artID, false)
	if err != nil {
		t.Fatalf("GetVoices: %v", err)
	}
	if voices.TotalVoices != 12 || voices.FollowedCount != 1 || len(voices.InlineVoices) != 2 {
		t.Fatalf("voices = %+v, want TotalVoices=12 FollowedCount=1 InlineVoices=2", voices)
	}
	if !voices.InlineVoices[0].IsFollowed || voices.InlineVoices[1].IsFollowed {
		t.Errorf("voice ordering = %+v, want followed first then network", voices.InlineVoices)
	}
}

func TestSocialVoicesRankingFollowsOnlyAndBatchStreamLoading(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()

	var backlinkCalls int
	conn := &fakeBlueskyConnector{
		caps: social.Capabilities{HasTimeline: true, HasFollows: true, HasBacklinks: true},
		resolveFn: func(_ context.Context, handle string) (string, string, string, error) {
			return "did:plc:me", "https://pds.example", "me.bsky.social", nil
		},
		createSessFn: func(_ context.Context, pdsURL, id, pw string) (*social.BlueskyCredentials, error) {
			return &social.BlueskyCredentials{Handle: "me.bsky.social", DID: "did:plc:me", PDSURL: pdsURL}, nil
		},
		backlinksFn: func(_ context.Context, _ social.SourceConfig, _ string, _ int) (social.BacklinkResult, error) {
			backlinkCalls++
			return social.BacklinkResult{HitsTotal: 20}, nil
		},
	}
	svc := service.NewSocialService(d, map[string]social.SocialConnector{"bluesky": conn}, nil, false)
	src, err := svc.ConnectBluesky(ctx, service.ConnectBlueskyInput{Handle: "me.bsky.social", AppPassword: "pw"})
	if err != nil {
		t.Fatalf("ConnectBluesky: %v", err)
	}

	rssFeed := seedFeed(t, d, "News Feed")
	now := time.Now().UTC()
	artA := insertID(t, d, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, published_at) VALUES (?, 'a1', 'https://ex.com/a1', 'https://ex.com/a1', 'Cluster Story A', ?) RETURNING id`, rssFeed, db.FormatTime(now))
	artStandalone := insertID(t, d, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, published_at) VALUES (?, 'a2', 'https://ex.com/a2', 'https://ex.com/a2', 'Standalone Story', ?) RETURNING id`, rssFeed, db.FormatTime(now))
	clusterID := seedCluster(t, d, "Cluster Story", now, artA)

	// Seed 5 followed authors (4 substantive + 1 bare link drop) and 2 network authors (1 high engagement + 1 low engagement).
	for i := 1; i <= 5; i++ {
		aid := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('bluesky', ?, ?, 1) RETURNING id`,
			fmt.Sprintf("did:f%d", i), fmt.Sprintf("f%d.example", i))
		text := fmt.Sprintf("Substantive commentary number %d with plenty of detail.", i)
		sub := 1
		if i == 5 {
			text = "https://ex.com/a1"
			sub = 0
		}
		pid := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, like_count, posted_at) VALUES ('bluesky', ?, ?, ?, ?, ?, ?) RETURNING id`,
			fmt.Sprintf("pf%d", i), aid, fmt.Sprintf("https://bsky.app/profile/f%d.example/post/1", i), text, 10-i, db.FormatTime(now.Add(-time.Duration(i)*time.Minute)))
		execSeed(t, d, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, is_substantive) VALUES (?, ?, 'https://ex.com/a1', 'link', ?)`, pid, artA, sub)
	}
	netHigh := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('bluesky', 'did:nh', 'nethigh.example', 0) RETURNING id`)
	pnh := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, like_count, posted_at) VALUES ('bluesky', 'pnh', ?, 'https://bsky.app/profile/nh/post/1', 'Viral network commentary with substantive insight on the story.', 50, ?) RETURNING id`, netHigh, db.FormatTime(now))
	execSeed(t, d, `INSERT INTO social_post_attachments (social_post_id, cluster_id, canonical_url, match_kind, is_substantive) VALUES (?, ?, 'https://ex.com/a1', 'link', 1)`, pnh, clusterID)

	netLow := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('bluesky', 'did:nl', 'netlow.example', 0) RETURNING id`)
	pnl := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, like_count, posted_at) VALUES ('bluesky', 'pnl', ?, 'https://bsky.app/profile/nl/post/1', 'Zero-signal network post with only one like and no quotes.', 1, ?) RETURNING id`, netLow, db.FormatTime(now))
	execSeed(t, d, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, is_substantive) VALUES (?, ?, 'https://ex.com/a1', 'link', 1)`, pnl, artA)

	// GetVoices returns ALL ranked inline voices (uncapped: 4 followed + 1 high-engagement network = 5).
	fullVoices, err := svc.GetVoices(ctx, "cluster", clusterID, false)
	if err != nil {
		t.Fatalf("GetVoices cluster: %v", err)
	}
	if len(fullVoices.InlineVoices) != 5 {
		t.Errorf("GetVoices InlineVoices = %d, want 5 (uncapped)", len(fullVoices.InlineVoices))
	}
	if len(fullVoices.AlsoVoices) != 2 {
		t.Errorf("GetVoices AlsoVoices = %d, want 2 (bare link drop + low-signal network)", len(fullVoices.AlsoVoices))
	}

	// LoadVoicesForStreamItems caps InlineVoices at 3 and demotes remaining inline voices into AlsoVoices (cap 6).
	items := []model.StreamItem{
		{Kind: "cluster", ID: clusterID, Articles: []model.Article{{ID: artA}}},
		{Kind: "article", ID: artStandalone},
	}
	if err := svc.LoadVoicesForStreamItems(ctx, items); err != nil {
		t.Fatalf("LoadVoicesForStreamItems: %v", err)
	}
	if items[0].Voices == nil || len(items[0].Voices.InlineVoices) != 3 || len(items[0].Voices.AlsoVoices) != 4 {
		t.Fatalf("cluster card voices = %+v, want 3 inline and 4 also", items[0].Voices)
	}
	if items[1].Voices != nil {
		t.Errorf("standalone with 0 voices = %+v, want nil", items[1].Voices)
	}

	// Switching to follows_only skips SearchBacklinks and excludes Tier 2 network voices.
	scopeOnly := "follows_only"
	if _, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{VoiceScope: &scopeOnly}); err != nil {
		t.Fatalf("UpdateSource follows_only: %v", err)
	}
	backlinkCalls = 0
	onlyVoices, err := svc.GetVoices(ctx, "cluster", clusterID, true)
	if err != nil {
		t.Fatalf("GetVoices follows_only: %v", err)
	}
	if backlinkCalls != 0 {
		t.Errorf("follows_only called SearchBacklinks %d times, want 0", backlinkCalls)
	}
	if len(onlyVoices.InlineVoices) != 4 || onlyVoices.TotalVoices != 5 {
		t.Errorf("follows_only voices = %d inline, %d total; want 4 inline, 5 total", len(onlyVoices.InlineVoices), onlyVoices.TotalVoices)
	}
}

func TestJSONFeedConnectPollFollowsLifecycleAndRedaction(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	queue := &socialEnqueuer{}
	now := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	const secretTok = "svc-secret-feed-tok-777"
	const querySecret = "svc-query-secret-888"

	var pollRequests int
	var gotConditional bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/feeds/"+secretTok+"/invalid.json"):
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/feeds/"+secretTok+"/all.json"):
			pollRequests++
			if r.Header.Get("If-None-Match") == `"jf-etag-1"` {
				gotConditional = true
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"jf-etag-1"`)
			w.Header().Set("Last-Modified", "Wed, 09 Dec 2026 04:55:00 GMT")
			_, _ = fmt.Fprintf(w, `{
				"version": "https://jsonfeed.org/version/1.1",
				"title": "Feedback Combined",
				"items": [
					{
						"id": "urn:feedback:x:101",
						"url": "https://x.com/alice/status/101",
						"external_url": "https://story.example/x-link",
						"content_text": "Substantive X commentary explaining the architecture behind this release.",
						"date_published": %q,
						"authors": [{"name": "Alice (@alice)", "url": "https://x.com/alice"}],
						"_feedback": {
							"platform": "x",
							"remote_id": "101",
							"conversation_id": "101",
							"author_handle": "alice",
							"author_name": "Alice",
							"outbound_urls": [{"resolved_url": "https://story.example/x-link", "title": "X Link Story"}],
							"metrics": {"likes": 12}
						}
					},
					{
						"id": "urn:feedback:x:102",
						"url": "https://x.com/alice/status/102",
						"content_text": "Self thread continuation over fifty runes that should be embedded when aiReady is true.",
						"date_published": %q,
						"tags": ["x", "reply"],
						"_feedback": {
							"platform": "x",
							"remote_id": "102",
							"conversation_id": "101",
							"author_handle": "alice",
							"author_name": "Alice"
						}
					},
					{
						"id": "urn:feedback:x:103",
						"url": "https://x.com/stranger/status/103",
						"content_text": "Reposted link that should be filtered when include_reposts is false.",
						"date_published": %q,
						"tags": ["x", "repost"],
						"_feedback": {
							"platform": "x",
							"remote_id": "103",
							"author_handle": "stranger",
							"author_name": "Stranger",
							"reposted_by_handle": "alice",
							"outbound_urls": [{"resolved_url": "https://story.example/reposted-link", "title": "Reposted Link"}]
						}
					},
					{
						"id": "urn:feedback:threads:201",
						"url": "https://www.threads.net/@bob/post/201",
						"content_text": "Reply to unfollowed root on Threads that should drop when include_replies is false.",
						"date_published": %q,
						"tags": ["threads", "reply"],
						"_feedback": {
							"platform": "threads",
							"remote_id": "201",
							"conversation_id": "9999",
							"author_handle": "bob",
							"author_name": "Bob",
							"outbound_urls": [{"resolved_url": "https://story.example/reply-link", "title": "Reply Link"}]
						}
					}
				]
			}`,
				now.Add(-10*time.Minute).Format(time.RFC3339),
				now.Add(-9*time.Minute).Format(time.RFC3339),
				now.Add(-8*time.Minute).Format(time.RFC3339),
				now.Add(-7*time.Minute).Format(time.RFC3339),
			)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	jfConn := social.NewJSONFeedConnector(social.JSONFeedOptions{HTTPClient: srv.Client()})
	svc := service.NewSocialService(d, map[string]social.SocialConnector{"jsonfeed": jfConn}, queue, true).
		WithClock(func() time.Time { return now })

	// Validation errors reject non-http, invalid voice_scope, and unreachable/404 feeds without leaking token.
	if _, err := svc.ConnectJSONFeed(ctx, service.ConnectJSONFeedInput{FeedURL: "ftp://example.com/feed.json"}); !errors.Is(err, service.ErrInvalidInput) {
		t.Errorf("non-http FeedURL err = %v, want ErrInvalidInput", err)
	}
	if _, err := svc.ConnectJSONFeed(ctx, service.ConnectJSONFeedInput{FeedURL: srv.URL + "/feeds/" + secretTok + "/all.json", VoiceScope: "bad"}); !errors.Is(err, service.ErrInvalidInput) {
		t.Errorf("invalid VoiceScope err = %v, want ErrInvalidInput", err)
	}
	badURL := srv.URL + "/feeds/" + secretTok + "/invalid.json?token=" + querySecret
	_, err := svc.ConnectJSONFeed(ctx, service.ConnectJSONFeedInput{FeedURL: badURL})
	if !errors.Is(err, service.ErrInvalidInput) {
		t.Fatalf("404 feed err = %v, want ErrInvalidInput", err)
	}
	if strings.Contains(err.Error(), secretTok) || strings.Contains(err.Error(), querySecret) {
		t.Fatalf("ConnectJSONFeed error leaked secret token: %v", err)
	}

	// Successful connect defaults treat_as_followed=true, redacts service_url, hashes account_id, enqueues only timeline poll.
	feedURL := srv.URL + "/feeds/" + secretTok + "/all.json?token=" + querySecret
	falseVal := false
	src, err := svc.ConnectJSONFeed(ctx, service.ConnectJSONFeedInput{
		FeedURL:        feedURL,
		IncludeReposts: &falseVal,
		IncludeReplies: &falseVal,
	})
	if err != nil {
		t.Fatalf("ConnectJSONFeed failed: %v", err)
	}
	sum := sha256.Sum256([]byte(feedURL))
	wantAcctID := hex.EncodeToString(sum[:])
	if src.Platform != "jsonfeed" || src.AuthMode != "feed_url" || src.AccountID != wantAcctID || src.Handle != "Feedback Combined" {
		t.Fatalf("connected source = %+v, want platform=jsonfeed auth_mode=feed_url account_id=%s handle='Feedback Combined'", src, wantAcctID)
	}
	if strings.Contains(src.ServiceURL, secretTok) || strings.Contains(src.ServiceURL, querySecret) {
		t.Fatalf("ServiceURL leaked secret token: %q", src.ServiceURL)
	}
	if src.ServiceURL != srv.URL+"/feeds/***/all.json" {
		t.Errorf("ServiceURL = %q, want %s/feeds/***/all.json", src.ServiceURL, srv.URL)
	}
	queued := queue.snapshot()
	if len(queued) != 1 || queued[0].kind != service.JobKindSocialTimelinePoll {
		t.Fatalf("jobs queued on ConnectJSONFeed = %+v, want 1 social_timeline_poll (no follows sync)", queued)
	}

	// ListSources JSON never leaks secret token.
	sources, _, err := svc.ListSources(ctx)
	if err != nil || len(sources) != 1 {
		t.Fatalf("ListSources = (%+v, %v)", sources, err)
	}
	sourcesJSON, _ := json.Marshal(sources)
	if strings.Contains(string(sourcesJSON), secretTok) || strings.Contains(string(sourcesJSON), querySecret) {
		t.Fatalf("ListSources JSON leaked secret token: %s", sourcesJSON)
	}

	// RunSyncFollows is a clean no-op.
	if err := svc.RunSyncFollows(ctx, src.ID); err != nil {
		t.Fatalf("RunSyncFollows no-op failed: %v", err)
	}

	// RunPollTimeline ingests x:101 and self-thread x:102, drops repost x:103 and unfollowed reply threads:201.
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("RunPollTimeline 1 failed: %v", err)
	}
	var postCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM social_posts`).Scan(&postCount)
	if postCount != 2 {
		t.Fatalf("social_posts count = %d, want 2 (101 + self-thread 102)", postCount)
	}
	var aliceID int64
	var aliceFollowed bool
	if err := d.QueryRow(ctx, `SELECT id, is_followed FROM social_accounts WHERE platform = 'x' AND remote_id = 'alice'`).Scan(&aliceID, &aliceFollowed); err != nil {
		t.Fatalf("load alice social_account: %v", err)
	}
	if !aliceFollowed {
		t.Error("alice is_followed = false, want true from TreatAsFollowed")
	}
	var followLinkCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM social_follows WHERE source_id = ? AND account_id = ?`, src.ID, aliceID).Scan(&followLinkCount)
	if followLinkCount != 1 {
		t.Errorf("social_follows link count = %d, want 1", followLinkCount)
	}
	var promotedCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://story.example/x-link'`).Scan(&promotedCount)
	if promotedCount != 1 {
		t.Errorf("promoted x-link article count = %d, want 1", promotedCount)
	}

	// Verify linkless self-thread 102 queued social_embed_post.
	var embedJobs int
	for _, j := range queue.snapshot() {
		if j.kind == service.JobKindSocialEmbedPost {
			embedJobs++
		}
	}
	if embedJobs != 1 {
		t.Errorf("social_embed_post jobs = %d, want 1", embedJobs)
	}

	// Second RunPollTimeline sends persisted ETag and gets 304 Not Modified without error.
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("RunPollTimeline 2 (304) failed: %v", err)
	}
	if !gotConditional || pollRequests != 3 { // 1 ValidateFeed + 2 PollTimeline
		t.Errorf("conditional=%v pollRequests=%d, want true and 3", gotConditional, pollRequests)
	}

	// RunSyncFollows still does not wipe social_follows.
	if err := svc.RunSyncFollows(ctx, src.ID); err != nil {
		t.Fatalf("RunSyncFollows after poll failed: %v", err)
	}
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE id = ?`, aliceID).Scan(&aliceFollowed)
	if !aliceFollowed {
		t.Error("RunSyncFollows cleared alice is_followed")
	}

	// Disabling source clears is_followed via recomputeFollowedTx; re-enabling restores it.
	if _, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{Enabled: &falseVal}); err != nil {
		t.Fatalf("UpdateSource disable: %v", err)
	}
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE id = ?`, aliceID).Scan(&aliceFollowed)
	if aliceFollowed {
		t.Error("alice is_followed remained true after disabling jsonfeed source")
	}
	trueVal := true
	if _, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{Enabled: &trueVal}); err != nil {
		t.Fatalf("UpdateSource re-enable: %v", err)
	}
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE id = ?`, aliceID).Scan(&aliceFollowed)
	if !aliceFollowed {
		t.Error("alice is_followed remained false after re-enabling jsonfeed source")
	}

	// Disconnecting clears is_followed while preserving promoted articles.
	if err := svc.DisconnectSource(ctx, src.ID); err != nil {
		t.Fatalf("DisconnectSource: %v", err)
	}
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE id = ?`, aliceID).Scan(&aliceFollowed)
	if aliceFollowed {
		t.Error("alice is_followed remained true after disconnecting jsonfeed source")
	}
	_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://story.example/x-link'`).Scan(&promotedCount)
	if promotedCount != 1 {
		t.Errorf("promoted article deleted on disconnect, count=%d", promotedCount)
	}
}

func TestJSONFeedTreatAsFollowedFalseDoesNotPromote(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{
			"version": "https://jsonfeed.org/version/1.1",
			"title": "Unfollowed Stream",
			"items": [{
				"id": "jf-1",
				"url": "https://blog.example/post/1",
				"external_url": "https://unfollowed.example/new-article",
				"content_text": "Sharing a link without treat_as_followed enabled.",
				"date_published": %q,
				"authors": [{"name": "Guest", "url": "https://guest.example"}]
			}]
		}`, now.Add(-5*time.Minute).Format(time.RFC3339))
	}))
	defer srv.Close()

	jfConn := social.NewJSONFeedConnector(social.JSONFeedOptions{HTTPClient: srv.Client()})
	svc := service.NewSocialService(d, map[string]social.SocialConnector{"jsonfeed": jfConn}, nil, false).
		WithClock(func() time.Time { return now })

	falseVal := false
	src, err := svc.ConnectJSONFeed(ctx, service.ConnectJSONFeedInput{
		FeedURL:         srv.URL + "/feed.json",
		Label:           "Custom Label",
		TreatAsFollowed: &falseVal,
	})
	if err != nil {
		t.Fatalf("ConnectJSONFeed failed: %v", err)
	}
	if src.Handle != "Custom Label" {
		t.Errorf("src.Handle = %q, want Custom Label", src.Handle)
	}
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("RunPollTimeline failed: %v", err)
	}
	var isFollowed bool
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE platform = 'jsonfeed'`).Scan(&isFollowed)
	if isFollowed {
		t.Error("is_followed = true, want false when treat_as_followed=false")
	}
	var artCount int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://unfollowed.example/new-article'`).Scan(&artCount)
	if artCount != 0 {
		t.Errorf("unfollowed jsonfeed source promoted %d articles, want 0", artCount)
	}

	// An existing RSS article linked by a TreatAsFollowed:false JSON Feed post MUST still surface in GetVoices and LoadVoicesForStreamItems even with no Bluesky source enabled.
	var rssFeedID, existingArtID int64
	if err := d.WriteQueryRow(ctx, `INSERT INTO feeds (url, title) VALUES ('https://unfollowed.example/rss', 'Unfollowed RSS') RETURNING id`).Scan(&rssFeedID); err != nil {
		t.Fatalf("insert rss feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at, fetched_at, state_updated_at) VALUES (?, 'g1', 'https://unfollowed.example/new-article', 'https://unfollowed.example/new-article', 'Existing Story', 'Original reporting body.', ?, ?, ?) RETURNING id`,
		rssFeedID, db.FormatTime(now.Add(-1*time.Hour)), db.FormatTime(now), db.FormatTime(now)).Scan(&existingArtID); err != nil {
		t.Fatalf("insert existing article: %v", err)
	}
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("second RunPollTimeline failed: %v", err)
	}
	summary, err := svc.GetVoices(ctx, "article", existingArtID, false)
	if err != nil {
		t.Fatalf("GetVoices failed: %v", err)
	}
	if summary.TotalVoices != 1 || len(summary.AlsoVoices) != 1 {
		t.Fatalf("GetVoices for zero-engagement TreatAsFollowed=false JSON Feed = %+v, want 1 AlsoVoices network voice", summary)
	}
	items := []model.StreamItem{{Kind: "article", ID: existingArtID}}
	if err := svc.LoadVoicesForStreamItems(ctx, items); err != nil {
		t.Fatalf("LoadVoicesForStreamItems failed: %v", err)
	}
	if items[0].Voices == nil || items[0].Voices.TotalVoices != 1 {
		t.Fatalf("LoadVoicesForStreamItems voices = %+v, want 1 network voice", items[0].Voices)
	}

	// Reconnecting the same feed with TreatAsFollowed toggled true -> false clears old follow rows cleanly.
	trueVal := true
	if _, err := svc.ConnectJSONFeed(ctx, service.ConnectJSONFeedInput{FeedURL: srv.URL + "/feed.json", TreatAsFollowed: &trueVal}); err != nil {
		t.Fatalf("reconnect true failed: %v", err)
	}
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("poll after reconnect true failed: %v", err)
	}
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE platform = 'jsonfeed'`).Scan(&isFollowed)
	if !isFollowed {
		t.Fatal("expected is_followed=true after reconnect with treat_as_followed=true")
	}
	if _, err := svc.ConnectJSONFeed(ctx, service.ConnectJSONFeedInput{FeedURL: srv.URL + "/feed.json", TreatAsFollowed: &falseVal}); err != nil {
		t.Fatalf("reconnect false failed: %v", err)
	}
	_ = d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE platform = 'jsonfeed'`).Scan(&isFollowed)
	if isFollowed {
		t.Error("expected is_followed=false after reconnecting same feed with treat_as_followed=false")
	}
}

func TestConnectFeedbackAndPoll(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	queue := &socialEnqueuer{}
	clockNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	const tok1 = "fb-secret-tok-1111"
	const tok2 = "fb-secret-tok-2222"

	var pollPhase atomic.Int32
	pollPhase.Store(1)
	var brokenSearch atomic.Bool
	var xFollowingHits atomic.Int32
	var xFollowingETagCount atomic.Int32
	var xBookmarksETagCount atomic.Int32
	var validToken atomic.Value
	validToken.Store(tok1)

	makeItem := func(id, postURL, platform, remoteID, handle, name, text string, publishedAt time.Time, opts map[string]any) map[string]any {
		fbMeta := map[string]any{
			"platform":      platform,
			"remote_id":     remoteID,
			"author_handle": handle,
			"author_name":   name,
		}
		for k, v := range opts {
			fbMeta[k] = v
		}
		item := map[string]any{
			"id":             id,
			"url":            postURL,
			"content_text":   text,
			"date_published": publishedAt.Format(time.RFC3339),
			"authors":        []map[string]any{{"name": name, "url": postURL}},
			"_feedback":      fbMeta,
		}
		return item
	}

	writeFeed := func(w http.ResponseWriter, etag string, r *http.Request, title string, items []map[string]any) bool {
		if etag != "" && r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return true
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("Content-Type", "application/feed+json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": "https://jsonfeed.org/version/1.1",
			"title":   title,
			"items":   items,
		})
		return false
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := validToken.Load().(string)
		prefix := "/feeds/" + tok
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			http.NotFound(w, r)
			return
		}
		sub := strings.TrimPrefix(r.URL.Path, prefix)
		switch sub {
		case "/sources.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":   1,
				"generator": "Feedback",
				"base_url":  "https://ignore.example",
				"sources": []map[string]any{
					{"id": 1, "platform": "x", "kind": "following", "title": "X Following", "slug": "following", "stored_item_count": 20},
					{"id": 2, "platform": "threads", "kind": "following", "title": "Threads Following", "slug": "following", "stored_item_count": 5},
					{"id": 3, "platform": "x", "kind": "list", "title": "X Eng List", "slug": "list-eng", "stored_item_count": 4},
					{"id": 4, "platform": "linkedin", "kind": "mentions", "title": "LinkedIn Comments", "slug": "comments", "stored_item_count": 3},
					{"id": 5, "platform": "x", "kind": "replies", "title": "X Replies", "slug": "replies", "stored_item_count": 3},
					{"id": 6, "platform": "x", "kind": "bookmarks", "title": "X Bookmarks", "slug": "bookmarks", "stored_item_count": 6},
					{"id": 7, "platform": "x", "kind": "profile", "title": "X Profile", "slug": "profile", "stored_item_count": 2},
					{"id": 8, "platform": "x", "kind": "search", "title": "X Search", "slug": "search", "stored_item_count": 9},
				},
			})
		case "/x/following.json":
			xFollowingHits.Add(1)
			if r.Header.Get("If-None-Match") != "" {
				xFollowingETagCount.Add(1)
			}
			items := []map[string]any{
				makeItem("xf-1", "https://x.com/xf1/status/1", "x", "xf1-p1", "xf1", "X Follow One",
					"Great systems writeup from X following timeline.", clockNow.Add(-10*time.Minute),
					map[string]any{"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/x-follow", "title": "X Follow Story"}}}),
				makeItem("xf-old", "https://x.com/xfold/status/2", "x", "xfold-p2", "xfold", "X Follow Old",
					"Ten day old post should be dropped on initial 7d backfill.", clockNow.Add(-10*24*time.Hour),
					map[string]any{"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/x-too-old", "title": "Too Old"}}}),
			}
			if pollPhase.Load() >= 2 {
				items = append(items, makeItem("xf-2", "https://x.com/xf2/status/3", "x", "xf2-p3", "xf2", "X Follow Two",
					"Fresh X following post in phase 2.", clockNow.Add(-1*time.Minute), nil))
				writeFeed(w, `"xf-etag-2"`, r, "X Following", items)
				return
			}
			writeFeed(w, `"xf-etag-1"`, r, "X Following", items)
		case "/threads/following.json":
			items := []map[string]any{
				makeItem("tf-1", "https://threads.net/@th1/post/1", "threads", "tf1-p1", "th1", "Threads One",
					"Threads following commentary linking to a technical post.", clockNow.Add(-30*time.Minute),
					map[string]any{"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/threads-follow", "title": "Threads Story"}}}),
			}
			writeFeed(w, `"tf-etag-1"`, r, "Threads Following", items)
		case "/x/list-eng.json":
			items := []map[string]any{
				makeItem("xl-1", "https://x.com/listauthor/status/1", "x", "xl1-p1", "listauthor", "List Author",
					"Curated list linkless observation about database storage engines exceeding fifty runes.", clockNow.Add(-20*time.Minute), nil),
				makeItem("xl-2", "https://x.com/listauthor/status/2", "x", "xl1-p2", "listauthor", "List Author",
					"Curated list commentary on existing RSS article with zero likes.", clockNow.Add(-25*time.Minute),
					map[string]any{"outbound_urls": []map[string]any{{"resolved_url": "https://rss.example/shared-fb", "title": "Shared RSS"}}}),
			}
			writeFeed(w, `"xl-etag-1"`, r, "X Eng List", items)
		case "/linkedin/comments.json":
			items := []map[string]any{
				makeItem("lm-1", "https://www.linkedin.com/feed/update/urn:li:activity:10", "linkedin", "lm1-p1", "licommenter", "LI Commenter",
					"Four day old LinkedIn mention comment on existing RSS article with zero likes.", clockNow.Add(-4*24*time.Hour),
					map[string]any{
						"is_reply":             true,
						"reply_root_remote_id": "urn:li:activity:stranger-root",
						"outbound_urls":        []map[string]any{{"resolved_url": "https://story.example/li-mention", "title": "LinkedIn Mention Link"}},
					}),
				makeItem("lm-2", "https://www.linkedin.com/feed/update/urn:li:activity:11", "linkedin", "lm1-p2", "licommenter", "LI Commenter",
					"Four day old linkless LinkedIn comment replying to unfollowed root exceeding fifty runes.", clockNow.Add(-4*24*time.Hour),
					map[string]any{
						"is_reply":             true,
						"reply_root_remote_id": "urn:li:activity:stranger-root",
					}),
			}
			if pollPhase.Load() >= 2 {
				items = append(items, makeItem("lm-3", "https://www.linkedin.com/feed/update/urn:li:activity:12", "linkedin", "lm1-p3", "licommenter2", "LI Commenter Two",
					"Newly captured four day old LinkedIn comment in poll 2 despite newer X post.", clockNow.Add(-4*24*time.Hour),
					map[string]any{
						"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/li-phase2", "title": "LinkedIn Phase 2 Link"}},
					}))
				writeFeed(w, `"lm-etag-2"`, r, "LinkedIn Comments", items)
				return
			}
			writeFeed(w, `"lm-etag-1"`, r, "LinkedIn Comments", items)
		case "/x/replies.json":
			items := []map[string]any{
				makeItem("xr-1", "https://x.com/replier/status/1", "x", "xr1-p1", "replier", "Replier",
					"Explicit replies source post to stranger root sharing a web link.", clockNow.Add(-15*time.Minute),
					map[string]any{
						"is_reply":             true,
						"reply_root_remote_id": "x-stranger-root",
						"outbound_urls":        []map[string]any{{"resolved_url": "https://rss.example/shared-fb", "title": "Shared RSS"}},
					}),
				makeItem("xr-2", "https://x.com/replier/status/2", "x", "xr1-p2", "replier", "Replier",
					"Explicit replies source linkless reply exceeding fifty runes for Phase 2 embedding.", clockNow.Add(-14*time.Minute),
					map[string]any{
						"is_reply":             true,
						"reply_root_remote_id": "x-stranger-root",
					}),
			}
			writeFeed(w, `"xr-etag-1"`, r, "X Replies", items)
		case "/x/bookmarks.json":
			if r.Header.Get("If-None-Match") != "" {
				xBookmarksETagCount.Add(1)
			}
			items := []map[string]any{
				makeItem("xb-old", "https://x.com/bmauthor/status/1", "x", "xb1-old", "bmauthor", "Bookmark Author",
					"Old bookmarked post from thirty days ago should promote as read.", clockNow.Add(-30*24*time.Hour),
					map[string]any{"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/old-bookmark", "title": "Old Bookmark"}}}),
				makeItem("xb-recent", "https://x.com/bmauthor/status/2", "x", "xb1-recent", "bmauthor", "Bookmark Author",
					"Recent bookmarked post from two days ago should promote as unread.", clockNow.Add(-2*24*time.Hour),
					map[string]any{"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/recent-bookmark", "title": "Recent Bookmark"}}}),
			}
			if pollPhase.Load() >= 2 {
				items = append(items, makeItem("xb-new-old", "https://x.com/bmauthor/status/3", "x", "xb1-new-old", "bmauthor", "Bookmark Author",
					"Newly captured old bookmark on poll 2 should promote as unread.", clockNow.Add(-45*24*time.Hour),
					map[string]any{"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/new-old-bookmark", "title": "New Old Bookmark"}}}))
				writeFeed(w, `"xb-etag-2"`, r, "X Bookmarks", items)
				return
			}
			writeFeed(w, `"xb-etag-1"`, r, "X Bookmarks", items)
		case "/x/profile.json":
			items := []map[string]any{
				makeItem("xp-1", "https://x.com/profauthor/status/1", "x", "xp1-p1", "profauthor", "Profile Author",
					"Profile source post commenting substantively on shared RSS story with zero likes.", clockNow.Add(-40*time.Minute),
					map[string]any{"outbound_urls": []map[string]any{{"resolved_url": "https://rss.example/shared-fb", "title": "Shared RSS"}}}),
				makeItem("xp-2", "https://x.com/profauthor/status/2", "x", "xp1-p2", "profauthor", "Profile Author",
					"Profile source linkless observation exceeding fifty runes for semantic clustering.", clockNow.Add(-39*time.Minute), nil),
			}
			writeFeed(w, `"xp-etag-1"`, r, "X Profile", items)
		case "/x/search.json":
			if brokenSearch.Load() {
				http.Error(w, "upstream search error", http.StatusInternalServerError)
				return
			}
			items := []map[string]any{
				makeItem("xs-1", "https://x.com/searchauthor/status/1", "x", "xs1-p1", "searchauthor", "Search Author",
					"Keyword search commentary linking to shared RSS article and a new search URL.", clockNow.Add(-50*time.Minute),
					map[string]any{"outbound_urls": []map[string]any{
						{"resolved_url": "https://rss.example/shared-fb", "title": "Shared RSS"},
						{"resolved_url": "https://story.example/search-link", "title": "Search Link"},
					}}),
				makeItem("xs-2", "https://x.com/searchauthor/status/2", "x", "xs1-p2", "searchauthor", "Search Author",
					"Keyword search linkless chatter exceeding fifty runes that must never embed semantically.", clockNow.Add(-49*time.Minute), nil),
			}
			writeFeed(w, `"xs-etag-1"`, r, "X Search", items)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Also seed a fake Bluesky connector so we can test follows_only isolation alongside Feedback.
	var bskyBacklinkCalls atomic.Int32
	bskyConn := &fakeBlueskyConnector{
		caps: social.Capabilities{HasTimeline: true, HasFollows: true, HasBacklinks: true},
		resolveFn: func(_ context.Context, _ string) (string, string, string, error) {
			return "did:plc:me-fb", "https://pds.example", "me.bsky.social", nil
		},
		createSessFn: func(_ context.Context, pdsURL, _, _ string) (*social.BlueskyCredentials, error) {
			return &social.BlueskyCredentials{Handle: "me.bsky.social", DID: "did:plc:me-fb", PDSURL: pdsURL}, nil
		},
		backlinksFn: func(_ context.Context, _ social.SourceConfig, _ string, _ int) (social.BacklinkResult, error) {
			bskyBacklinkCalls.Add(1)
			return social.BacklinkResult{HitsTotal: 10}, nil
		},
	}

	fbConn := social.NewFeedbackConnector(social.JSONFeedOptions{HTTPClient: srv.Client()})
	svc := service.NewSocialService(d, map[string]social.SocialConnector{
		"feedback": fbConn,
		"bluesky":  bskyConn,
	}, queue, true).WithClock(func() time.Time { return clockNow })

	// Seed an existing RSS article for commentary attachment checks.
	rssFeed := seedFeed(t, d, "Shared Tech RSS")
	rssArtID := insertID(t, d, `
		INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at)
		VALUES (?, 'shared-fb', 'https://rss.example/shared-fb', 'https://rss.example/shared-fb', 'Shared RSS Story', 'Detailed RSS article text.', ?)
		RETURNING id`, rssFeed, db.FormatTime(clockNow.Add(-2*time.Hour)))

	// Invalid inputs redact secrets.
	if _, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{URL: "ftp://bad.example/feeds/" + tok1 + "/all.opml"}); !errors.Is(err, service.ErrInvalidInput) || strings.Contains(err.Error(), tok1) {
		t.Fatalf("bad scheme err = %v, want ErrInvalidInput without token", err)
	}
	if _, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{URL: srv.URL + "/feeds/wrong-tok-999/all.opml"}); !errors.Is(err, service.ErrInvalidInput) || strings.Contains(err.Error(), "wrong-tok-999") {
		t.Fatalf("bad token err = %v, want ErrInvalidInput without token", err)
	}

	// Connect via tokenized all.opml with IncludeReplies=false (mentions/replies must bypass).
	falseVal := false
	src, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{
		URL:            srv.URL + "/feeds/" + tok1 + "/all.opml",
		IncludeReplies: &falseVal,
	})
	if err != nil {
		t.Fatalf("ConnectFeedback: %v", err)
	}
	if src.Platform != "feedback" || src.AuthMode != "token" || src.AccountID != strings.ToLower(srv.URL) || src.ServiceURL != strings.ToLower(srv.URL) {
		t.Fatalf("connected source = %+v", src)
	}
	if strings.Contains(src.ServiceURL, tok1) || !strings.HasPrefix(src.Handle, "Feedback (") {
		t.Errorf("source handle/service_url = %q / %q", src.Handle, src.ServiceURL)
	}
	if len(src.Config.DiscoveredSources) != 8 {
		t.Fatalf("discovered_sources len = %d, want 8", len(src.Config.DiscoveredSources))
	}
	// Ensure only timeline poll is queued.
	var pollQueued, followQueued int
	for _, j := range queue.snapshot() {
		if j.kind == service.JobKindSocialTimelinePoll {
			pollQueued++
		}
		if j.kind == service.JobKindSocialFollowsSync {
			followQueued++
		}
	}
	if pollQueued != 1 || followQueued != 0 {
		t.Fatalf("queued poll=%d follow=%d, want 1 and 0", pollQueued, followQueued)
	}

	// Verify per-platform link feeds + Social Links category were lazily provisioned.
	for _, want := range []struct {
		url, title string
	}{
		{"edition://social-links/x", "X Links"},
		{"edition://social-links/threads", "Threads Links"},
		{"edition://social-links/linkedin", "LinkedIn Links"},
	} {
		var title, catName, kind string
		var paused bool
		if err := d.QueryRow(ctx, `SELECT f.title, COALESCE(c.name, ''), f.kind, f.paused FROM feeds f LEFT JOIN categories c ON c.id = f.category_id WHERE f.url = ?`, want.url).
			Scan(&title, &catName, &kind, &paused); err != nil {
			t.Fatalf("missing feed %s: %v", want.url, err)
		}
		if title != want.title || catName != "Social Links" || kind != "social" || !paused {
			t.Errorf("feed %s = (%q, %q, %q, paused=%v), want (%q, Social Links, social, true)", want.url, title, catName, kind, paused, want.title)
		}
	}

	// Reconnecting updates token without duplicating social_sources rows.
	validToken.Store(tok2)
	src2, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{
		URL:            srv.URL,
		Token:          tok2,
		IncludeReplies: &falseVal,
	})
	if err != nil {
		t.Fatalf("reconnect ConnectFeedback: %v", err)
	}
	if src2.ID != src.ID {
		t.Fatalf("reconnect created duplicate source %d != %d", src2.ID, src.ID)
	}

	// Poll 1: exercises all 7 kinds, 7d window vs bookmarks exception, and follow separation.
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("RunPollTimeline 1: %v", err)
	}

	// Check follow graph: xf1 and th1 are followed; listauthor, licommenter, replier, bmauthor, profauthor, searchauthor are NOT followed.
	checkFollowed := func(plat, remoteID string, want bool) {
		t.Helper()
		var got bool
		if err := d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE platform = ? AND remote_id = ?`, plat, remoteID).Scan(&got); err != nil {
			t.Fatalf("load account %s/%s: %v", plat, remoteID, err)
		}
		if got != want {
			t.Errorf("account %s/%s is_followed = %v, want %v", plat, remoteID, got, want)
		}
	}
	checkFollowed("x", "xf1", true)
	checkFollowed("threads", "th1", true)
	for _, unfollowed := range [][2]string{
		{"x", "listauthor"}, {"linkedin", "licommenter"}, {"x", "replier"},
		{"x", "bmauthor"}, {"x", "profauthor"}, {"x", "searchauthor"},
	} {
		checkFollowed(unfollowed[0], unfollowed[1], false)
	}

	// Old x/following >7d post dropped; 4-day-old LinkedIn mention kept; old & recent bookmarks kept with expected is_read.
	assertArticle := func(canonicalURL, wantFeedURL string, wantExists, wantRead bool) {
		t.Helper()
		var feedURL string
		var isRead bool
		err := d.QueryRow(ctx, `SELECT f.url, a.is_read FROM articles a JOIN feeds f ON f.id = a.feed_id WHERE a.canonical_url = ?`, canonicalURL).Scan(&feedURL, &isRead)
		if !wantExists {
			if !errors.Is(err, db.ErrNoRows) {
				t.Fatalf("article %s exists (err=%v), want absent", canonicalURL, err)
			}
			return
		}
		if err != nil {
			t.Fatalf("article %s missing: %v", canonicalURL, err)
		}
		if feedURL != wantFeedURL || isRead != wantRead {
			t.Errorf("article %s = (feed=%q, isRead=%v), want (%q, %v)", canonicalURL, feedURL, isRead, wantFeedURL, wantRead)
		}
	}
	assertArticle("https://story.example/x-follow", "edition://social-links/x", true, false)
	assertArticle("https://story.example/x-too-old", "", false, false)
	assertArticle("https://story.example/threads-follow", "edition://social-links/threads", true, false)
	assertArticle("https://story.example/li-mention", "edition://social-links/linkedin", true, false)
	assertArticle("https://story.example/old-bookmark", "edition://social-links/x", true, true)
	assertArticle("https://story.example/recent-bookmark", "edition://social-links/x", true, false)
	assertArticle("https://story.example/search-link", "edition://social-links/x", true, false)

	// Verify linkless embed jobs: queued for list (xl-1), mentions (lm-2), replies (xr-2), profile (xp-2), NOT search (xs-2)!
	embeddedRemoteIDs := make(map[string]bool)
	for _, j := range queue.snapshot() {
		if j.kind != service.JobKindSocialEmbedPost {
			continue
		}
		var p struct {
			SocialPostID int64 `json:"social_post_id"`
		}
		_ = json.Unmarshal(j.payload, &p)
		var rid string
		_ = d.QueryRow(ctx, `SELECT remote_id FROM social_posts WHERE id = ?`, p.SocialPostID).Scan(&rid)
		embeddedRemoteIDs[rid] = true
	}
	for _, want := range []string{"xl1-p1", "lm1-p2", "xr1-p2", "xp1-p2"} {
		if !embeddedRemoteIDs[want] {
			t.Errorf("missing linkless embed job for %s (got %v)", want, embeddedRemoteIDs)
		}
	}
	if embeddedRemoteIDs["xs1-p2"] {
		t.Errorf("search post xs1-p2 must NOT enqueue linkless embed job")
	}

	// Verify GetVoices on rssArtID surfaces curated Feedback voices (list, replies, profile) inline with 0 likes, while search stays in AlsoVoices.
	voices, err := svc.GetVoices(ctx, "article", rssArtID, false)
	if err != nil {
		t.Fatalf("GetVoices: %v", err)
	}
	if len(voices.InlineVoices) != 3 {
		t.Fatalf("InlineVoices = %d (%+v), want 3 (list, replies, profile)", len(voices.InlineVoices), voices.InlineVoices)
	}
	if len(voices.AlsoVoices) != 1 || voices.AlsoVoices[0].Handle != "searchauthor" {
		t.Fatalf("AlsoVoices = %+v, want searchauthor only", voices.AlsoVoices)
	}

	// Poll 2: partial failure (x/search returns 500) + newly captured >7d bookmark unread + 4d LinkedIn comment after newer X post.
	pollPhase.Store(2)
	brokenSearch.Store(true)
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("RunPollTimeline 2 (partial error) failed: %v", err)
	}
	assertArticle("https://story.example/new-old-bookmark", "edition://social-links/x", true, false)
	assertArticle("https://story.example/li-phase2", "edition://social-links/linkedin", true, false)
	if xFollowingETagCount.Load() == 0 || xBookmarksETagCount.Load() == 0 {
		t.Errorf("expected conditional If-None-Match on poll 2, got xf=%d xb=%d", xFollowingETagCount.Load(), xBookmarksETagCount.Load())
	}

	sourcesAfterPartial, _, err := svc.ListSources(ctx)
	if err != nil || len(sourcesAfterPartial) != 1 {
		t.Fatalf("ListSources after partial failure = (%+v, %v)", sourcesAfterPartial, err)
	}
	if sourcesAfterPartial[0].LastError != "" {
		t.Errorf("source LastError = %q, want empty on partial success", sourcesAfterPartial[0].LastError)
	}
	var searchLastErr string
	for _, ds := range sourcesAfterPartial[0].Config.DiscoveredSources {
		if strings.Contains(ds.LastError, tok2) || strings.Contains(ds.LastError, tok1) {
			t.Fatalf("discovered source %s/%s leaked token in last_error: %q", ds.Platform, ds.Slug, ds.LastError)
		}
		if ds.Platform == "x" && ds.Slug == "search" {
			searchLastErr = ds.LastError
		} else if ds.LastError != "" {
			t.Errorf("healthy discovered source %s/%s had error: %q", ds.Platform, ds.Slug, ds.LastError)
		}
	}
	if searchLastErr == "" {
		t.Error("expected redacted last_error on failing x/search discovered source")
	}

	// Disable x/following via DisabledSources -> clears X-only is_followed, keeps Threads follows and all posts intact, skips HTTP poll.
	disabled := []string{"x/following"}
	updated, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{DisabledSources: &disabled})
	if err != nil {
		t.Fatalf("UpdateSource disabled_sources: %v", err)
	}
	if len(updated.Config.DisabledSources) != 1 || updated.Config.DisabledSources[0] != "x/following" {
		t.Fatalf("DisabledSources = %v, want [x/following]", updated.Config.DisabledSources)
	}
	checkFollowed("x", "xf1", false)
	checkFollowed("threads", "th1", true)
	var storedPosts int
	_ = d.QueryRow(ctx, `SELECT count(*) FROM social_posts`).Scan(&storedPosts)
	if storedPosts == 0 {
		t.Fatal("stored social_posts deleted when disabling sub-source")
	}
	hitsBefore := xFollowingHits.Load()
	brokenSearch.Store(false)
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("RunPollTimeline 3 (disabled x/following): %v", err)
	}
	if xFollowingHits.Load() != hitsBefore {
		t.Errorf("disabled x/following was still fetched (%d -> %d)", hitsBefore, xFollowingHits.Load())
	}

	// Re-enabling x/following clears its cached ETag and restores is_followed on next poll.
	emptyDisabled := []string{}
	if _, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{DisabledSources: &emptyDisabled}); err != nil {
		t.Fatalf("UpdateSource re-enable x/following: %v", err)
	}
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("RunPollTimeline 4 (re-enabled x/following): %v", err)
	}
	checkFollowed("x", "xf1", true)

	// Connect Bluesky as follows_only alongside Feedback -> allowNetworkVoices stays false (search excluded & no SearchBacklinks calls, curated mentions/list still visible).
	if _, err := svc.ConnectBluesky(ctx, service.ConnectBlueskyInput{
		Handle:      "me.bsky.social",
		AppPassword: "pw",
		VoiceScope:  "follows_only",
	}); err != nil {
		t.Fatalf("ConnectBluesky follows_only: %v", err)
	}
	bskyNet := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('bluesky', 'did:plc:net2', 'net2.bsky.social', 0) RETURNING id`)
	bskyNetPost := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, like_count, posted_at) VALUES ('bluesky', 'net2-p1', ?, 'https://bsky.app/profile/net2/post/1', 'Bluesky network voice with many likes that must stay hidden under follows_only.', 99, ?) RETURNING id`, bskyNet, db.FormatTime(clockNow))
	execSeed(t, d, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, is_substantive) VALUES (?, ?, 'https://rss.example/shared-fb', 'link', 1)`, bskyNetPost, rssArtID)

	bskyBacklinkCalls.Store(0)
	voicesOnly, err := svc.GetVoices(ctx, "article", rssArtID, true)
	if err != nil {
		t.Fatalf("GetVoices follows_only with Feedback: %v", err)
	}
	if bskyBacklinkCalls.Load() != 0 {
		t.Errorf("SearchBacklinks called %d times when Bluesky is follows_only, want 0", bskyBacklinkCalls.Load())
	}
	for _, v := range voicesOnly.InlineVoices {
		if v.Handle == "net2.bsky.social" || v.Handle == "searchauthor" {
			t.Errorf("network voice %q leaked into InlineVoices under Bluesky follows_only", v.Handle)
		}
	}
	for _, v := range voicesOnly.AlsoVoices {
		if v.Handle == "net2.bsky.social" || v.Handle == "searchauthor" {
			t.Errorf("network voice %q leaked into AlsoVoices under Bluesky follows_only", v.Handle)
		}
	}
	if len(voicesOnly.InlineVoices) != 3 {
		t.Errorf("curated Feedback inline voices = %d, want 3 even when Bluesky is follows_only", len(voicesOnly.InlineVoices))
	}
}

func TestFeedbackPollConcurrentUpdateSourcePreservesTogglesAndFollows(t *testing.T) {
	const fbTok = "concurrent-fb-tok-77"

	t.Run("concurrent UpdateSource disables sub-source and toggles flags mid-poll", func(t *testing.T) {
		d := db.NewTestDB(t)
		ctx := context.Background()
		clockNow := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)

		var hookOnce sync.Once
		inPollHook := make(chan struct{})
		releasePoll := make(chan struct{})
		var hookEnabled atomic.Bool
		var threadsETagHits atomic.Int32
		var xFollowingPolls atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/feeds/" + fbTok + "/sources.json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version":   1,
					"generator": "Feedback",
					"sources": []map[string]any{
						{"id": 1, "platform": "x", "kind": "following", "title": "X Following", "slug": "following", "stored_item_count": 2},
						{"id": 2, "platform": "threads", "kind": "following", "title": "Threads Following", "slug": "following", "stored_item_count": 2},
					},
				})
			case "/feeds/" + fbTok + "/x/following.json":
				xFollowingPolls.Add(1)
				w.Header().Set("ETag", `"xf-concurrent-1"`)
				w.Header().Set("Content-Type", "application/feed+json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": "https://jsonfeed.org/version/1.1",
					"title":   "X Following",
					"items": []map[string]any{{
						"id":             "xf-c1",
						"url":            "https://x.com/xf1/status/1",
						"content_text":   "X following post that must be skipped if x/following is disabled mid-poll.",
						"date_published": clockNow.Add(-5 * time.Minute).Format(time.RFC3339),
						"_feedback": map[string]any{
							"platform":      "x",
							"remote_id":     "xf-c1",
							"author_handle": "xf1",
							"author_name":   "XF One",
							"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/concurrent-xf", "title": "Concurrent XF"}},
						},
					}},
				})
			case "/feeds/" + fbTok + "/threads/following.json":
				if hookEnabled.Load() {
					hookOnce.Do(func() { close(inPollHook) })
					<-releasePoll
				}
				if r.Header.Get("If-None-Match") == `"th-concurrent-1"` {
					threadsETagHits.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", `"th-concurrent-1"`)
				w.Header().Set("Content-Type", "application/feed+json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": "https://jsonfeed.org/version/1.1",
					"title":   "Threads Following",
					"items": []map[string]any{
						{
							"id":             "th-c1",
							"url":            "https://threads.net/@th1/post/1",
							"content_text":   "Threads regular post that should ingest cleanly.",
							"date_published": clockNow.Add(-4 * time.Minute).Format(time.RFC3339),
							"_feedback": map[string]any{
								"platform":      "threads",
								"remote_id":     "th-c1",
								"author_handle": "th1",
								"author_name":   "TH One",
								"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/concurrent-th", "title": "Concurrent TH"}},
							},
						},
						{
							"id":             "th-c2",
							"url":            "https://threads.net/@stranger/post/2",
							"content_text":   "Threads repost that must be dropped when include_reposts becomes false mid-poll.",
							"date_published": clockNow.Add(-3 * time.Minute).Format(time.RFC3339),
							"_feedback": map[string]any{
								"platform":           "threads",
								"remote_id":          "th-c2",
								"author_handle":      "thstranger",
								"author_name":        "TH Stranger",
								"reposted_by_handle": "th1",
								"outbound_urls":      []map[string]any{{"resolved_url": "https://story.example/concurrent-th-repost", "title": "Concurrent Repost"}},
							},
						},
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		fbConn := social.NewFeedbackConnector(social.JSONFeedOptions{HTTPClient: srv.Client()})
		svc := service.NewSocialService(d, map[string]social.SocialConnector{"feedback": fbConn}, nil, false).
			WithClock(func() time.Time { return clockNow })

		src, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{
			URL: srv.URL + "/feeds/" + fbTok + "/all.opml",
		})
		if err != nil {
			t.Fatalf("ConnectFeedback: %v", err)
		}

		hookEnabled.Store(true)
		pollErrCh := make(chan error, 1)
		go func() {
			pollErrCh <- svc.RunPollTimeline(ctx, src.ID)
		}()

		<-inPollHook
		falseVal := false
		trueVal := true
		disabled := []string{"x/following"}
		if _, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{
			DisabledSources: &disabled,
			IncludeReposts:  &falseVal,
			IncludeReplies:  &trueVal,
		}); err != nil {
			close(releasePoll)
			t.Fatalf("concurrent UpdateSource: %v", err)
		}
		close(releasePoll)

		if err := <-pollErrCh; err != nil {
			t.Fatalf("RunPollTimeline failed: %v", err)
		}

		sources, _, err := svc.ListSources(ctx)
		if err != nil || len(sources) != 1 {
			t.Fatalf("ListSources = (%+v, %v)", sources, err)
		}
		gotCfg := sources[0].Config
		if len(gotCfg.DisabledSources) != 1 || gotCfg.DisabledSources[0] != "x/following" {
			t.Errorf("DisabledSources = %v, want [x/following] preserved", gotCfg.DisabledSources)
		}
		if gotCfg.IncludeReposts {
			t.Error("IncludeReposts reverted to true; want false preserved")
		}
		if !gotCfg.IncludeReplies {
			t.Error("IncludeReplies reverted to false; want true preserved")
		}
		if len(gotCfg.DiscoveredSources) != 2 {
			t.Errorf("DiscoveredSources = %d, want 2", len(gotCfg.DiscoveredSources))
		}

		// x/following must NOT have been ingested or added to social_follows.
		var xfCount int
		_ = d.QueryRow(ctx, `SELECT count(*) FROM social_follows WHERE source_id = ? AND source_key = 'x/following'`, src.ID).Scan(&xfCount)
		if xfCount != 0 {
			t.Errorf("x/following social_follows = %d, want 0", xfCount)
		}
		var xfArtCount int
		_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://story.example/concurrent-xf'`).Scan(&xfArtCount)
		if xfArtCount != 0 {
			t.Errorf("concurrent-xf article count = %d, want 0", xfArtCount)
		}

		// threads/following regular post ingested, repost dropped.
		var thFollowed bool
		if err := d.QueryRow(ctx, `SELECT is_followed FROM social_accounts WHERE platform = 'threads' AND remote_id = 'th1'`).Scan(&thFollowed); err != nil || !thFollowed {
			t.Errorf("threads th1 is_followed = (%v, %v), want true", thFollowed, err)
		}
		var thArtCount, thRepostCount int
		_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://story.example/concurrent-th'`).Scan(&thArtCount)
		_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://story.example/concurrent-th-repost'`).Scan(&thRepostCount)
		if thArtCount != 1 || thRepostCount != 0 {
			t.Errorf("threads articles = (regular=%d, repost=%d), want (1, 0)", thArtCount, thRepostCount)
		}

		// Subsequent poll uses saved ETag for threads/following and skips disabled x/following.
		hookEnabled.Store(false)
		xBefore := xFollowingPolls.Load()
		if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
			t.Fatalf("second RunPollTimeline: %v", err)
		}
		if threadsETagHits.Load() != 1 {
			t.Errorf("threads conditional 304 count = %d, want 1", threadsETagHits.Load())
		}
		if xFollowingPolls.Load() != xBefore {
			t.Errorf("disabled x/following polled again (%d -> %d)", xBefore, xFollowingPolls.Load())
		}
	})

	t.Run("concurrent DisconnectSource exits cleanly without re-inserting posts or follows", func(t *testing.T) {
		d := db.NewTestDB(t)
		ctx := context.Background()
		clockNow := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)

		var hookOnce sync.Once
		inPollHook := make(chan struct{})
		releasePoll := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/feeds/" + fbTok + "/sources.json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version":   1,
					"generator": "Feedback",
					"sources": []map[string]any{
						{"id": 1, "platform": "x", "kind": "following", "title": "X Following", "slug": "following", "stored_item_count": 1},
					},
				})
			case "/feeds/" + fbTok + "/x/following.json":
				hookOnce.Do(func() { close(inPollHook) })
				<-releasePoll
				w.Header().Set("Content-Type", "application/feed+json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": "https://jsonfeed.org/version/1.1",
					"title":   "X Following",
					"items": []map[string]any{{
						"id":             "xf-d1",
						"url":            "https://x.com/xf1/status/1",
						"content_text":   "Post fetched before disconnect.",
						"date_published": clockNow.Add(-5 * time.Minute).Format(time.RFC3339),
						"_feedback": map[string]any{
							"platform":      "x",
							"remote_id":     "xf-d1",
							"author_handle": "xf1",
							"author_name":   "XF One",
							"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/after-disconnect", "title": "After Disconnect"}},
						},
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		fbConn := social.NewFeedbackConnector(social.JSONFeedOptions{HTTPClient: srv.Client()})
		svc := service.NewSocialService(d, map[string]social.SocialConnector{"feedback": fbConn}, nil, false).
			WithClock(func() time.Time { return clockNow })

		src, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{
			URL: srv.URL + "/feeds/" + fbTok + "/all.opml",
		})
		if err != nil {
			t.Fatalf("ConnectFeedback: %v", err)
		}

		pollErrCh := make(chan error, 1)
		go func() {
			pollErrCh <- svc.RunPollTimeline(ctx, src.ID)
		}()

		<-inPollHook
		if err := svc.DisconnectSource(ctx, src.ID); err != nil {
			close(releasePoll)
			t.Fatalf("concurrent DisconnectSource: %v", err)
		}
		close(releasePoll)

		if err := <-pollErrCh; err != nil {
			t.Fatalf("RunPollTimeline after concurrent disconnect returned error: %v", err)
		}

		var srcCount, postCount, followCount, artCount int
		_ = d.QueryRow(ctx, `SELECT count(*) FROM social_sources`).Scan(&srcCount)
		_ = d.QueryRow(ctx, `SELECT count(*) FROM social_posts`).Scan(&postCount)
		_ = d.QueryRow(ctx, `SELECT count(*) FROM social_follows`).Scan(&followCount)
		_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://story.example/after-disconnect'`).Scan(&artCount)
		if srcCount != 0 || postCount != 0 || followCount != 0 || artCount != 0 {
			t.Errorf("post-disconnect state = (sources=%d, posts=%d, follows=%d, articles=%d), want all 0", srcCount, postCount, followCount, artCount)
		}
	})

	t.Run("concurrent ConnectFeedback token rotation mid-poll preserves new token", func(t *testing.T) {
		d := db.NewTestDB(t)
		ctx := context.Background()
		clockNow := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)

		const tok1 = "concurrent-tok-old-11"
		const tok2 = "concurrent-tok-new-22"
		var activeTok atomic.Value
		activeTok.Store(tok1)

		var hookOnce sync.Once
		inPollHook := make(chan struct{})
		releasePoll := make(chan struct{})
		var hookEnabled atomic.Bool
		var threadsETagHits atomic.Int32
		var poll2SawNewTok atomic.Bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			curTok := activeTok.Load().(string)
			switch r.URL.Path {
			case "/feeds/" + curTok + "/sources.json":
				if curTok == tok2 && !hookEnabled.Load() {
					poll2SawNewTok.Store(true)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version":   1,
					"generator": "Feedback",
					"sources": []map[string]any{
						{"id": 1, "platform": "threads", "kind": "following", "title": "Threads Following", "slug": "following", "stored_item_count": 1},
					},
				})
			case "/feeds/" + tok1 + "/threads/following.json", "/feeds/" + tok2 + "/threads/following.json":
				if hookEnabled.Load() {
					hookOnce.Do(func() { close(inPollHook) })
					<-releasePoll
				}
				if r.Header.Get("If-None-Match") == `"th-rot-1"` {
					threadsETagHits.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", `"th-rot-1"`)
				w.Header().Set("Content-Type", "application/feed+json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": "https://jsonfeed.org/version/1.1",
					"title":   "Threads Following",
					"items":   []any{},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		fbConn := social.NewFeedbackConnector(social.JSONFeedOptions{HTTPClient: srv.Client()})
		svc := service.NewSocialService(d, map[string]social.SocialConnector{"feedback": fbConn}, nil, false).
			WithClock(func() time.Time { return clockNow })

		src, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{URL: srv.URL, Token: tok1})
		if err != nil {
			t.Fatalf("ConnectFeedback tok1: %v", err)
		}

		hookEnabled.Store(true)
		pollErrCh := make(chan error, 1)
		go func() {
			pollErrCh <- svc.RunPollTimeline(ctx, src.ID)
		}()

		<-inPollHook
		activeTok.Store(tok2)
		if _, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{URL: srv.URL, Token: tok2}); err != nil {
			close(releasePoll)
			t.Fatalf("concurrent ConnectFeedback tok2: %v", err)
		}
		close(releasePoll)

		if err := <-pollErrCh; err != nil {
			t.Fatalf("RunPollTimeline 1: %v", err)
		}

		hookEnabled.Store(false)
		if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
			t.Fatalf("RunPollTimeline 2 after token rotation: %v", err)
		}
		if !poll2SawNewTok.Load() || threadsETagHits.Load() != 1 {
			t.Errorf("poll2SawNewTok=%v threadsETagHits=%d, want true and 1", poll2SawNewTok.Load(), threadsETagHits.Load())
		}
	})

	t.Run("concurrent UpdateSource enabled=false mid-poll does not advance SourceETags", func(t *testing.T) {
		d := db.NewTestDB(t)
		ctx := context.Background()
		clockNow := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)

		var hookOnce sync.Once
		inPollHook := make(chan struct{})
		releasePoll := make(chan struct{})
		var hookEnabled atomic.Bool
		var sawConditionalETag atomic.Bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/feeds/" + fbTok + "/sources.json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version":   1,
					"generator": "Feedback",
					"sources": []map[string]any{
						{"id": 1, "platform": "x", "kind": "following", "title": "X Following", "slug": "following", "stored_item_count": 1},
					},
				})
			case "/feeds/" + fbTok + "/x/following.json":
				if hookEnabled.Load() {
					hookOnce.Do(func() { close(inPollHook) })
					<-releasePoll
				}
				if r.Header.Get("If-None-Match") == `"xf-disable-1"` {
					sawConditionalETag.Store(true)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", `"xf-disable-1"`)
				w.Header().Set("Content-Type", "application/feed+json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": "https://jsonfeed.org/version/1.1",
					"title":   "X Following",
					"items": []map[string]any{{
						"id":             "xf-dis-1",
						"url":            "https://x.com/xf1/status/1",
						"content_text":   "Post fetched right before source was disabled.",
						"date_published": clockNow.Add(-5 * time.Minute).Format(time.RFC3339),
						"_feedback": map[string]any{
							"platform":      "x",
							"remote_id":     "xf-dis-1",
							"author_handle": "xf1",
							"author_name":   "XF One",
							"outbound_urls": []map[string]any{{"resolved_url": "https://story.example/after-reenable", "title": "After Reenable"}},
						},
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		fbConn := social.NewFeedbackConnector(social.JSONFeedOptions{HTTPClient: srv.Client()})
		svc := service.NewSocialService(d, map[string]social.SocialConnector{"feedback": fbConn}, nil, false).
			WithClock(func() time.Time { return clockNow })

		src, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{
			URL: srv.URL + "/feeds/" + fbTok + "/all.opml",
		})
		if err != nil {
			t.Fatalf("ConnectFeedback: %v", err)
		}

		hookEnabled.Store(true)
		pollErrCh := make(chan error, 1)
		go func() {
			pollErrCh <- svc.RunPollTimeline(ctx, src.ID)
		}()

		<-inPollHook
		falseVal := false
		if _, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{Enabled: &falseVal}); err != nil {
			close(releasePoll)
			t.Fatalf("concurrent UpdateSource enabled=false: %v", err)
		}
		close(releasePoll)

		if err := <-pollErrCh; err != nil {
			t.Fatalf("RunPollTimeline 1: %v", err)
		}

		var artCount int
		_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://story.example/after-reenable'`).Scan(&artCount)
		if artCount != 0 {
			t.Fatalf("disabled source ingested %d articles, want 0", artCount)
		}

		// Re-enable and poll: must NOT get 304-skipped by a premature ETag, so the un-ingested post arrives cleanly.
		hookEnabled.Store(false)
		trueVal := true
		if _, err := svc.UpdateSource(ctx, src.ID, service.SocialSourcePatch{Enabled: &trueVal}); err != nil {
			t.Fatalf("UpdateSource enabled=true: %v", err)
		}
		if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
			t.Fatalf("RunPollTimeline 2 after re-enable: %v", err)
		}
		if sawConditionalETag.Load() {
			t.Error("saw If-None-Match from disabled poll that did not ingest")
		}
		_ = d.QueryRow(ctx, `SELECT count(*) FROM articles WHERE canonical_url = 'https://story.example/after-reenable'`).Scan(&artCount)
		if artCount != 1 {
			t.Errorf("article count after re-enable + poll = %d, want 1", artCount)
		}
	})
}

func TestBuildStoryVoicesSummaryPrioritizesAllFollowedOverCuratedUnfollowed(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewSocialService(d, nil, nil, false)
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

	execSeed(t, d, `INSERT INTO social_sources (platform, account_id, handle, config_json, enabled) VALUES ('bluesky', 'did:me', 'me.bsky.social', '{"voice_scope":"follows_and_network"}', 1)`)

	rssFeed := seedFeed(t, d, "Voices Feed")
	artID := insertID(t, d, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, published_at) VALUES (?, 'v1', 'https://ex.com/v1', 'https://ex.com/v1', 'Voices Ordering Story', ?) RETURNING id`, rssFeed, db.FormatTime(now.Add(-2*time.Hour)))

	seedVoice := func(handle string, followed bool, sourceKind string, likes, quotes int, postedAt time.Time, targetArt int64) {
		t.Helper()
		fInt := 0
		if followed {
			fInt = 1
		}
		aid := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('x', ?, ?, ?) RETURNING id`, handle+"-rid", handle, fInt)
		pid := insertID(t, d, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, like_count, quote_count, source_kind, posted_at) VALUES ('x', ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			handle+"-post-"+fmt.Sprintf("%d", targetArt), aid, "https://x.com/"+handle+"/status/1",
			"Substantive technical reaction from "+handle+" about this article.", likes, quotes, sourceKind, db.FormatTime(postedAt))
		execSeed(t, d, `INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind, is_substantive) VALUES (?, ?, 'https://ex.com/v1', 'link', 1)`, pid, targetArt)
	}

	// High-engagement followed author from following must outrank 0-like followed author from mentions,
	// and both followed authors must outrank unfollowed curated and unfollowed network posts.
	seedVoice("followed-high", true, "following", 25, 3, now.Add(-30*time.Minute), artID)
	seedVoice("followed-curated", true, "mentions", 0, 0, now.Add(-10*time.Minute), artID)
	seedVoice("unfollowed-curated", false, "bookmarks", 0, 0, now.Add(-5*time.Minute), artID)
	seedVoice("unfollowed-network", false, "", 50, 0, now.Add(-2*time.Minute), artID)

	voices, err := svc.GetVoices(ctx, "article", artID, false)
	if err != nil {
		t.Fatalf("GetVoices: %v", err)
	}
	if len(voices.InlineVoices) != 4 {
		t.Fatalf("InlineVoices len = %d (%+v), want 4", len(voices.InlineVoices), voices.InlineVoices)
	}
	want := []string{"followed-high", "followed-curated", "unfollowed-curated", "unfollowed-network"}
	for i, w := range want {
		if voices.InlineVoices[i].Handle != w {
			t.Fatalf("InlineVoices[%d].Handle = %q, want %q (all=%+v)", i, voices.InlineVoices[i].Handle, w, voices.InlineVoices)
		}
	}

	// Tie-breaking among equal-engagement followed voices uses PostedAt rather than curated sourceKind.
	artTieID := insertID(t, d, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, published_at) VALUES (?, 'v2', 'https://ex.com/v2', 'https://ex.com/v2', 'Voices Tie Story', ?) RETURNING id`, rssFeed, db.FormatTime(now.Add(-2*time.Hour)))
	seedVoice("followed-older-bm", true, "bookmarks", 0, 0, now.Add(-20*time.Minute), artTieID)
	seedVoice("followed-newer-fl", true, "following", 0, 0, now.Add(-5*time.Minute), artTieID)
	tieVoices, err := svc.GetVoices(ctx, "article", artTieID, false)
	if err != nil {
		t.Fatalf("GetVoices tie: %v", err)
	}
	if len(tieVoices.InlineVoices) != 2 || tieVoices.InlineVoices[0].Handle != "followed-newer-fl" {
		t.Fatalf("tie InlineVoices = %+v, want followed-newer-fl first", tieVoices.InlineVoices)
	}
}

func TestSocialPreferredSourceKindUpgradesToMentionsAndReplies(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	queue := &socialEnqueuer{}
	now := time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)
	svc := service.NewSocialService(d, nil, queue, true).WithClock(func() time.Time { return now })

	countEmbedJobs := func() int {
		n := 0
		for _, j := range queue.snapshot() {
			if j.kind == service.JobKindSocialEmbedPost {
				n++
			}
		}
		return n
	}
	loadSourceKind := func(remoteID string) string {
		var kind string
		if err := d.QueryRow(ctx, `SELECT source_kind FROM social_posts WHERE platform = 'x' AND remote_id = ?`, remoteID).Scan(&kind); err != nil {
			t.Fatalf("load source_kind for %s: %v", remoteID, err)
		}
		return kind
	}

	// 1. Linkless reply seen first in bookmarks, then in mentions: upgrades source_kind and queues embed.
	bmPost := social.NormalizedPost{
		Platform:          "x",
		RemoteID:          "reply-bm-to-mention",
		PostURL:           "https://x.com/bmuser/status/1",
		Author:            social.NormalizedAccount{Platform: "x", RemoteID: "bm-rid", Handle: "bmuser"},
		Text:              "Substantive linkless reply to a stranger root seen first in bookmarks exceeding fifty runes.",
		IsReply:           true,
		ReplyRootRemoteID: "stranger-root-1",
		SourceKind:        "bookmarks",
		PostedAt:          now.Add(-10 * time.Minute),
	}
	if _, err := svc.IngestPosts(ctx, 0, "timeline", []social.NormalizedPost{bmPost}); err != nil {
		t.Fatalf("ingest bookmarks post: %v", err)
	}
	if got := loadSourceKind("reply-bm-to-mention"); got != "bookmarks" {
		t.Fatalf("initial source_kind = %q, want bookmarks", got)
	}
	if got := countEmbedJobs(); got != 0 {
		t.Fatalf("embed jobs after bookmarks reply = %d, want 0", got)
	}

	bmPost.SourceKind = "mentions"
	if _, err := svc.IngestPosts(ctx, 0, "timeline", []social.NormalizedPost{bmPost}); err != nil {
		t.Fatalf("ingest mentions post: %v", err)
	}
	if got := loadSourceKind("reply-bm-to-mention"); got != "mentions" {
		t.Fatalf("upgraded source_kind = %q, want mentions", got)
	}
	if got := countEmbedJobs(); got != 1 {
		t.Fatalf("embed jobs after mentions upgrade = %d, want 1", got)
	}

	// Re-ingesting as following/bookmarks/search never downgrades mentions.
	for _, lower := range []string{"following", "bookmarks", "search"} {
		bmPost.SourceKind = lower
		if _, err := svc.IngestPosts(ctx, 0, "timeline", []social.NormalizedPost{bmPost}); err != nil {
			t.Fatalf("re-ingest %s: %v", lower, err)
		}
		if got := loadSourceKind("reply-bm-to-mention"); got != "mentions" {
			t.Fatalf("source_kind downgraded to %q on %s, want mentions", got, lower)
		}
	}

	// 2. Linkless reply seen first in following, then in replies: upgrades source_kind and queues embed.
	execSeed(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('x', 'fl-rid', 'fluser', 1)`)
	flPost := social.NormalizedPost{
		Platform:          "x",
		RemoteID:          "reply-follow-to-replies",
		PostURL:           "https://x.com/fluser/status/2",
		Author:            social.NormalizedAccount{Platform: "x", RemoteID: "fl-rid", Handle: "fluser"},
		Text:              "Substantive linkless reply to a stranger root seen first in following exceeding fifty runes.",
		IsReply:           true,
		ReplyRootRemoteID: "stranger-root-2",
		SourceKind:        "following",
		PostedAt:          now.Add(-5 * time.Minute),
	}
	if _, err := svc.IngestPosts(ctx, 0, "timeline", []social.NormalizedPost{flPost}); err != nil {
		t.Fatalf("ingest following post: %v", err)
	}
	if got := loadSourceKind("reply-follow-to-replies"); got != "following" {
		t.Fatalf("initial following source_kind = %q, want following", got)
	}
	if got := countEmbedJobs(); got != 1 {
		t.Fatalf("embed jobs after following reply = %d, want 1", got)
	}

	flPost.SourceKind = "replies"
	if _, err := svc.IngestPosts(ctx, 0, "timeline", []social.NormalizedPost{flPost}); err != nil {
		t.Fatalf("ingest replies post: %v", err)
	}
	if got := loadSourceKind("reply-follow-to-replies"); got != "replies" {
		t.Fatalf("upgraded following->replies source_kind = %q, want replies", got)
	}
	if got := countEmbedJobs(); got != 2 {
		t.Fatalf("embed jobs after replies upgrade = %d, want 2", got)
	}
}

func TestSocialSourceFollowsCountDistinctAccounts(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	svc := service.NewSocialService(d, nil, nil, false)

	srcID := insertID(t, d, `INSERT INTO social_sources (platform, account_id, handle, auth_mode, enabled) VALUES ('feedback', 'https://fb.example', 'Feedback', 'token', 1) RETURNING id`)
	acct1 := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('x', 'x-1', 'one', 1) RETURNING id`)
	acct2 := insertID(t, d, `INSERT INTO social_accounts (platform, remote_id, handle, is_followed) VALUES ('threads', 'th-2', 'two', 1) RETURNING id`)
	nowStr := db.Now()
	execSeed(t, d, `INSERT INTO social_follows (source_id, source_key, account_id, synced_at) VALUES (?, 'x/following', ?, ?), (?, 'x/list-eng', ?, ?), (?, 'threads/following', ?, ?)`,
		srcID, acct1, nowStr, srcID, acct1, nowStr, srcID, acct2, nowStr)

	sources, _, err := svc.ListSources(ctx)
	if err != nil {
		t.Fatalf("ListSources: %v", err)
	}
	if len(sources) != 1 || sources[0].FollowsCount != 2 {
		t.Fatalf("FollowsCount = %d (sources=%+v), want 2 distinct accounts", sources[0].FollowsCount, sources)
	}
}

func TestSocialFeedbackReingestSkipsAlreadyEmbeddedPostAfterJobCleanup(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	const (
		fbTok      = "fb-embed-cleanup-tok"
		embedModel = "test-embed-v1"
	)

	var (
		mu       sync.Mutex
		etag     = `"v1"`
		items    []map[string]any
		postedAt = db.FormatTime(now.Add(-2 * time.Hour))
	)
	embeddedItem := map[string]any{
		"id":             "https://x.com/alice/status/101",
		"url":            "https://x.com/alice/status/101",
		"content_text":   "This linkless feedback post is definitely longer than fifty runes and already embedded.",
		"date_published": postedAt,
		"authors":        []map[string]any{{"name": "Alice"}},
		"_feedback": map[string]any{
			"platform":      "x",
			"remote_id":     "101",
			"source_kind":   "following",
			"author_id":     "alice-id",
			"author_handle": "alice",
			"author_name":   "Alice",
		},
	}
	unembeddedItem := map[string]any{
		"id":             "https://x.com/bob/status/102",
		"url":            "https://x.com/bob/status/102",
		"content_text":   "This second linkless feedback post is also longer than fifty runes and still needs embedding.",
		"date_published": postedAt,
		"authors":        []map[string]any{{"name": "Bob"}},
		"_feedback": map[string]any{
			"platform":      "x",
			"remote_id":     "102",
			"source_kind":   "following",
			"author_id":     "bob-id",
			"author_handle": "bob",
			"author_name":   "Bob",
		},
	}
	otherModelItem := map[string]any{
		"id":             "https://x.com/carol/status/103",
		"url":            "https://x.com/carol/status/103",
		"content_text":   "This third linkless feedback post was embedded with an older model and should be re-embedded.",
		"date_published": postedAt,
		"authors":        []map[string]any{{"name": "Carol"}},
		"_feedback": map[string]any{
			"platform":      "x",
			"remote_id":     "103",
			"source_kind":   "following",
			"author_id":     "carol-id",
			"author_handle": "carol",
			"author_name":   "Carol",
		},
	}
	items = []map[string]any{embeddedItem, unembeddedItem, otherModelItem}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feeds/" + fbTok + "/all.opml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<opml version="2.0"><body><outline text="X" type="rss" xmlUrl="` + "http://" + r.Host + `/feeds/` + fbTok + `/x/following.json"/></body></opml>`))
		case "/feeds/" + fbTok + "/sources.json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":   1,
				"generator": "Feedback",
				"sources": []map[string]any{
					{"id": 1, "platform": "x", "kind": "following", "title": "X Following", "slug": "following", "stored_item_count": len(items)},
				},
			})
		case "/feeds/" + fbTok + "/x/following.json":
			mu.Lock()
			curETag := etag
			curItems := append([]map[string]any(nil), items...)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", curETag)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "https://jsonfeed.org/version/1.1",
				"title":   "X Following",
				"items":   curItems,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	queue := jobs.NewQueue(d)
	fbConn := social.NewFeedbackConnector(social.JSONFeedOptions{HTTPClient: srv.Client()})
	svc := service.NewSocialService(d, map[string]social.SocialConnector{"feedback": fbConn}, queue, true).
		WithEmbedModel(embedModel).
		WithClock(func() time.Time { return now })

	src, err := svc.ConnectFeedback(ctx, service.ConnectFeedbackInput{
		URL: srv.URL + "/feeds/" + fbTok + "/all.opml",
	})
	if err != nil {
		t.Fatalf("ConnectFeedback: %v", err)
	}
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("initial RunPollTimeline: %v", err)
	}

	postIDFor := func(remoteID string) int64 {
		var id int64
		if err := d.QueryRow(ctx, `SELECT id FROM social_posts WHERE platform = 'x' AND remote_id = ?`, remoteID).Scan(&id); err != nil {
			t.Fatalf("lookup social post %s: %v", remoteID, err)
		}
		return id
	}
	embeddedPostID := postIDFor("101")
	unembeddedPostID := postIDFor("102")
	otherModelPostID := postIDFor("103")

	// Mark all initial embed jobs as done >7 days ago so CleanupFinished removes them.
	oldTime := db.FormatTime(now.Add(-jobs.DoneJobMaxAge - time.Hour))
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'done', created_at = ?, run_after = ? WHERE kind = ?`,
		oldTime, oldTime, service.JobKindSocialEmbedPost); err != nil {
		t.Fatalf("age done embed jobs: %v", err)
	}

	// Only post 101 has an embedding for the configured model; post 102 has none;
	// post 103 has an embedding for a different model.
	vec := db.EncodeVector([]float32{0.5, 0.5})
	execSeed(t, d, `INSERT INTO social_post_embeddings (social_post_id, model, dims, vector, created_at) VALUES (?, ?, 2, ?, ?), (?, ?, 2, ?, ?)`,
		embeddedPostID, embedModel, vec, oldTime,
		otherModelPostID, "legacy-embed-v0", vec, oldTime)

	deleted, err := jobs.CleanupFinished(ctx, d, now, false)
	if err != nil {
		t.Fatalf("CleanupFinished: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("CleanupFinished deleted %d jobs, want 3", deleted)
	}

	// Advance the feed ETag so RunPollTimeline re-ingests the exact same unchanged posts.
	mu.Lock()
	etag = `"v2"`
	mu.Unlock()
	if err := svc.RunPollTimeline(ctx, src.ID); err != nil {
		t.Fatalf("re-ingest RunPollTimeline: %v", err)
	}

	rows, err := d.Query(ctx, `SELECT dedupe_key FROM jobs WHERE kind = ? ORDER BY dedupe_key`, service.JobKindSocialEmbedPost)
	if err != nil {
		t.Fatalf("query embed jobs: %v", err)
	}
	defer rows.Close()
	var gotKeys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan dedupe_key: %v", err)
		}
		gotKeys = append(gotKeys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate embed jobs: %v", err)
	}

	wantKeys := []string{
		fmt.Sprintf("social_embed_post:%d", unembeddedPostID),
		fmt.Sprintf("social_embed_post:%d", otherModelPostID),
	}
	if len(gotKeys) != len(wantKeys) {
		t.Fatalf("embed job keys after re-ingest = %v, want %v", gotKeys, wantKeys)
	}
	// Sort check (order by dedupe_key already orders ascending by string).
	gotSet := map[string]bool{}
	for _, k := range gotKeys {
		gotSet[k] = true
	}
	if gotSet[fmt.Sprintf("social_embed_post:%d", embeddedPostID)] {
		t.Errorf("already-embedded post %d was unexpectedly re-queued: %v", embeddedPostID, gotKeys)
	}
	for _, want := range wantKeys {
		if !gotSet[want] {
			t.Errorf("missing expected embed job %s in %v", want, gotKeys)
		}
	}
}

func TestGetVoicesEnrichesMultipleBacklinkConnectors(t *testing.T) {
	d := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	feedID := insertID(t, d, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://news.example/rss', 'News') RETURNING id`)
	artID := insertID(t, d, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, published_at) VALUES (?, 'g1', 'https://news.example/story', 'https://news.example/story', 'Multi Source Story', 'Details about the release.', ?) RETURNING id`, feedID, db.FormatTime(now))

	bskyConn := &fakeBacklinkConnector{
		platform: "bluesky",
		posts: []social.NormalizedPost{{
			Platform:     "bluesky",
			RemoteID:     "at://did:plc:b1/app.bsky.feed.post/1",
			PostURL:      "https://bsky.app/profile/b1/post/1",
			SourceKind:   "backlink",
			Author:       social.NormalizedAccount{Platform: "bluesky", RemoteID: "did:plc:b1", Handle: "b1.bsky.social", DisplayName: "B1"},
			Text:         "Great deep dive on the new release architecture and benchmarks.",
			OutboundURLs: []social.ExtractedLink{{URL: "https://news.example/story"}},
			LikeCount:    12,
			PostedAt:     now,
		}},
		hits: 3,
	}
	hnConn := &fakeBacklinkConnector{
		platform: "hn",
		posts: []social.NormalizedPost{{
			Platform:     "hn",
			RemoteID:     "420001",
			PostURL:      "https://news.ycombinator.com/item?id=420001",
			SourceKind:   "backlink",
			Author:       social.NormalizedAccount{Platform: "hn", RemoteID: "pg", Handle: "pg", DisplayName: "pg"},
			Text:         "Multi Source Story",
			OutboundURLs: []social.ExtractedLink{{URL: "https://news.example/story"}},
			LikeCount:    88,
			ReplyCount:   24,
			PostedAt:     now,
		}},
		hits: 1,
	}

	execSeed(t, d, `INSERT INTO social_sources (platform, account_id, handle, auth_mode, enabled, config_json) VALUES ('bluesky', 'did:plc:bsky-src', 'me.bsky.social', 'app_password', 1, '{"voice_scope":"follows_and_network"}')`)
	execSeed(t, d, `INSERT INTO social_sources (platform, account_id, handle, auth_mode, enabled, config_json) VALUES ('hn', 'hn-public', 'hn', 'public', 1, '{"voice_scope":"follows_and_network"}')`)

	svc := service.NewSocialService(d, map[string]social.SocialConnector{
		"bluesky": bskyConn,
		"hn":      hnConn,
	}, nil, false)
	svc.WithClock(func() time.Time { return now })

	summary, err := svc.GetVoices(ctx, "article", artID, true)
	if err != nil {
		t.Fatalf("GetVoices: %v", err)
	}
	if bskyConn.calls != 1 || hnConn.calls != 1 {
		t.Fatalf("expected both connectors called once, got bluesky=%d hn=%d", bskyConn.calls, hnConn.calls)
	}
	if summary.TotalVoices != 4 {
		t.Fatalf("expected TotalVoices=4 (sum of per-platform max), got %d", summary.TotalVoices)
	}
	seenPlat := map[string]bool{}
	for _, v := range summary.InlineVoices {
		seenPlat[v.Platform] = true
	}
	for _, v := range summary.AlsoVoices {
		seenPlat[v.Platform] = true
	}
	if !seenPlat["bluesky"] || !seenPlat["hn"] {
		t.Fatalf("expected voices from both bluesky and hn, got platforms=%v", seenPlat)
	}
}

type fakeBacklinkConnector struct {
	platform string
	posts    []social.NormalizedPost
	hits     int
	calls    int
}

func (f *fakeBacklinkConnector) Platform() string             { return f.platform }
func (f *fakeBacklinkConnector) Capabilities() social.Capabilities { return social.Capabilities{HasBacklinks: true} }
func (f *fakeBacklinkConnector) SyncFollows(context.Context, social.SourceConfig) ([]social.NormalizedAccount, error) {
	return nil, nil
}
func (f *fakeBacklinkConnector) PollTimeline(context.Context, social.SourceConfig, string, *time.Time) (social.TimelinePage, error) {
	return social.TimelinePage{}, nil
}
func (f *fakeBacklinkConnector) SearchBacklinks(context.Context, social.SourceConfig, string, int) (social.BacklinkResult, error) {
	f.calls++
	return social.BacklinkResult{Posts: f.posts, HitsTotal: f.hits}, nil
}
