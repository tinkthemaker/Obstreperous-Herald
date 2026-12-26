package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/social"
)

const (
	JobKindSocialFollowsSync  = "social_follows_sync"
	JobKindSocialTimelinePoll = "social_timeline_poll"
	JobKindSocialBacklink     = "social_backlink_fetch"
	JobKindSocialEmbedPost    = "social_embed_post"
	JobKindSocialClusterPost  = "social_cluster_post"
)

type ConnectBlueskyInput struct {
	Handle            string `json:"handle"`
	AppPassword       string `json:"app_password"`
	VoiceScope        string `json:"voice_scope,omitempty"`
	IncludeReposts    *bool  `json:"include_reposts,omitempty"`
	IncludeReplies    *bool  `json:"include_replies,omitempty"`
	ShowInlineDesktop *bool  `json:"show_inline_desktop,omitempty"`
}

type ConnectJSONFeedInput struct {
	FeedURL           string `json:"feed_url"`
	Label             string `json:"label,omitempty"`
	TreatAsFollowed   *bool  `json:"treat_as_followed,omitempty"`
	VoiceScope        string `json:"voice_scope,omitempty"`
	IncludeReposts    *bool  `json:"include_reposts,omitempty"`
	IncludeReplies    *bool  `json:"include_replies,omitempty"`
	ShowInlineDesktop *bool  `json:"show_inline_desktop,omitempty"`
}

type SocialSourcePatch struct {
	Enabled           *bool     `json:"enabled,omitempty"`
	VoiceScope        *string   `json:"voice_scope,omitempty"`
	IncludeReposts    *bool     `json:"include_reposts,omitempty"`
	IncludeReplies    *bool     `json:"include_replies,omitempty"`
	ShowInlineDesktop *bool     `json:"show_inline_desktop,omitempty"`
	DisabledSources   *[]string `json:"disabled_sources,omitempty"`
}

type SocialIngestResult struct {
	Ingested           int `json:"ingested"`
	ArticlesCreated    int `json:"articles_created"`
	AttachmentsCreated int `json:"attachments_created"`
}

type blueskyAuthenticator interface {
	ResolveIdentity(ctx context.Context, handle string) (did, pdsURL, normHandle string, err error)
	CreateSession(ctx context.Context, pdsURL, identifier, appPassword string) (*social.BlueskyCredentials, error)
}

type jsonFeedValidator interface {
	ValidateFeed(ctx context.Context, feedURL string) (feedTitle string, err error)
}

type SocialService struct {
	db         *db.DB
	connectors map[string]social.SocialConnector
	queue      model.JobEnqueuer
	aiReady    bool
	embedModel string
	now        func() time.Time
}

func NewSocialService(d *db.DB, connectors map[string]social.SocialConnector, queue model.JobEnqueuer, aiReady bool) *SocialService {
	return &SocialService{db: d, connectors: connectors, queue: queue, aiReady: aiReady, now: func() time.Time { return time.Now().UTC() }}
}

// WithEmbedModel scopes duplicate-embed checks during ingest to embeddings
// stored for modelName. When empty, any existing embedding row suppresses
// re-enqueueing after finished jobs are cleaned up.
func (s *SocialService) WithEmbedModel(modelName string) *SocialService {
	s.embedModel = modelName
	return s
}

func (s *SocialService) HasFollows(platform string) bool {
	conn, ok := s.connectors[platform]
	return ok && conn.Capabilities().HasFollows
}

func (s *SocialService) HasBacklinks(platform string) bool {
	conn, ok := s.connectors[platform]
	return ok && conn.Capabilities().HasBacklinks
}

func (s *SocialService) WithClock(now func() time.Time) *SocialService {
	if now != nil {
		s.now = now
	}
	return s
}

func mergeSocialConfig(raw string, scope *string, reposts, replies, desktop *bool) (model.SocialSourceConfig, error) {
	cfg := model.SocialSourceConfig{VoiceScope: "follows_and_network", IncludeReposts: true, ShowInlineDesktop: true}
	if strings.TrimSpace(raw) != "" && raw != "{}" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	cfg.VoiceScope = cmp.Or(cfg.VoiceScope, "follows_and_network")
	if scope != nil {
		if *scope != "follows_only" && *scope != "follows_and_network" {
			return cfg, ErrInvalidInput
		}
		cfg.VoiceScope = *scope
	}
	for _, p := range [][2]*bool{{&cfg.IncludeReposts, reposts}, {&cfg.IncludeReplies, replies}, {&cfg.ShowInlineDesktop, desktop}} {
		if p[1] != nil {
			*p[0] = *p[1]
		}
	}
	cfg.DisabledSources = normalizeDisabledSources(cfg.DisabledSources)
	return cfg, nil
}

func (s *SocialService) withTx(ctx context.Context, fn func(*db.Tx) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func queryAll[T any](ctx context.Context, q db.Querier, query string, scan func(rowScanner) (T, error), args ...any) ([]T, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]T, 0)
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

const selectSocialSourceSQL = `SELECT ss.id, ss.platform, ss.account_id, ss.handle, ss.service_url, ss.auth_mode, ss.config_json, (SELECT COUNT(DISTINCT sf.account_id) FROM social_follows sf WHERE sf.source_id = ss.id), ss.last_post_at, ss.follows_synced_at, ss.last_synced_at, ss.last_error, ss.error_count, ss.enabled, ss.created_at, ss.updated_at FROM social_sources ss`

func scanSocialSource(row rowScanner) (model.SocialSource, error) {
	var src model.SocialSource
	var cfgJSON string
	err := row.Scan(
		&src.ID, &src.Platform, &src.AccountID, &src.Handle, &src.ServiceURL, &src.AuthMode, &cfgJSON,
		&src.FollowsCount, db.ScanNullTime(&src.LastPostAt), db.ScanNullTime(&src.FollowsSyncedAt),
		db.ScanNullTime(&src.LastSyncedAt), &src.LastError, &src.ErrorCount, &src.Enabled,
		db.ScanTime(&src.CreatedAt), db.ScanTime(&src.UpdatedAt),
	)
	if err == nil {
		src.Config, _ = mergeSocialConfig(cfgJSON, nil, nil, nil, nil)
	}
	return src, err
}

func scanSocialAccount(row rowScanner) (model.SocialAccount, error) {
	var a model.SocialAccount
	err := row.Scan(
		&a.ID, &a.Platform, &a.RemoteID, &a.Handle, &a.DisplayName,
		&a.AvatarURL, &a.ProfileURL, &a.IsFollowed, &a.Muted, &a.AffinityBias,
		db.ScanTime(&a.UpdatedAt),
	)
	return a, err
}

func (s *SocialService) ListSources(ctx context.Context) ([]model.SocialSource, []model.SocialAccount, error) {
	sources, err := queryAll(ctx, s.db, selectSocialSourceSQL+` ORDER BY ss.id ASC`, scanSocialSource)
	if err != nil {
		return nil, nil, fmt.Errorf("list social sources: %w", err)
	}
	muted, err := queryAll(ctx, s.db, `SELECT id, platform, remote_id, handle, display_name, avatar_url, profile_url, is_followed, muted, affinity_bias, updated_at FROM social_accounts WHERE muted = 1 ORDER BY lower(handle), id`, scanSocialAccount)
	return sources, muted, err
}

func (s *SocialService) ConnectBluesky(ctx context.Context, in ConnectBlueskyInput) (model.SocialSource, error) {
	handle, pw := strings.TrimSpace(in.Handle), strings.TrimSpace(in.AppPassword)
	var scopePtr *string
	if in.VoiceScope != "" {
		scopePtr = &in.VoiceScope
	}
	cfg, err := mergeSocialConfig("", scopePtr, in.IncludeReposts, in.IncludeReplies, in.ShowInlineDesktop)
	if handle == "" || pw == "" || err != nil {
		return model.SocialSource{}, ErrInvalidInput
	}
	auth, ok := s.connectors["bluesky"].(blueskyAuthenticator)
	if !ok {
		return model.SocialSource{}, ErrUnavailable
	}
	did, pdsURL, normHandle, err := auth.ResolveIdentity(ctx, handle)
	if err != nil {
		return model.SocialSource{}, fmt.Errorf("%w: resolve bluesky handle", ErrInvalidInput)
	}
	creds, err := auth.CreateSession(ctx, pdsURL, cmp.Or(normHandle, did), pw)
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "400") || strings.Contains(msg, "401") || strings.Contains(msg, "unauthorized") || strings.Contains(msg, "invalid") {
			return model.SocialSource{}, fmt.Errorf("%w: bluesky authentication failed", ErrInvalidInput)
		}
		return model.SocialSource{}, fmt.Errorf("bluesky authentication failed: %s", strings.ReplaceAll(err.Error(), pw, "[redacted]"))
	}
	key, err := social.EnsureCredentialsKey(ctx, s.db)
	if err != nil {
		return model.SocialSource{}, err
	}
	enc, err := social.EncryptJSON(key, creds)
	if err != nil {
		return model.SocialSource{}, err
	}
	cfgRaw, _ := json.Marshal(cfg)
	nowStr := db.FormatTime(s.now())

	var id int64
	if err := s.withTx(ctx, func(tx *db.Tx) error {
		if err := tx.WriteQueryRow(ctx, `INSERT INTO social_sources (platform, account_id, handle, service_url, auth_mode, credentials_enc, config_json, enabled, error_count, last_error, created_at, updated_at) VALUES ('bluesky', ?, ?, ?, 'app_password', ?, ?, 1, 0, '', ?, ?) ON CONFLICT (platform, account_id) DO UPDATE SET handle = excluded.handle, service_url = excluded.service_url, auth_mode = excluded.auth_mode, credentials_enc = excluded.credentials_enc, config_json = excluded.config_json, enabled = 1, error_count = 0, last_error = '', updated_at = excluded.updated_at RETURNING id`,
			cmp.Or(creds.DID, did), strings.ToLower(cmp.Or(creds.Handle, normHandle, strings.TrimPrefix(handle, "@"))), cmp.Or(creds.PDSURL, pdsURL), enc, string(cfgRaw), nowStr, nowStr).Scan(&id); err != nil {
			return fmt.Errorf("save bluesky source: %w", err)
		}
		_, err := s.EnsurePlatformLinkFeedTx(ctx, tx, "bluesky")
		return err
	}); err != nil {
		return model.SocialSource{}, err
	}
	if err := s.TriggerSync(ctx, id); err != nil {
		return model.SocialSource{}, err
	}
	return scanSocialSource(s.db.QueryRow(ctx, selectSocialSourceSQL+` WHERE ss.id = ?`, id))
}

func (s *SocialService) ConnectJSONFeed(ctx context.Context, in ConnectJSONFeedInput) (model.SocialSource, error) {
	feedURL := strings.TrimSpace(in.FeedURL)
	u, uerr := url.Parse(feedURL)
	var scopePtr *string
	if in.VoiceScope != "" {
		scopePtr = &in.VoiceScope
	}
	cfg, err := mergeSocialConfig("", scopePtr, in.IncludeReposts, in.IncludeReplies, in.ShowInlineDesktop)
	if uerr != nil || u.Hostname() == "" || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") || err != nil {
		return model.SocialSource{}, ErrInvalidInput
	}
	validator, ok := s.connectors["jsonfeed"].(jsonFeedValidator)
	if !ok {
		return model.SocialSource{}, ErrUnavailable
	}
	feedTitle, err := validator.ValidateFeed(ctx, feedURL)
	if err != nil {
		msg := strings.ReplaceAll(err.Error(), feedURL, social.RedactFeedURL(feedURL))
		return model.SocialSource{}, fmt.Errorf("%w: %s", ErrInvalidInput, msg)
	}

	treatAsFollowed := true
	if in.TreatAsFollowed != nil {
		treatAsFollowed = *in.TreatAsFollowed
	}
	key, err := social.EnsureCredentialsKey(ctx, s.db)
	if err != nil {
		return model.SocialSource{}, err
	}
	enc, err := social.EncryptJSON(key, social.JSONFeedCredentials{
		FeedURL:         feedURL,
		TreatAsFollowed: treatAsFollowed,
	})
	if err != nil {
		return model.SocialSource{}, err
	}

	sum := sha256.Sum256([]byte(feedURL))
	accountID := hex.EncodeToString(sum[:])
	handle := cmp.Or(strings.TrimSpace(in.Label), strings.TrimSpace(feedTitle), u.Hostname(), "JSON Feed")
	serviceURL := social.RedactFeedURL(feedURL)
	cfgRaw, _ := json.Marshal(cfg)
	nowStr := db.FormatTime(s.now())

	var id int64
	if err := s.db.WriteQueryRow(ctx, `INSERT INTO social_sources (platform, account_id, handle, service_url, auth_mode, credentials_enc, config_json, enabled, error_count, last_error, created_at, updated_at) VALUES ('jsonfeed', ?, ?, ?, 'feed_url', ?, ?, 1, 0, '', ?, ?) ON CONFLICT (platform, account_id) DO UPDATE SET handle = excluded.handle, service_url = excluded.service_url, auth_mode = excluded.auth_mode, credentials_enc = excluded.credentials_enc, config_json = excluded.config_json, enabled = 1, error_count = 0, last_error = '', updated_at = excluded.updated_at RETURNING id`,
		accountID, handle, serviceURL, enc, string(cfgRaw), nowStr, nowStr).Scan(&id); err != nil {
		return model.SocialSource{}, fmt.Errorf("save jsonfeed source: %w", err)
	}
	if !treatAsFollowed {
		if err := s.withTx(ctx, func(tx *db.Tx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM social_follows WHERE source_id = ?`, id); err != nil {
				return err
			}
			return recomputeFollowedTx(ctx, tx, db.FormatTime(s.now()), `is_followed = ?`, 1)
		}); err != nil {
			return model.SocialSource{}, fmt.Errorf("clear jsonfeed follows: %w", err)
		}
	}
	if err := s.TriggerSync(ctx, id); err != nil {
		return model.SocialSource{}, err
	}
	return scanSocialSource(s.db.QueryRow(ctx, selectSocialSourceSQL+` WHERE ss.id = ?`, id))
}

func bumpSocialTargetsTx(ctx context.Context, tx *db.Tx, nowStr string, accountIDs []int64) error {
	if len(accountIDs) == 0 {
		return nil
	}
	idsJSON := db.JSONInt64s(accountIDs)
	if _, err := tx.Exec(ctx, `
		UPDATE articles
		SET state_updated_at = ?
		WHERE id IN (
			SELECT spa.article_id
			FROM social_post_attachments spa
			JOIN social_posts sp ON sp.id = spa.social_post_id
			WHERE sp.author_id IN (SELECT value FROM json_each(?))
			  AND spa.article_id IS NOT NULL
		)`, nowStr, idsJSON); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		UPDATE story_clusters
		SET updated_at = ?
		WHERE id IN (
			SELECT spa.cluster_id
			FROM social_post_attachments spa
			JOIN social_posts sp ON sp.id = spa.social_post_id
			WHERE sp.author_id IN (SELECT value FROM json_each(?))
			  AND spa.cluster_id IS NOT NULL
		)`, nowStr, idsJSON)
	return err
}

func recomputeFollowedTx(ctx context.Context, tx *db.Tx, nowStr string, filterSQL string, args ...any) error {
	const followedExpr = `CASE WHEN EXISTS (SELECT 1 FROM social_follows sf JOIN social_sources ss ON ss.id = sf.source_id WHERE sf.account_id = social_accounts.id AND ss.enabled = 1) THEN 1 ELSE 0 END`
	rows, err := tx.WriteQuery(ctx, `UPDATE social_accounts SET is_followed = `+followedExpr+` WHERE (`+filterSQL+`) AND is_followed != `+followedExpr+` RETURNING id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var changedIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		changedIDs = append(changedIDs, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return bumpSocialTargetsTx(ctx, tx, nowStr, changedIDs)
}

func (s *SocialService) UpdateSource(ctx context.Context, id int64, patch SocialSourcePatch) (model.SocialSource, error) {
	var credKey []byte
	if patch.DisabledSources != nil {
		var err error
		if credKey, err = social.EnsureCredentialsKey(ctx, s.db); err != nil {
			return model.SocialSource{}, err
		}
	}
	if err := s.withTx(ctx, func(tx *db.Tx) error {
		var platform, cfgJSON string
		var enc []byte
		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT platform, config_json, credentials_enc, enabled FROM social_sources WHERE id = ?`, id).Scan(&platform, &cfgJSON, &enc, &enabled); errors.Is(err, db.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if patch.VoiceScope != nil && *patch.VoiceScope == "" {
			return ErrInvalidInput
		}
		cfg, err := mergeSocialConfig(cfgJSON, patch.VoiceScope, patch.IncludeReposts, patch.IncludeReplies, patch.ShowInlineDesktop)
		if err != nil {
			return err
		}

		prevDisabled := normalizeDisabledSources(cfg.DisabledSources)
		var newlyReenabled []string
		var affectedAccountIDs []int64
		if patch.DisabledSources != nil {
			nextDisabled := normalizeDisabledSources(*patch.DisabledSources)
			cfg.DisabledSources = nextDisabled
			nextSet := make(map[string]bool, len(nextDisabled))
			for _, k := range nextDisabled {
				nextSet[k] = true
			}
			for _, k := range prevDisabled {
				if !nextSet[k] {
					newlyReenabled = append(newlyReenabled, k)
				}
			}
			if len(nextDisabled) > 0 {
				keysJSON := db.JSONStrings(nextDisabled)
				affectedAccountIDs, err = queryAll(ctx, tx, `SELECT DISTINCT account_id FROM social_follows WHERE source_id = ? AND source_key IN (SELECT value FROM json_each(?))`,
					func(r rowScanner) (int64, error) {
						var aid int64
						return aid, r.Scan(&aid)
					}, id, keysJSON)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `DELETE FROM social_follows WHERE source_id = ? AND source_key IN (SELECT value FROM json_each(?))`, id, keysJSON); err != nil {
					return err
				}
			}
		}

		newEnc := enc
		if platform == "feedback" && len(newlyReenabled) > 0 && len(enc) > 0 && len(credKey) > 0 {
			var creds social.FeedbackCredentials
			if derr := social.DecryptJSON(credKey, enc, &creds); derr == nil && len(creds.SourceETags) > 0 {
				modified := false
				for _, k := range newlyReenabled {
					if _, ok := creds.SourceETags[k]; ok {
						delete(creds.SourceETags, k)
						modified = true
					}
				}
				if modified {
					if reEnc, eerr := social.EncryptJSON(credKey, creds); eerr == nil {
						newEnc = reEnc
					}
				}
			}
		}

		enabledChanged := patch.Enabled != nil && *patch.Enabled != enabled
		if patch.Enabled != nil {
			enabled = *patch.Enabled
		}
		cfgRaw, _ := json.Marshal(cfg)
		nowStr := db.FormatTime(s.now())
		if _, err := tx.Exec(ctx, `UPDATE social_sources SET enabled = ?, config_json = ?, credentials_enc = ?, updated_at = ? WHERE id = ?`, enabled, string(cfgRaw), newEnc, nowStr, id); err != nil {
			return err
		}
		if len(affectedAccountIDs) > 0 {
			if err := recomputeFollowedTx(ctx, tx, nowStr, `id IN (SELECT value FROM json_each(?))`, db.JSONInt64s(affectedAccountIDs)); err != nil {
				return err
			}
		}
		if enabledChanged {
			return recomputeFollowedTx(ctx, tx, nowStr, `id IN (SELECT account_id FROM social_follows WHERE source_id = ?)`, id)
		}
		return nil
	}); err != nil {
		return model.SocialSource{}, err
	}
	return scanSocialSource(s.db.QueryRow(ctx, selectSocialSourceSQL+` WHERE ss.id = ?`, id))
}

func (s *SocialService) DisconnectSource(ctx context.Context, id int64) error {
	return s.withTx(ctx, func(tx *db.Tx) error {
		res, err := tx.Exec(ctx, `DELETE FROM social_sources WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return recomputeFollowedTx(ctx, tx, db.FormatTime(s.now()), `is_followed = ?`, 1)
	})
}

func (s *SocialService) TriggerSync(ctx context.Context, id int64) error {
	var platform string
	err := s.db.QueryRow(ctx, `SELECT platform FROM social_sources WHERE id = ?`, id).Scan(&platform)
	if errors.Is(err, db.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if s.queue != nil {
		if conn, ok := s.connectors[platform]; !ok || conn.Capabilities().HasFollows {
			_ = s.queue.Enqueue(ctx, JobKindSocialFollowsSync, "", map[string]int64{"source_id": id})
		}
		_ = s.queue.Enqueue(ctx, JobKindSocialTimelinePoll, "", map[string]int64{"source_id": id})
	}
	return nil
}

func (s *SocialService) SetAccountMuted(ctx context.Context, accountID int64, muted bool) (model.SocialAccount, error) {
	var acct model.SocialAccount
	if err := s.withTx(ctx, func(tx *db.Tx) error {
		nowStr := db.FormatTime(s.now())
		res, err := tx.Exec(ctx, `UPDATE social_accounts SET muted = ?, updated_at = ? WHERE id = ?`,
			muted, nowStr, accountID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if err := bumpSocialTargetsTx(ctx, tx, nowStr, []int64{accountID}); err != nil {
			return err
		}
		acct, err = scanSocialAccount(tx.QueryRow(ctx, `SELECT id, platform, remote_id, handle, display_name, avatar_url, profile_url, is_followed, muted, affinity_bias, updated_at FROM social_accounts WHERE id = ?`, accountID))
		return err
	}); err != nil {
		return model.SocialAccount{}, err
	}
	return acct, nil
}

func safePublicHTTPURL(raw string) string {
	safe := feeds.SafeHTTPURL(raw)
	u, err := url.Parse(safe)
	if safe == "" || err != nil {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	ip := net.ParseIP(h)
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") ||
		(ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast())) {
		return ""
	}
	return safe
}

func (s *SocialService) IngestExternalPosts(ctx context.Context, posts []model.SocialIngestPost) (SocialIngestResult, error) {
	if len(posts) > 100 {
		return SocialIngestResult{}, ErrInvalidInput
	}
	norm := make([]social.NormalizedPost, 0, len(posts))
	hints := make(map[string]bool)
	for _, p := range posts {
		plat, rid, purl, arid, ahandle := strings.ToLower(strings.TrimSpace(p.Platform)), strings.TrimSpace(p.RemoteID), feeds.SafeHTTPURL(p.PostURL), strings.TrimSpace(p.Author.RemoteID), strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p.Author.Handle), "@"))
		if plat == "" || rid == "" || purl == "" || arid == "" || ahandle == "" {
			return SocialIngestResult{}, ErrInvalidInput
		}
		if p.Author.IsFollowed {
			hints[plat+"\x00"+arid] = true
		}
		links := make([]social.ExtractedLink, 0, len(p.OutboundURLs))
		for _, l := range p.OutboundURLs {
			links = append(links, social.ExtractedLink{URL: l.URL, Title: l.Title, Description: l.Description, ImageURL: l.ImageURL, IsQuoteLink: l.IsQuoteLink})
		}
		norm = append(norm, social.NormalizedPost{Platform: plat, RemoteID: rid, PostURL: purl, Author: social.NormalizedAccount{Platform: plat, RemoteID: arid, Handle: ahandle, DisplayName: p.Author.DisplayName, AvatarURL: p.Author.AvatarURL, ProfileURL: p.Author.ProfileURL}, Text: p.Text, QuotedText: p.QuotedText, QuotedURL: p.QuotedURL, QuotedAuthorHandle: p.QuotedAuthorHandle, ReplyRootRemoteID: p.ReplyRootRemoteID, IsReply: p.IsReply, RepostedBy: p.RepostedBy, OutboundURLs: links, LikeCount: p.LikeCount, RepostCount: p.RepostCount, ReplyCount: p.ReplyCount, QuoteCount: p.QuoteCount, PostedAt: p.PostedAt})
	}
	return s.ingestPosts(ctx, "push", norm, hints)
}

func (s *SocialService) IngestPosts(ctx context.Context, _ int64, origin string, posts []social.NormalizedPost) (SocialIngestResult, error) {
	return s.ingestPosts(ctx, origin, posts, nil)
}

type queuedSocialJob struct {
	kind, dedupeKey string
	payload         any
}

type socialIngestItem struct {
	post            social.NormalizedPost
	followSourceKey string
	promoteLinks    bool
	initialRead     bool
}

func (s *SocialService) ingestPosts(ctx context.Context, origin string, posts []social.NormalizedPost, hints map[string]bool) (SocialIngestResult, error) {
	items := make([]socialIngestItem, len(posts))
	for i, p := range posts {
		items[i] = socialIngestItem{post: p}
	}
	return s.ingestItems(ctx, 0, origin, items, hints)
}

func (s *SocialService) ingestItems(ctx context.Context, sourceID int64, origin string, items []socialIngestItem, hints map[string]bool) (SocialIngestResult, error) {
	var res SocialIngestResult
	if len(items) == 0 {
		return res, nil
	}
	var pending []queuedSocialJob
	err := s.withTx(ctx, func(tx *db.Tx) error {
		var err error
		res, pending, err = s.ingestItemsTx(ctx, tx, sourceID, origin, items, hints)
		return err
	})
	if err != nil {
		return res, err
	}
	// Enqueue after commit so SQLite's single write connection never deadlocks against the queue.
	if s.queue != nil {
		for _, j := range pending {
			_ = s.queue.Enqueue(ctx, j.kind, j.dedupeKey, j.payload)
		}
	}
	return res, nil
}

func (s *SocialService) ingestItemsTx(ctx context.Context, tx *db.Tx, sourceID int64, origin string, items []socialIngestItem, hints map[string]bool) (SocialIngestResult, []queuedSocialJob, error) {
	var res SocialIngestResult
	var pending []queuedSocialJob
	now := s.now()
	nowStr := db.FormatTime(now)
	feedIDs := make(map[string]int64)

	for _, item := range items {
		post := item.post
		plat := strings.ToLower(cmp.Or(strings.TrimSpace(post.Platform), strings.TrimSpace(post.Author.Platform)))
		handle := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(post.Author.Handle), "@"))
		followHint := hints[plat+"\x00"+post.Author.RemoteID] || item.followSourceKey != ""
		var authorID int64
		var authorFollowed, authorMuted bool
		if err := tx.WriteQueryRow(ctx, `INSERT INTO social_accounts (platform, remote_id, handle, display_name, avatar_url, profile_url, is_followed, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (platform, remote_id) DO UPDATE SET handle = CASE WHEN excluded.handle != '' THEN excluded.handle ELSE social_accounts.handle END, display_name = CASE WHEN excluded.display_name != '' THEN excluded.display_name ELSE social_accounts.display_name END, avatar_url = CASE WHEN excluded.avatar_url != '' THEN excluded.avatar_url ELSE social_accounts.avatar_url END, profile_url = CASE WHEN excluded.profile_url != '' THEN excluded.profile_url ELSE social_accounts.profile_url END, is_followed = CASE WHEN excluded.is_followed = 1 THEN 1 ELSE social_accounts.is_followed END, updated_at = excluded.updated_at RETURNING id, is_followed, muted`,
			plat, post.Author.RemoteID, handle, strings.TrimSpace(post.Author.DisplayName),
			feeds.SafeHTTPURL(post.Author.AvatarURL), feeds.SafeHTTPURL(post.Author.ProfileURL), b2i(followHint), nowStr,
		).Scan(&authorID, &authorFollowed, &authorMuted); err != nil {
			return res, nil, fmt.Errorf("upsert social account: %w", err)
		}
		if item.followSourceKey != "" && sourceID > 0 {
			if _, err := tx.Exec(ctx, `INSERT OR REPLACE INTO social_follows (source_id, source_key, account_id, synced_at) VALUES (?, ?, ?, ?)`,
				sourceID, item.followSourceKey, authorID, nowStr); err != nil {
				return res, nil, fmt.Errorf("upsert social follow: %w", err)
			}
		}

		postID, mergedReposts, err := upsertSocialPostTx(ctx, tx, plat, authorID, post, origin, now, nowStr)
		if err != nil {
			return res, nil, err
		}
		res.Ingested++
		if authorMuted {
			continue
		}

		for _, link := range post.OutboundURLs {
			safe := safePublicHTTPURL(link.URL)
			canonical := feeds.CanonicalizeURL(safe)
			if safe == "" || canonical == "" {
				continue
			}
			var artID int64
			var artTitle, artSnippet string
			err := tx.QueryRow(ctx, `SELECT a.id, a.title, substr(COALESCE(NULLIF(trim(a.content_text), ''), trim(a.extracted_text), ''), 1, 360) FROM articles a JOIN feeds f ON f.id = a.feed_id WHERE a.canonical_url = ? OR a.url IN (?, ?) ORDER BY CASE f.kind WHEN 'manual' THEN 2 WHEN 'social' THEN 1 ELSE 0 END, a.id ASC LIMIT 1`,
				canonical, canonical, safe).Scan(&artID, &artTitle, &artSnippet)

			if errors.Is(err, db.ErrNoRows) {
				eligible := authorFollowed || origin == "push" || item.promoteLinks
				if !eligible && origin == "timeline" && len(mergedReposts) > 0 {
					_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM social_accounts WHERE platform = ? AND is_followed = 1 AND muted = 0 AND handle IN (SELECT value FROM json_each(?)))`, plat, db.JSONStrings(mergedReposts)).Scan(&eligible)
				}
				if !eligible {
					continue
				}
				targetFeedID, ok := feedIDs[plat]
				if !ok {
					targetFeedID, err = s.EnsurePlatformLinkFeedTx(ctx, tx, plat)
					if err != nil {
						return res, nil, err
					}
					feedIDs[plat] = targetFeedID
				}
				var created bool
				artID, artTitle, artSnippet, created, err = promoteSocialArticleTx(ctx, tx, targetFeedID, safe, canonical, link, post.PostedAt, now, nowStr, item.initialRead)
				if err != nil {
					return res, nil, err
				}
				if created {
					res.ArticlesCreated++
					pending = append(pending, queuedSocialJob{jobs.KindHydrate, fmt.Sprintf("hydrate:%d", artID), map[string]int64{"article_id": artID}})
				}
			} else if err != nil {
				return res, nil, err
			}

			matchKind := "link"
			if link.IsQuoteLink {
				matchKind = "quote_link"
			}
			attRes, err := tx.Exec(ctx, `INSERT INTO social_post_attachments (social_post_id, article_id, cluster_id, canonical_url, match_kind, confidence, is_substantive, created_at) VALUES (?, ?, NULL, ?, ?, 1.0, ?, ?) ON CONFLICT (social_post_id, article_id) WHERE article_id IS NOT NULL DO NOTHING`,
				postID, artID, canonical, matchKind, ClassifyVoice(post.Text, artTitle, artSnippet), nowStr)
			if err != nil {
				return res, nil, fmt.Errorf("insert social attachment: %w", err)
			}
			if n, _ := attRes.RowsAffected(); n > 0 {
				res.AttachmentsCreated += int(n)
			}
		}

		eligibleEmbed := post.SourceKind != "search" && (authorFollowed || isCuratedFeedbackKind(post.SourceKind))
		if len(post.OutboundURLs) == 0 && eligibleEmbed && s.aiReady && shouldEmbedLinklessPostTx(ctx, tx, plat, authorID, post) {
			var alreadyEmbedded bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM social_post_embeddings WHERE social_post_id = ? AND (? = '' OR model = ?))`,
				postID, s.embedModel, s.embedModel).Scan(&alreadyEmbedded); err != nil {
				return res, nil, fmt.Errorf("check social post embedding: %w", err)
			}
			if !alreadyEmbedded {
				pending = append(pending, queuedSocialJob{JobKindSocialEmbedPost, fmt.Sprintf("social_embed_post:%d", postID), map[string]int64{"social_post_id": postID}})
			}
		}
	}
	return res, pending, nil
}

func sourceKindRank(k string) int {
	switch k {
	case "mentions", "replies":
		return 4
	case "following":
		return 3
	case "list", "bookmarks", "profile":
		return 2
	case "search":
		return 1
	default:
		return 0
	}
}

func preferredSourceKind(existingKind, incomingKind string) string {
	if sourceKindRank(incomingKind) > sourceKindRank(existingKind) || (existingKind == "" && incomingKind != "") {
		return incomingKind
	}
	return existingKind
}

func upsertSocialPostTx(ctx context.Context, tx *db.Tx, plat string, authorID int64, post social.NormalizedPost, origin string, now time.Time, nowStr string) (int64, []string, error) {
	var existingID int64
	var existingReposts, existingSourceKind string
	if err := tx.QueryRow(ctx, `SELECT id, reposted_by_json, source_kind FROM social_posts WHERE platform = ? AND remote_id = ?`, plat, post.RemoteID).Scan(&existingID, &existingReposts, &existingSourceKind); err != nil && !errors.Is(err, db.ErrNoRows) {
		return 0, nil, err
	}
	var merged []string
	_ = json.Unmarshal([]byte(existingReposts), &merged)
	for _, h := range post.RepostedBy {
		if norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@")); norm != "" && !slices.Contains(merged, norm) {
			merged = append(merged, norm)
		}
	}
	repostedJSON := db.JSONStrings(merged)
	quotedURL := feeds.SafeHTTPURL(post.QuotedURL)
	quotedAuthor := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(post.QuotedAuthorHandle), "@"))

	if existingID > 0 {
		nextKind := preferredSourceKind(existingSourceKind, post.SourceKind)
		_, err := tx.Exec(ctx, `UPDATE social_posts SET post_url = ?, text = ?, quoted_text = ?, quoted_url = ?, quoted_author_handle = ?, reply_root_remote_id = ?, is_reply = ?, reposted_by_json = ?, like_count = ?, repost_count = ?, reply_count = ?, quote_count = ?, source_kind = ?, fetched_at = ? WHERE id = ?`,
			feeds.SafeHTTPURL(post.PostURL), post.Text, post.QuotedText, quotedURL, quotedAuthor,
			post.ReplyRootRemoteID, post.IsReply, repostedJSON,
			post.LikeCount, post.RepostCount, post.ReplyCount, post.QuoteCount, nextKind, nowStr, existingID)
		return existingID, merged, err
	}
	var newID int64
	err := tx.WriteQueryRow(ctx, `INSERT INTO social_posts (platform, remote_id, author_id, post_url, text, quoted_text, quoted_url, quoted_author_handle, reply_root_remote_id, is_reply, reposted_by_json, like_count, repost_count, reply_count, quote_count, ingest_origin, source_kind, posted_at, fetched_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		plat, post.RemoteID, authorID, feeds.SafeHTTPURL(post.PostURL), post.Text, post.QuotedText, quotedURL, quotedAuthor, post.ReplyRootRemoteID, post.IsReply, repostedJSON, post.LikeCount, post.RepostCount, post.ReplyCount, post.QuoteCount,
		cmp.Or(origin, "timeline"), post.SourceKind, db.FormatTime(cmp.Or(post.PostedAt, now)), nowStr).Scan(&newID)
	return newID, merged, err
}

func promoteSocialArticleTx(ctx context.Context, tx *db.Tx, feedID int64, safeURL, canonical string, link social.ExtractedLink, postedAt, now time.Time, nowStr string, initialRead bool) (int64, string, string, bool, error) {
	domain := ""
	if u, err := url.Parse(safeURL); err == nil {
		domain = strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	}
	title := strings.TrimSpace(link.Title)
	titleSource := "card"
	if title == "" {
		title, titleSource = feeds.FallbackTitleForURL(canonical), "fallback"
	}
	desc := strings.TrimSpace(link.Description)
	meta := map[string]any{"title_source": titleSource, "domain": domain, "site_name": domain, "description": desc, "image_url": feeds.SafeHTTPURL(link.ImageURL)}
	for k, v := range meta {
		if v == "" {
			delete(meta, k)
		}
	}
	metaRaw, _ := json.Marshal(meta)

	var readAt any
	if initialRead {
		readAt = nowStr
	}
	var id int64
	err := tx.WriteQueryRow(ctx, `INSERT INTO articles (feed_id, guid, url, canonical_url, title, content_text, extraction_status, source_meta, published_at, fetched_at, state_updated_at) VALUES (?, ?, ?, ?, ?, ?, 'none', ?, ?, ?, ?) ON CONFLICT (feed_id, guid) DO NOTHING RETURNING id`,
		feedID, canonical, safeURL, canonical, title, desc, string(metaRaw),
		db.FormatTime(cmp.Or(postedAt, now)), nowStr, nowStr).Scan(&id)
	// Set initial read state when newly promoted from >7d initial-backfill bookmarks.
	if errors.Is(err, db.ErrNoRows) {
		var existingTitle, existingSnippet string
		err = tx.QueryRow(ctx, `SELECT id, title, substr(COALESCE(NULLIF(trim(content_text), ''), trim(extracted_text), ''), 1, 360) FROM articles WHERE feed_id = ? AND guid = ?`, feedID, canonical).Scan(&id, &existingTitle, &existingSnippet)
		return id, existingTitle, existingSnippet, false, err
	}
	if err == nil && initialRead {
		if _, uerr := tx.Exec(ctx, `UPDATE articles SET is_read = 1, read_at = ? WHERE id = ?`, readAt, id); uerr != nil {
			return 0, "", "", false, uerr
		}
	}
	return id, title, desc, err == nil, err
}

func shouldEmbedLinklessPostTx(ctx context.Context, tx *db.Tx, plat string, authorID int64, post social.NormalizedPost) bool {
	cleaned := strings.TrimSpace(urlPattern.ReplaceAllString(post.Text, "") + " " + urlPattern.ReplaceAllString(post.QuotedText, ""))
	if utf8.RuneCountInString(cleaned) < 50 {
		return false
	}
	if !post.IsReply || post.SourceKind == "mentions" || post.SourceKind == "replies" {
		return true
	}
	if strings.TrimSpace(post.ReplyRootRemoteID) == "" {
		return false
	}
	var rootAuthorID int64
	var rootFollowed, rootMuted bool
	err := tx.QueryRow(ctx, `SELECT sp.author_id, sa.is_followed, sa.muted FROM social_posts sp JOIN social_accounts sa ON sa.id = sp.author_id WHERE sp.platform = ? AND sp.remote_id = ?`, plat, post.ReplyRootRemoteID).
		Scan(&rootAuthorID, &rootFollowed, &rootMuted)
	return err == nil && (rootAuthorID == authorID || (rootFollowed && !rootMuted))
}

var (
	urlPattern      = regexp.MustCompile(`https?://\S+`)
	trailingSuffix  = regexp.MustCompile(`(?i)(?:\s*\bvia\s+@[\w.-]+|\s+#[\p{L}\p{N}_-]+)+\s*$`)
	snippetStopword = map[string]bool{"the": true, "and": true, "for": true, "with": true, "that": true, "this": true, "from": true, "are": true, "was": true}
)

func ClassifyVoice(postText, articleTitle, articleSnippet string) bool {
	cleaned := urlPattern.ReplaceAllString(postText, "")
	for next := trailingSuffix.ReplaceAllString(cleaned, ""); next != cleaned; next = trailingSuffix.ReplaceAllString(cleaned, "") {
		cleaned = next
	}
	cleaned = strings.TrimFunc(cleaned, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
	if utf8.RuneCountInString(cleaned) < 24 || !strings.ContainsFunc(cleaned, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return false
	}
	return !highTokenOverlap(cleaned, articleTitle, false) && !highTokenOverlap(cleaned, articleSnippet, true)
}

func highTokenOverlap(a, b string, dropStop bool) bool {
	tok := func(s string) []string {
		var out []string
		for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if !dropStop || (!snippetStopword[w] && len(w) > 2) {
				out = append(out, w)
			}
		}
		return out
	}
	pt, tt := tok(a), tok(b)
	if len(pt) == 0 {
		return !dropStop
	}
	set := make(map[string]bool, len(tt))
	for _, t := range tt {
		set[t] = true
	}
	hits := 0
	for _, t := range pt {
		if set[t] {
			hits++
		}
	}
	return len(tt) > 0 && float64(hits)/float64(len(pt)) >= 0.8
}

func (s *SocialService) runSourceConn(ctx context.Context, sourceID int64, fn func(social.SocialConnector, social.SourceConfig, model.SocialSourceConfig, *time.Time) error) error {
	var cfg social.SourceConfig
	var cfgJSON string
	var enc []byte
	var lastPostAt *time.Time
	var enabled bool
	err := s.db.QueryRow(ctx, `
		SELECT id, platform, account_id, handle, service_url, auth_mode, credentials_enc, config_json, last_post_at, enabled
		FROM social_sources WHERE id = ?`, sourceID).
		Scan(&cfg.SourceID, &cfg.Platform, &cfg.AccountID, &cfg.Handle, &cfg.ServiceURL, &cfg.AuthMode, &enc, &cfgJSON, db.ScanNullTime(&lastPostAt), &enabled)
	if errors.Is(err, db.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil || !enabled {
		return err
	}
	sc, _ := mergeSocialConfig(cfgJSON, nil, nil, nil, nil)
	cfg.IncludeReposts, cfg.IncludeReplies = sc.IncludeReposts, sc.IncludeReplies
	if len(enc) > 0 {
		key, err := social.EnsureCredentialsKey(ctx, s.db)
		if err != nil {
			return err
		}
		var raw json.RawMessage
		if err := social.DecryptJSON(key, enc, &raw); err != nil {
			return err
		}
		cfg.Credentials = raw
		cfg.OnCredentialsUpdated = func(cbCtx context.Context, credsJSON []byte) error {
			newEnc, err := social.EncryptJSON(key, json.RawMessage(credsJSON))
			if err != nil {
				return err
			}
			_, err = s.db.Exec(cbCtx, `UPDATE social_sources SET credentials_enc = ?, updated_at = ? WHERE id = ?`, newEnc, db.FormatTime(s.now()), sourceID)
			return err
		}
	}
	conn, ok := s.connectors[cfg.Platform]
	if !ok {
		return ErrUnavailable
	}
	if err := fn(conn, cfg, sc, lastPostAt); err != nil {
		_, _ = s.db.Exec(ctx, `UPDATE social_sources SET last_error = ?, error_count = error_count + 1, updated_at = ? WHERE id = ?`, err.Error(), db.FormatTime(s.now()), sourceID)
		return err
	}
	return nil
}

func (s *SocialService) RunSyncFollows(ctx context.Context, sourceID int64) error {
	return s.runSourceConn(ctx, sourceID, func(conn social.SocialConnector, srcCfg social.SourceConfig, _ model.SocialSourceConfig, _ *time.Time) error {
		if !conn.Capabilities().HasFollows {
			return nil
		}
		follows, err := conn.SyncFollows(ctx, srcCfg)
		if err != nil {
			return err
		}
		return s.withTx(ctx, func(tx *db.Tx) error {
			nowStr := db.FormatTime(s.now())
			if _, err := tx.Exec(ctx, `DELETE FROM social_follows WHERE source_id = ?`, sourceID); err != nil {
				return err
			}
			for _, f := range follows {
				handle := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(f.Handle), "@"))
				var accountID int64
				if err := tx.WriteQueryRow(ctx, `INSERT INTO social_accounts (platform, remote_id, handle, display_name, avatar_url, profile_url, is_followed, updated_at) VALUES (?, ?, ?, ?, ?, ?, 1, ?) ON CONFLICT (platform, remote_id) DO UPDATE SET handle = CASE WHEN excluded.handle != '' THEN excluded.handle ELSE social_accounts.handle END, display_name = excluded.display_name, avatar_url = excluded.avatar_url, profile_url = excluded.profile_url, is_followed = 1, updated_at = excluded.updated_at RETURNING id`,
					srcCfg.Platform, f.RemoteID, handle, f.DisplayName,
					feeds.SafeHTTPURL(f.AvatarURL), feeds.SafeHTTPURL(f.ProfileURL), nowStr).Scan(&accountID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT OR REPLACE INTO social_follows (source_id, account_id, synced_at) VALUES (?, ?, ?)`,
					sourceID, accountID, nowStr); err != nil {
					return err
				}
			}
			if err := recomputeFollowedTx(ctx, tx, nowStr, `platform = ?`, srcCfg.Platform); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE social_sources SET follows_synced_at = ?, last_error = '', error_count = 0, updated_at = ? WHERE id = ?`, nowStr, nowStr, sourceID)
			return err
		})
	})
}

func postPlatform(p social.NormalizedPost, fallback string) string {
	return strings.ToLower(cmp.Or(strings.TrimSpace(p.Platform), strings.TrimSpace(p.Author.Platform), fallback))
}

func (s *SocialService) RunPollTimeline(ctx context.Context, sourceID int64) error {
	return s.runSourceConn(ctx, sourceID, func(conn social.SocialConnector, srcCfg social.SourceConfig, sc model.SocialSourceConfig, lastPostAt *time.Time) error {
		if srcCfg.Platform == "feedback" {
			return s.runFeedbackPollTimeline(ctx, conn, srcCfg, sc)
		}
		hasFollows := conn.Capabilities().HasFollows
		treatAsFollowed := false
		if srcCfg.Platform == "jsonfeed" || !hasFollows {
			var jfCreds social.JSONFeedCredentials
			if len(srcCfg.Credentials) > 0 {
				if err := json.Unmarshal(srcCfg.Credentials, &jfCreds); err != nil {
					return fmt.Errorf("decode jsonfeed credentials: %w", err)
				}
			}
			treatAsFollowed = jfCreds.TreatAsFollowed
		}

		since := lastPostAt
		if since == nil {
			t := s.now().Add(-24 * time.Hour)
			since = &t
		}
		var pendingCreds []byte
		pollCfg := srcCfg
		if srcCfg.OnCredentialsUpdated != nil {
			pollCfg.OnCredentialsUpdated = func(_ context.Context, raw []byte) error {
				pendingCreds = append([]byte(nil), raw...)
				return nil
			}
		}
		page, err := conn.PollTimeline(ctx, pollCfg, "", since)
		if err != nil {
			return err
		}
		followedQuery, followedArgs := `SELECT platform, remote_id FROM social_accounts WHERE platform = ? AND is_followed = 1 AND muted = 0`, []any{srcCfg.Platform}
		if !hasFollows {
			followedQuery, followedArgs = `SELECT platform, remote_id FROM social_accounts WHERE is_followed = 1 AND muted = 0`, nil
		}
		followedList, err := queryAll(ctx, s.db, followedQuery, func(r rowScanner) (string, error) {
			var plat, rid string
			if err := r.Scan(&plat, &rid); err != nil {
				return "", err
			}
			return strings.ToLower(plat) + "\x00" + rid, nil
		}, followedArgs...)
		if err != nil {
			return err
		}
		followed := make(map[string]bool, len(followedList))
		for _, r := range followedList {
			followed[r] = true
		}
		batchAuthors := make(map[string]string, len(page.Posts))
		replyFollowed := followed
		if !hasFollows && treatAsFollowed {
			replyFollowed = make(map[string]bool, len(followed)+len(page.Posts))
			for k, v := range followed {
				replyFollowed[k] = v
			}
		}
		for _, p := range page.Posts {
			plat := postPlatform(p, srcCfg.Platform)
			batchAuthors[plat+"\x00"+p.RemoteID] = p.Author.RemoteID
			if !hasFollows && treatAsFollowed {
				replyFollowed[plat+"\x00"+p.Author.RemoteID] = true
			}
		}
		filtered := make([]social.NormalizedPost, 0, len(page.Posts))
		for _, p := range page.Posts {
			plat := postPlatform(p, srcCfg.Platform)
			if !sc.IncludeReposts && len(p.RepostedBy) > 0 && (!hasFollows || !followed[plat+"\x00"+p.Author.RemoteID]) {
				continue
			}
			if !sc.IncludeReplies && p.IsReply && !isFollowedReply(ctx, s.db, plat, p, batchAuthors, replyFollowed) {
				continue
			}
			filtered = append(filtered, p)
		}
		var hints map[string]bool
		if !hasFollows && treatAsFollowed {
			hints = make(map[string]bool, len(filtered))
			for _, p := range filtered {
				plat := postPlatform(p, srcCfg.Platform)
				hints[plat+"\x00"+p.Author.RemoteID] = true
			}
		}
		if _, err := s.ingestPosts(ctx, "timeline", filtered, hints); err != nil {
			return err
		}
		if !hasFollows && treatAsFollowed && len(filtered) > 0 {
			if err := s.linkSourceFollows(ctx, sourceID, srcCfg.Platform, filtered); err != nil {
				return err
			}
		}
		if len(pendingCreds) > 0 && srcCfg.OnCredentialsUpdated != nil {
			if err := srcCfg.OnCredentialsUpdated(ctx, pendingCreds); err != nil {
				return err
			}
		}
		newest := lastPostAt
		if page.NewestAt != nil && (newest == nil || page.NewestAt.After(*newest)) {
			newest = page.NewestAt
		}
		nowStr := db.FormatTime(s.now())
		_, err = s.db.Exec(ctx, `UPDATE social_sources SET last_post_at = COALESCE(?, last_post_at), last_synced_at = ?, last_error = '', error_count = 0, updated_at = ? WHERE id = ?`,
			db.FormatNullTime(newest), nowStr, nowStr, sourceID)
		return err
	})
}

func (s *SocialService) linkSourceFollows(ctx context.Context, sourceID int64, fallbackPlatform string, posts []social.NormalizedPost) error {
	type acctKey struct {
		plat, remoteID string
	}
	seen := make(map[acctKey]bool, len(posts))
	keys := make([]acctKey, 0, len(posts))
	for _, p := range posts {
		k := acctKey{plat: postPlatform(p, fallbackPlatform), remoteID: p.Author.RemoteID}
		if k.remoteID != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return s.withTx(ctx, func(tx *db.Tx) error {
		nowStr := db.FormatTime(s.now())
		for _, k := range keys {
			var accountID int64
			if err := tx.QueryRow(ctx, `SELECT id FROM social_accounts WHERE platform = ? AND remote_id = ?`, k.plat, k.remoteID).Scan(&accountID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT OR REPLACE INTO social_follows (source_id, account_id, synced_at) VALUES (?, ?, ?)`, sourceID, accountID, nowStr); err != nil {
				return err
			}
		}
		return nil
	})
}

func isFollowedReply(ctx context.Context, q db.Querier, plat string, p social.NormalizedPost, batchAuthors map[string]string, followed map[string]bool) bool {
	if p.ReplyRootRemoteID == "" {
		return false
	}
	rootAuthor, inBatch := batchAuthors[plat+"\x00"+p.ReplyRootRemoteID]
	if strings.HasPrefix(p.ReplyRootRemoteID, "at://"+p.Author.RemoteID+"/") ||
		(inBatch && (rootAuthor == p.Author.RemoteID || followed[plat+"\x00"+rootAuthor])) {
		return true
	}
	var ok bool
	_ = q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM social_posts sp JOIN social_accounts sa ON sa.id = sp.author_id
			WHERE sp.platform = ? AND sp.remote_id = ? AND (sa.remote_id = ? OR (sa.is_followed = 1 AND sa.muted = 0))
		)`, plat, p.ReplyRootRemoteID, p.Author.RemoteID).Scan(&ok)
	return ok
}

type backlinkSource struct {
	id       int64
	platform string
}

func (s *SocialService) findBacklinkSources(ctx context.Context) ([]backlinkSource, bool, error) {
	type srcRow struct {
		id         int64
		plat, json string
	}
	rows, err := queryAll(ctx, s.db, `SELECT id, platform, config_json FROM social_sources WHERE enabled = 1 ORDER BY id ASC`, func(r rowScanner) (srcRow, error) {
		var x srcRow
		return x, r.Scan(&x.id, &x.plat, &x.json)
	})
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, true, nil
	}
	var sources []backlinkSource
	seenPlat := make(map[string]bool)
	var hasBacklinkSource, allowBacklinkNetwork, allowOtherNetwork bool
	for _, r := range rows {
		cfg, _ := mergeSocialConfig(r.json, nil, nil, nil, nil)
		conn, hasConn := s.connectors[r.plat]
		isBacklinkCapable := r.plat == "bluesky" || (hasConn && conn.Capabilities().HasBacklinks)
		if isBacklinkCapable {
			hasBacklinkSource = true
			if cfg.VoiceScope == "follows_and_network" {
				allowBacklinkNetwork = true
				if hasConn && conn.Capabilities().HasBacklinks && !seenPlat[r.plat] {
					seenPlat[r.plat] = true
					sources = append(sources, backlinkSource{id: r.id, platform: r.plat})
				}
			}
		} else if cfg.VoiceScope == "follows_and_network" {
			allowOtherNetwork = true
		}
	}
	if hasBacklinkSource {
		return sources, allowBacklinkNetwork, nil
	}
	return nil, allowOtherNetwork, nil
}

func (s *SocialService) runBacklinkFetchOne(ctx context.Context, src backlinkSource, canonical string) error {
	now := s.now()
	var expiresAt time.Time
	if s.db.QueryRow(ctx, `SELECT expires_at FROM social_backlink_cache WHERE platform = ? AND canonical_url = ?`, src.platform, canonical).
		Scan(db.ScanTime(&expiresAt)) == nil && expiresAt.After(now) {
		return nil
	}
	return s.runSourceConn(ctx, src.id, func(conn social.SocialConnector, srcCfg social.SourceConfig, _ model.SocialSourceConfig, _ *time.Time) error {
		res, err := conn.SearchBacklinks(ctx, srcCfg, canonical, 25)
		nowStr := db.FormatTime(now)
		if err != nil {
			_, _ = s.db.Exec(ctx, `INSERT INTO social_backlink_cache (platform, canonical_url, hits_total, fetched_at, expires_at, last_error) VALUES (?, ?, 0, ?, ?, ?) ON CONFLICT (platform, canonical_url) DO UPDATE SET fetched_at = excluded.fetched_at, expires_at = excluded.expires_at, last_error = excluded.last_error`,
				src.platform, canonical, nowStr, db.FormatTime(now.Add(10*time.Minute)), err.Error())
			return err
		}
		if _, err := s.IngestPosts(ctx, src.id, "backlink", res.Posts); err != nil {
			return err
		}
		if err := s.attachVariantBacklinks(ctx, src.platform, canonical, res.Posts, nowStr); err != nil {
			return err
		}
		ttl := 45 * time.Minute
		var minPub *time.Time
		if _ = s.db.QueryRow(ctx, `SELECT MIN(published_at) FROM articles WHERE canonical_url = ? OR url = ?`, canonical, canonical).Scan(db.ScanNullTime(&minPub)); minPub != nil && now.Sub(*minPub) >= 72*time.Hour {
			ttl = 24 * time.Hour
		}
		_, err = s.db.Exec(ctx, `INSERT INTO social_backlink_cache (platform, canonical_url, hits_total, fetched_at, expires_at, last_error) VALUES (?, ?, ?, ?, ?, '') ON CONFLICT (platform, canonical_url) DO UPDATE SET hits_total = excluded.hits_total, fetched_at = excluded.fetched_at, expires_at = excluded.expires_at, last_error = ''`,
			src.platform, canonical, res.HitsTotal, nowStr, db.FormatTime(now.Add(ttl)))
		return err
	})
}

func (s *SocialService) RunBacklinkFetch(ctx context.Context, canonicalURL string) error {
	canonical := feeds.CanonicalizeURL(safePublicHTTPURL(canonicalURL))
	if canonical == "" {
		return ErrInvalidInput
	}
	sources, _, err := s.findBacklinkSources(ctx)
	if err != nil || len(sources) == 0 {
		return err
	}
	var errs []error
	for _, src := range sources {
		if err := s.runBacklinkFetchOne(ctx, src, canonical); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *SocialService) RunBacklinkFetchPlatform(ctx context.Context, canonicalURL, platform string) error {
	plat := strings.TrimSpace(platform)
	if plat == "" {
		return s.RunBacklinkFetch(ctx, canonicalURL)
	}
	canonical := feeds.CanonicalizeURL(safePublicHTTPURL(canonicalURL))
	if canonical == "" {
		return ErrInvalidInput
	}
	sources, _, err := s.findBacklinkSources(ctx)
	if err != nil {
		return err
	}
	for _, src := range sources {
		if src.platform == plat {
			return s.runBacklinkFetchOne(ctx, src, canonical)
		}
	}
	return nil
}

func (s *SocialService) attachVariantBacklinks(ctx context.Context, platform, canonical string, posts []social.NormalizedPost, nowStr string) error {
	if len(posts) == 0 {
		return nil
	}
	type artRef struct {
		id             int64
		title, snippet string
	}
	arts, err := queryAll(ctx, s.db, `SELECT id, title, substr(COALESCE(NULLIF(trim(content_text), ''), trim(extracted_text), ''), 1, 360) FROM articles WHERE canonical_url = ? OR url = ?`, func(r rowScanner) (artRef, error) {
		var a artRef
		return a, r.Scan(&a.id, &a.title, &a.snippet)
	}, canonical, canonical)
	if err != nil || len(arts) == 0 {
		return err
	}
	for _, p := range posts {
		var postID int64
		var muted bool
		if err := s.db.QueryRow(ctx, `SELECT sp.id, sa.muted FROM social_posts sp JOIN social_accounts sa ON sa.id = sp.author_id WHERE sp.platform = ? AND sp.remote_id = ?`, platform, p.RemoteID).Scan(&postID, &muted); err != nil || muted {
			continue
		}
		for _, ar := range arts {
			if _, err := s.db.Exec(ctx, `INSERT INTO social_post_attachments (social_post_id, article_id, cluster_id, canonical_url, match_kind, confidence, is_substantive, created_at) VALUES (?, ?, NULL, ?, 'link', 1.0, ?, ?) ON CONFLICT (social_post_id, article_id) WHERE article_id IS NOT NULL DO NOTHING`,
				postID, ar.id, canonical, ClassifyVoice(p.Text, ar.title, ar.snippet), nowStr); err != nil {
				return err
			}
		}
	}
	return nil
}

type voiceAttachmentRow struct {
	itemKind      string
	targetID      int64
	sourceKind    string
	voice         model.SocialVoice
	isSubstantive bool
	cachedHits    int
}

const voiceColsSQL = `sp.id, sp.author_id, sp.platform, sp.remote_id, sp.post_url, sp.source_kind, sa.handle, sa.display_name, sa.avatar_url, sa.profile_url, sa.is_followed, sp.text, sp.quoted_text, sp.quoted_url, sp.quoted_author_handle, sp.reposted_by_json, spa.match_kind, spa.is_substantive, sp.like_count, sp.repost_count, sp.reply_count, sp.quote_count, sp.posted_at`

func scanVoiceRow(rows rowScanner) (voiceAttachmentRow, error) {
	var r voiceAttachmentRow
	err := rows.Scan(
		&r.itemKind, &r.targetID,
		&r.voice.PostID, &r.voice.AccountID, &r.voice.Platform, &r.voice.RemoteID, &r.voice.PostURL,
		&r.sourceKind,
		&r.voice.Handle, &r.voice.DisplayName, &r.voice.AvatarURL, &r.voice.ProfileURL, &r.voice.IsFollowed,
		&r.voice.Text, &r.voice.QuotedText, &r.voice.QuotedURL, &r.voice.QuotedAuthorHandle,
		db.ScanStringSlice(&r.voice.RepostedBy), &r.voice.MatchKind, &r.isSubstantive,
		&r.voice.LikeCount, &r.voice.RepostCount, &r.voice.ReplyCount, &r.voice.QuoteCount,
		db.ScanTime(&r.voice.PostedAt), &r.cachedHits,
	)
	return r, err
}

func (s *SocialService) allowNetworkVoices(ctx context.Context) (bool, bool, error) {
	sources, allowNetwork, err := s.findBacklinkSources(ctx)
	return len(sources) > 0, allowNetwork, err
}

func (s *SocialService) GetVoices(ctx context.Context, kind string, id int64, refresh bool) (*model.StoryVoicesSummary, error) {
	if (kind != "cluster" && kind != "article") || id <= 0 {
		return nil, ErrInvalidInput
	}
	tbl := map[string]string{"cluster": "story_clusters", "article": "articles"}[kind]
	var exists bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+tbl+` WHERE id = ?)`, id).Scan(&exists); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrNotFound
	}
	hasBacklinkSources, allowNetwork, err := s.allowNetworkVoices(ctx)
	if err != nil {
		return nil, err
	}
	urls, err := s.targetCanonicalURLs(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	if allowNetwork && hasBacklinkSources {
		for _, u := range urls {
			if refresh {
				_, _ = s.db.Exec(ctx, `DELETE FROM social_backlink_cache WHERE canonical_url = ?`, u)
			}
			_ = s.RunBacklinkFetch(ctx, u)
		}
	}
	var hitsTotal int
	var fetchedAt *time.Time
	if allowNetwork && len(urls) > 0 {
		_ = s.db.QueryRow(ctx, `SELECT COALESCE(SUM(max_hits), 0), MAX(last_fetched) FROM (SELECT MAX(hits_total) AS max_hits, MAX(fetched_at) AS last_fetched FROM social_backlink_cache WHERE canonical_url IN (SELECT value FROM json_each(?)) GROUP BY platform)`,
			db.JSONStrings(urls)).Scan(&hitsTotal, db.ScanNullTime(&fetchedAt))
	}
	cond, args := `spa.article_id = ?`, []any{kind, id, id}
	if kind == "cluster" {
		cond, args = `(spa.cluster_id = ? OR spa.article_id IN (SELECT article_id FROM story_cluster_articles WHERE cluster_id = ?))`, []any{kind, id, id, id}
	}
	loaded, err := queryAll(ctx, s.db, `SELECT ?, ?, `+voiceColsSQL+`, 0 FROM social_post_attachments spa JOIN social_posts sp ON sp.id = spa.social_post_id JOIN social_accounts sa ON sa.id = sp.author_id WHERE sa.muted = 0 AND `+cond, scanVoiceRow, args...)
	if err != nil {
		return nil, err
	}
	summary := buildStoryVoicesSummary(loaded, allowNetwork, hitsTotal, fetchedAt, -1, -1)
	return &summary, nil
}

func (s *SocialService) LoadVoicesForStreamItems(ctx context.Context, items []model.StreamItem) error {
	var cIDs, aIDs []int64
	for _, it := range items {
		if it.Kind == "cluster" {
			cIDs = append(cIDs, it.ID)
		} else if it.Kind == "article" {
			aIDs = append(aIDs, it.ID)
		}
	}
	if len(cIDs) == 0 && len(aIDs) == 0 {
		return nil
	}
	_, allowNetwork, err := s.allowNetworkVoices(ctx)
	if err != nil {
		return err
	}
	cJSON, aJSON := db.JSONInt64s(cIDs), db.JSONInt64s(aIDs)
	loaded, err := queryAll(ctx, s.db, `
		SELECT 'cluster', COALESCE(spa.cluster_id, sca.cluster_id), `+voiceColsSQL+`, COALESCE(sbc.hits_total, 0) FROM social_post_attachments spa JOIN social_posts sp ON sp.id = spa.social_post_id JOIN social_accounts sa ON sa.id = sp.author_id LEFT JOIN story_cluster_articles sca ON sca.article_id = spa.article_id LEFT JOIN social_backlink_cache sbc ON sbc.platform = sp.platform AND sbc.canonical_url = spa.canonical_url WHERE sa.muted = 0 AND (spa.cluster_id IN (SELECT value FROM json_each(?)) OR sca.cluster_id IN (SELECT value FROM json_each(?)))
		UNION ALL
		SELECT 'article', spa.article_id, `+voiceColsSQL+`, COALESCE(sbc.hits_total, 0) FROM social_post_attachments spa JOIN social_posts sp ON sp.id = spa.social_post_id JOIN social_accounts sa ON sa.id = sp.author_id LEFT JOIN social_backlink_cache sbc ON sbc.platform = sp.platform AND sbc.canonical_url = spa.canonical_url WHERE sa.muted = 0 AND spa.article_id IN (SELECT value FROM json_each(?))`, scanVoiceRow, cJSON, cJSON, aJSON)
	if err != nil {
		return fmt.Errorf("load stream voices: %w", err)
	}
	grouped := make(map[string][]voiceAttachmentRow)
	for _, r := range loaded {
		k := fmt.Sprintf("%s:%d", r.itemKind, r.targetID)
		grouped[k] = append(grouped[k], r)
	}
	for i := range items {
		list := grouped[fmt.Sprintf("%s:%d", items[i].Kind, items[i].ID)]
		items[i].Voices = nil
		if len(list) == 0 {
			continue
		}
		hits := 0
		if allowNetwork {
			for _, r := range list {
				hits = max(hits, r.cachedHits)
			}
		}
		if summary := buildStoryVoicesSummary(list, allowNetwork, hits, nil, 3, 6); summary.TotalVoices > 0 {
			items[i].Voices = &summary
		}
	}
	return nil
}

func (s *SocialService) targetCanonicalURLs(ctx context.Context, kind string, id int64) ([]string, error) {
	type row struct {
		fid  int64
		c, u string
	}
	q := `SELECT 0, COALESCE(canonical_url, ''), url FROM articles WHERE id = ?`
	if kind == "cluster" {
		q = `SELECT a.feed_id, COALESCE(a.canonical_url, ''), a.url FROM story_cluster_articles sca JOIN articles a ON a.id = sca.article_id WHERE sca.cluster_id = ? ORDER BY a.published_at DESC, a.id ASC`
	}
	rows, err := queryAll(ctx, s.db, q, func(r rowScanner) (row, error) {
		var x row
		return x, r.Scan(&x.fid, &x.c, &x.u)
	}, id)
	if err != nil {
		return nil, err
	}
	seenFeed := map[int64]bool{}
	var urls []string
	for _, r := range rows {
		if cu := feeds.CanonicalizeURL(safePublicHTTPURL(cmp.Or(r.c, r.u))); !seenFeed[r.fid] && cu != "" {
			seenFeed[r.fid] = true
			urls = append(urls, cu)
			if len(urls) >= 3 || kind == "article" {
				break
			}
		}
	}
	return urls, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func buildStoryVoicesSummary(rows []voiceAttachmentRow, allowNetwork bool, cachedHits int, fetchedAt *time.Time, maxInline, maxAlso int) model.StoryVoicesSummary {
	byPost := make(map[int64]voiceAttachmentRow, len(rows))
	for _, r := range rows {
		if !allowNetwork && !r.voice.IsFollowed && !isCuratedFeedbackKind(r.sourceKind) {
			continue
		}
		if prev, ok := byPost[r.voice.PostID]; ok {
			r.isSubstantive = r.isSubstantive || prev.isSubstantive
			if prev.voice.MatchKind == "link" {
				r.voice.MatchKind = "link"
			}
		}
		byPost[r.voice.PostID] = r
	}
	uniqueAuthors, followedAuthors := map[int64]bool{}, map[int64]bool{}
	var inlineCand, rest []voiceAttachmentRow
	for _, r := range byPost {
		uniqueAuthors[r.voice.AccountID] = true
		if r.voice.IsFollowed {
			followedAuthors[r.voice.AccountID] = true
		}
		curated := isCuratedFeedbackKind(r.sourceKind)
		if r.isSubstantive && (r.voice.IsFollowed || curated || (allowNetwork && (r.voice.LikeCount >= 2 || r.voice.QuoteCount >= 1 || r.voice.ReplyCount >= 2))) {
			inlineCand = append(inlineCand, r)
		} else {
			rest = append(rest, r)
		}
	}
	t1 := func(v model.SocialVoice) float64 {
		return float64(len(v.RepostedBy)*2) + math.Log1p(float64(v.LikeCount+2*v.QuoteCount))
	}
	t2 := func(v model.SocialVoice) float64 {
		return float64(v.LikeCount + 2*v.QuoteCount + v.RepostCount)
	}
	voiceTier := func(r voiceAttachmentRow) int {
		if r.voice.IsFollowed {
			return 2
		}
		if isCuratedFeedbackKind(r.sourceKind) {
			return 1
		}
		return 0
	}
	slices.SortFunc(inlineCand, func(a, b voiceAttachmentRow) int {
		sa, sb := t2(a.voice), t2(b.voice)
		if a.voice.IsFollowed && b.voice.IsFollowed {
			sa, sb = t1(a.voice), t1(b.voice)
		}
		return cmp.Or(
			cmp.Compare(voiceTier(b), voiceTier(a)),
			cmp.Compare(sb, sa),
			b.voice.PostedAt.Compare(a.voice.PostedAt),
		)
	})
	selectedInline := map[int64]bool{}
	var inline []model.SocialVoice
	for _, r := range inlineCand {
		if selectedInline[r.voice.AccountID] || (maxInline >= 0 && len(inline) >= maxInline) {
			rest = append(rest, r)
			continue
		}
		selectedInline[r.voice.AccountID] = true
		inline = append(inline, r.voice)
	}
	slices.SortFunc(rest, func(a, b voiceAttachmentRow) int {
		return cmp.Or(cmp.Compare(b2i(b.voice.IsFollowed), b2i(a.voice.IsFollowed)), cmp.Compare(t2(b.voice), t2(a.voice)), b.voice.PostedAt.Compare(a.voice.PostedAt))
	})
	seenAlso := map[int64]bool{}
	var also []model.SocialVoiceRef
	for _, r := range rest {
		v := r.voice
		if selectedInline[v.AccountID] || seenAlso[v.AccountID] {
			continue
		}
		seenAlso[v.AccountID] = true
		also = append(also, model.SocialVoiceRef{
			AccountID: v.AccountID, Platform: v.Platform, Handle: v.Handle, DisplayName: v.DisplayName,
			AvatarURL: v.AvatarURL, ProfileURL: v.ProfileURL, PostURL: v.PostURL, IsFollowed: v.IsFollowed,
		})
		if maxAlso >= 0 && len(also) >= maxAlso {
			break
		}
	}
	return model.StoryVoicesSummary{
		TotalVoices: max(len(uniqueAuthors), cachedHits), FollowedCount: len(followedAuthors),
		InlineVoices: inline, AlsoVoices: also, FetchedAt: fetchedAt,
	}
}
