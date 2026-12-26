// Package model holds Edition's canonical domain structs and the interfaces
// that connect its independently developed subsystems. Nullable database
// columns are represented by pointer fields; timestamps use UTC.
package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// Category is a user-managed feed folder, usually imported from FreshRSS.
type Category struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	FreshRSSID *int64    `json:"freshrss_id,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// Feed is a raw subscription: RSS, Atom, JSON Feed, or a future social source.
type Feed struct {
	ID              int64      `json:"id"`
	Kind            string     `json:"kind"`
	URL             string     `json:"url"`
	Title           string     `json:"title"`
	SiteURL         string     `json:"site_url,omitempty"`
	Description     string     `json:"description,omitempty"`
	CategoryID      *int64     `json:"category_id,omitempty"`
	CategoryName    string     `json:"category_name,omitempty"`
	ETag            string     `json:"etag,omitempty"`
	LastModified    string     `json:"last_modified,omitempty"`
	PollIntervalSec int        `json:"poll_interval_sec"`
	NextPollAt      *time.Time `json:"next_poll_at,omitempty"`
	LastPolledAt    *time.Time `json:"last_polled_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	ErrorCount      int        `json:"error_count"`
	Paused          bool       `json:"paused"`
	FreshRSSID      *int64     `json:"freshrss_id,omitempty"`
	UnreadCount     int        `json:"unread_count"`
}

// Article is a single post from a feed, plus user state and derived fields.
type Article struct {
	ID                  int64           `json:"id"`
	FeedID              int64           `json:"feed_id"`
	FeedTitle           string          `json:"feed_title,omitempty"`
	FeedKind            string          `json:"feed_kind,omitempty"`
	GUID                string          `json:"guid"`
	URL                 string          `json:"url"`
	CanonicalURL        string          `json:"canonical_url,omitempty"`
	LinkedURLs          []string        `json:"linked_urls,omitempty"`
	Title               string          `json:"title"`
	Author              string          `json:"author,omitempty"`
	ContentHTML         string          `json:"content_html,omitempty"`
	ContentText         string          `json:"content_text,omitempty"`
	ExtractedHTML       string          `json:"extracted_html,omitempty"`
	ExtractedText       string          `json:"extracted_text,omitempty"`
	ExtractionStatus    string          `json:"extraction_status"`
	SourceMeta          json.RawMessage `json:"source_meta,omitempty"`
	PublishedAt         time.Time       `json:"published_at"`
	FetchedAt           time.Time       `json:"fetched_at"`
	IsRead              bool            `json:"is_read"`
	ReadAt              *time.Time      `json:"read_at,omitempty"`
	IsSaved             bool            `json:"is_saved"`
	SavedAt             *time.Time      `json:"saved_at,omitempty"`
	Note                string          `json:"note,omitempty"`
	ExtractionError     string          `json:"extraction_error,omitempty"`
	StateUpdatedAt      time.Time       `json:"state_updated_at"`
	FreshRSSID          *int64          `json:"freshrss_id,omitempty"`
	Snippet             string          `json:"snippet,omitempty"`
	PreviewHTML         string          `json:"preview_html,omitempty"`
	ImageURL            string          `json:"image_url,omitempty"`
	Topics              []TopicBadge    `json:"topics,omitempty"`
	AffinityScore       float32         `json:"affinity_score"`
	IsDimmed            bool            `json:"is_dimmed"`
	FeedbackValue       int16           `json:"feedback_value"`
	FollowedSharerCount int             `json:"followed_sharer_count,omitempty"`
	SocialLinkPlatforms []string        `json:"social_link_platforms,omitempty"`
	// SourceGroupID is the earliest article in the same story that this one
	// shares its source with, or this article's own ID when it is that one. It
	// is nil when not computed yet.
	SourceGroupID *int64 `json:"source_group_id,omitempty"`
	// SourceGroupReason says how this article matches SourceGroupID:
	// "canonical_url", "same_feed", "reprint", or "link_post".
	SourceGroupReason string `json:"source_group_reason,omitempty"`
}

// SavedMeta holds optional read-it-later metadata inside articles.source_meta.
type SavedMeta struct {
	SiteName        string   `json:"site_name,omitempty"`
	Domain          string   `json:"domain,omitempty"`
	ImageURL        string   `json:"image_url,omitempty"`
	Note            string   `json:"note,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	SavedVia        string   `json:"saved_via,omitempty"`        // "web", "shortcut", "share", "bookmarklet", "api", "cli"
	TitleSource     string   `json:"title_source,omitempty"`     // "user", "extracted", "fallback"
	ExtractionError string   `json:"extraction_error,omitempty"` // omitted/deleted when extraction succeeds
}

// TopicBadge is a compact topic label attached to an article or stream item.
type TopicBadge struct {
	ID         int64   `json:"id"`
	Slug       string  `json:"slug"`
	Name       string  `json:"name"`
	Confidence float32 `json:"confidence"`
}

// StoryCluster is a group of articles covering the same specific news event.
type StoryCluster struct {
	ID                   int64      `json:"id"`
	Headline             string     `json:"headline"`
	OverviewMD           string     `json:"overview_md,omitempty"`
	OverviewHTML         string     `json:"overview_html,omitempty"`
	FirstPublishedAt     time.Time  `json:"first_published_at"`
	LastPublishedAt      time.Time  `json:"last_published_at"`
	ArticleCount         int        `json:"article_count"`
	DistinctFeedCount    int        `json:"distinct_feed_count"`
	OverviewArticleCount int        `json:"overview_article_count"`
	OverviewUpdatedAt    *time.Time `json:"overview_updated_at,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// Topic is an auto-discovered or user-defined high-level feed shown in the sidebar.
type Topic struct {
	ID          int64     `json:"id"`
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Source      string    `json:"source"`
	Prompt      string    `json:"prompt,omitempty"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Feedback is an explicit "into this" (1) or "not into this" (-1) vote.
type Feedback struct {
	ID         int64     `json:"id"`
	TargetType string    `json:"target_type"`
	TargetID   int64     `json:"target_id"`
	Value      int16     `json:"value"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// StreamItem is one row in a reading stream: a story cluster or a standalone
// article. Kind is "cluster" or "article".
type StreamItem struct {
	Kind              string     `json:"kind"`
	ID                int64      `json:"id"`
	Headline          string     `json:"headline"`
	OverviewHTML      string     `json:"overview_html,omitempty"`
	Snippet           string     `json:"snippet,omitempty"`
	PreviewHTML       string     `json:"preview_html,omitempty"`
	ImageURL          string     `json:"image_url,omitempty"`
	PublishedAt       time.Time  `json:"published_at"`
	FeedID            int64      `json:"feed_id,omitempty"`
	FeedTitle         string     `json:"feed_title,omitempty"`
	FeedKind          string     `json:"feed_kind,omitempty"`
	URL               string     `json:"url,omitempty"`
	Author            string     `json:"author,omitempty"`
	IsRead            bool       `json:"is_read"`
	IsSaved           bool       `json:"is_saved"`
	SavedAt           *time.Time `json:"saved_at,omitempty"`
	Note              string     `json:"note,omitempty"`
	ExtractionStatus  string     `json:"extraction_status,omitempty"`
	IsDimmed          bool       `json:"is_dimmed"`
	AffinityScore     float32    `json:"affinity_score"`
	RankScore         float64    `json:"rank_score"`
	FeedbackValue     int16      `json:"feedback_value"`
	DistinctFeedCount int        `json:"distinct_feed_count"`
	// IndependentSourceCount is how many of the sources do not share text with
	// another. It is nil when not computed yet.
	IndependentSourceCount *int                `json:"independent_source_count,omitempty"`
	ArticleCount           int                 `json:"article_count"`
	Topics                 []TopicBadge        `json:"topics,omitempty"`
	Articles               []Article           `json:"articles,omitempty"`
	Voices                 *StoryVoicesSummary `json:"voices,omitempty"`
}

// StreamQuery parameterizes a reading-stream request. Scope is "all", "topic",
// "feed", or "saved"; Sort is "ranked" or "chrono"; Filter is "unread" or
// "all".
type StreamQuery struct {
	Scope   string `json:"scope"`
	ScopeID int64  `json:"scope_id,omitempty"`
	Sort    string `json:"sort"`
	Filter  string `json:"filter"`
	Query   string `json:"query,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
	Limit   int    `json:"limit"`
}

// StreamPage is one cursor-paginated page of a reading stream.
type StreamPage struct {
	Items      []StreamItem `json:"items"`
	NextCursor string       `json:"next_cursor,omitempty"`
	HasMore    bool         `json:"has_more"`
}

// EditionTopicBrief is one immutable per-topic briefing inside a dated
// Edition. TopicID is nullable so a deleted topic leaves the historical
// snapshot intact. UnreadCount, IsDimmed, and FeedbackValue are live topic
// state enriched when the edition is served.
type EditionTopicBrief struct {
	ID              int64     `json:"id"`
	EditionID       int64     `json:"edition_id"`
	TopicID         *int64    `json:"topic_id,omitempty"`
	TopicName       string    `json:"topic_name"`
	TopicSlug       string    `json:"topic_slug"`
	TopicSource     string    `json:"topic_source"`
	SortOrder       int       `json:"sort_order"`
	SummaryMD       string    `json:"summary_md"`
	SummaryHTML     string    `json:"summary_html"`
	CitedArticleIDs []int64   `json:"cited_article_ids"`
	StoryCount      int       `json:"story_count"`
	UnreadCount     int       `json:"unread_count"`
	IsDimmed        bool      `json:"is_dimmed"`
	FeedbackValue   int16     `json:"feedback_value"`
	CreatedAt       time.Time `json:"created_at"`
}

// EditionSummary is a dated Edition header without its topic briefs.
type EditionSummary struct {
	ID                 int64     `json:"id"`
	Cadence            string    `json:"cadence"`
	Title              string    `json:"title"`
	PeriodStart        time.Time `json:"period_start"`
	PeriodEnd          time.Time `json:"period_end"`
	SourceArticleCount int       `json:"source_article_count"`
	CreatedAt          time.Time `json:"created_at"`
}

// Edition is a dated Front Page briefing with its immutable topic snapshots.
type Edition struct {
	EditionSummary
	SummaryMD   string              `json:"summary_md"`
	SummaryHTML string              `json:"summary_html"`
	TopicBriefs []EditionTopicBrief `json:"topic_briefs"`
}

// LatestEditionResponse is the uniform envelope served by GET
// /api/editions/latest, including when no edition exists yet.
type LatestEditionResponse struct {
	Edition    *Edition `json:"edition"`
	Generating bool     `json:"generating"`
	AIEnabled  bool     `json:"ai_enabled"`
}

// PreviousCoverageItem is one earlier article or collapsed story cluster
// surfaced as background for a current story.
type PreviousCoverageItem struct {
	Kind        string    `json:"kind"`
	ID          int64     `json:"id"`
	ArticleID   int64     `json:"article_id"`
	Headline    string    `json:"headline"`
	FeedTitle   string    `json:"feed_title"`
	SourceCount int       `json:"source_count"`
	URL         string    `json:"url"`
	Snippet     string    `json:"snippet"`
	PublishedAt time.Time `json:"published_at"`
	IsRead      bool      `json:"is_read"`
	Confidence  float64   `json:"confidence"`
}

// PreviousCoverage is the expandable prior-coverage result for a cluster or
// article. EmbeddedCoveragePct reports archive embedding progress so the UI
// can explain partial results during backfill.
type PreviousCoverage struct {
	Items               []PreviousCoverageItem `json:"items"`
	Cached              bool                   `json:"cached"`
	EmbeddedCoveragePct int                    `json:"embedded_coverage_pct"`
}

// Values of ClusterComparison.Status and ComparisonGroup.Text.
const (
	ComparisonStatusNone     = "none"
	ComparisonStatusReady    = "ready"
	ComparisonStatusOutdated = "outdated"
	ComparisonStatusSameText = "same_text"
	ComparisonTextFull       = "full"
	ComparisonTextPartial    = "partial"
)

// Values of ClusterComparison.SingleSourceSkipped.
const (
	ComparisonSingleSourceOff         = "off"
	ComparisonSingleSourceUnavailable = "unavailable"
)

// ComparisonGroup is one independent source in a story, named by the article
// that represents it, with the articles that repeat or point to it.
type ComparisonGroup struct {
	ArticleID   int64   `json:"article_id"`
	ReprintIDs  []int64 `json:"reprint_ids"`
	LinkPostIDs []int64 `json:"link_post_ids"`
	SameFeedIDs []int64 `json:"same_feed_ids"`
	// Text is "partial" when Edition only has a summary from every source
	// that carries the article.
	Text string `json:"text"`
}

// ComparisonEvidence is a passage copied from the article that supports a
// statement.
type ComparisonEvidence struct {
	ArticleID int64  `json:"article_id"`
	Quote     string `json:"quote"`
}

// ComparisonStatement is one plain-text claim with a quote from each source
// that makes it.
type ComparisonStatement struct {
	Text     string               `json:"text"`
	Evidence []ComparisonEvidence `json:"evidence"`
}

// ComparisonConflict is a point on which sources give different facts.
type ComparisonConflict struct {
	Subject   string                `json:"subject"`
	Positions []ComparisonStatement `json:"positions"`
}

// ComparisonSource is an article whose text was compared. Truncated means only
// the start of the text Edition has was sent.
type ComparisonSource struct {
	ArticleID int64  `json:"article_id"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// ComparisonResult is a checked AI comparison. Every quote in it appears in
// the text that was compared.
type ComparisonResult struct {
	Shared       []ComparisonStatement `json:"shared"`
	SingleSource []ComparisonStatement `json:"single_source"`
	Conflicts    []ComparisonConflict  `json:"conflicts"`
	Sources      []ComparisonSource    `json:"sources"`
}

// ClusterComparison describes how a story cluster's sources relate, with the
// stored AI comparison when there is one. IndependentSourceCount is null while
// any source is still ungrouped.
type ClusterComparison struct {
	ClusterID              int64             `json:"cluster_id"`
	Status                 string            `json:"status"`
	AIAvailable            bool              `json:"ai_available"`
	IndependentSourceCount *int              `json:"independent_source_count"`
	ComparedSourceCount    int               `json:"compared_source_count"`
	Groups                 []ComparisonGroup `json:"groups"`
	Comparison             *ComparisonResult `json:"comparison"`
	// Shortened means the model only accepted half of each source's text.
	Shortened bool `json:"shortened"`
	// SingleSourceChecked is false when claims that only one source makes
	// were not checked against the others, so none are listed.
	// SingleSourceSkipped says why.
	SingleSourceChecked bool   `json:"single_source_checked"`
	SingleSourceSkipped string `json:"single_source_skipped,omitempty"`
	// NewSourceCount is how many sources joined since the comparison. It is
	// zero unless Status is "outdated".
	NewSourceCount int        `json:"new_source_count"`
	GeneratedAt    *time.Time `json:"generated_at"`
}

// AISettings are the reader's choices about AI features.
type AISettings struct {
	CheckSingleSource   bool `json:"check_single_source"`
	ComparisonTextLimit int  `json:"comparison_text_limit"`
}

// SearchQuery parameterizes a unified FTS, semantic, or hybrid search request.
type SearchQuery struct {
	Query   string `json:"query"`
	Mode    string `json:"mode,omitempty"`
	Scope   string `json:"scope,omitempty"`
	ScopeID int64  `json:"scope_id,omitempty"`
	Filter  string `json:"filter,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// SearchHit is one ranked search result. Similarity is set only when the
// article was matched by the semantic leg.
type SearchHit struct {
	Article    Article  `json:"article"`
	Score      float64  `json:"score"`
	Similarity *float64 `json:"similarity,omitempty"`
	MatchType  string   `json:"match_type"`
}

// SearchResponse is the uniform envelope served by GET /api/search.
type SearchResponse struct {
	Query             string      `json:"query"`
	Mode              string      `json:"mode"`
	EffectiveMode     string      `json:"effective_mode"`
	Scope             string      `json:"scope"`
	ScopeID           int64       `json:"scope_id,omitempty"`
	Filter            string      `json:"filter"`
	SemanticAvailable bool        `json:"semantic_available"`
	Items             []SearchHit `json:"items"`
}

// SidebarTopic is a topic row with its unread and feedback state.
type SidebarTopic struct {
	ID            int64   `json:"id"`
	Slug          string  `json:"slug"`
	Name          string  `json:"name"`
	Description   string  `json:"description"`
	Source        string  `json:"source"`
	Prompt        string  `json:"prompt,omitempty"`
	UnreadCount   int     `json:"unread_count"`
	FeedbackValue int16   `json:"feedback_value"`
	IsDimmed      bool    `json:"is_dimmed"`
	SortScore     float64 `json:"sort_score"`
}

// SidebarFeed is a raw feed row with its unread and error state.
type SidebarFeed struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	URL          string `json:"url"`
	CategoryID   *int64 `json:"category_id,omitempty"`
	CategoryName string `json:"category_name,omitempty"`
	UnreadCount  int    `json:"unread_count"`
	LastError    string `json:"last_error,omitempty"`
	ErrorCount   int    `json:"error_count"`
	Paused       bool   `json:"paused"`
}

// SidebarData is the full sidebar payload.
type SidebarData struct {
	AllUnread       int            `json:"all_unread"`
	SavedCount      int            `json:"saved_count"`
	SavedTotal      int            `json:"saved_total,omitempty"`
	SocialUnread    int            `json:"social_unread,omitempty"`
	SocialConnected bool           `json:"social_connected,omitempty"`
	Topics          []SidebarTopic `json:"topics"`
	Feeds           []SidebarFeed  `json:"feeds"`
	Categories      []Category     `json:"categories"`
}

// APIToken is hashed Bearer token metadata. The plaintext value is shown only
// once, when the token is created.
type APIToken struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
}

// User is a local Edition account. PasskeyCount is derived at read time.
type User struct {
	ID             int64     `json:"id"`
	Username       string    `json:"username"`
	DisplayName    string    `json:"display_name"`
	Role           string    `json:"role"`
	SessionVersion int       `json:"session_version"`
	PasskeyCount   int       `json:"passkey_count"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Passkey is a registered WebAuthn credential, exposed without its raw public
// key material.
type Passkey struct {
	ID             int64      `json:"id"`
	UserID         int64      `json:"user_id"`
	Name           string     `json:"name"`
	BackupEligible bool       `json:"backup_eligible"`
	BackupState    bool       `json:"backup_state"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
}

// DeviceAuthStart is the RFC 8628 device authorization response.
type DeviceAuthStart struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// DeviceAuthLookup describes a pending device code for the approval screen.
type DeviceAuthLookup struct {
	UserCode   string    `json:"user_code"`
	ClientName string    `json:"client_name"`
	Status     string    `json:"status"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// DeviceAuthToken is the API token issued once a device code is approved.
type DeviceAuthToken struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	TokenID     int64  `json:"token_id"`
	Name        string `json:"name"`
}

// SyncCluster is the compact cluster record synced into the browser's local
// IndexedDB store. Member articles live once in SyncSnapshot.Articles.
type SyncCluster struct {
	ID                     int64        `json:"id"`
	Headline               string       `json:"headline"`
	OverviewHTML           string       `json:"overview_html,omitempty"`
	ImageURL               string       `json:"image_url,omitempty"`
	PublishedAt            time.Time    `json:"published_at"`
	UpdatedAt              time.Time    `json:"updated_at"`
	IsRead                 bool         `json:"is_read"`
	IsSaved                bool         `json:"is_saved"`
	IsDimmed               bool         `json:"is_dimmed"`
	AffinityScore          float32      `json:"affinity_score"`
	FeedbackValue          int16        `json:"feedback_value"`
	DistinctFeedCount      int          `json:"distinct_feed_count"`
	IndependentSourceCount *int         `json:"independent_source_count,omitempty"`
	ArticleCount           int          `json:"article_count"`
	FollowedSharerCount    int          `json:"followed_sharer_count,omitempty"`
	Topics                 []TopicBadge `json:"topics,omitempty"`
	ArticleIDs             []int64      `json:"article_ids"`
}

// SyncSnapshot is the full or incremental delta payload returned by GET /api/sync
// to keep a PWA's local IndexedDB reading library up to date.
type SyncSnapshot struct {
	ServerTime       time.Time     `json:"server_time"`
	Full             bool          `json:"full"`
	Sidebar          *SidebarData  `json:"sidebar"`
	LatestEdition    *Edition      `json:"latest_edition,omitempty"`
	Clusters         []SyncCluster `json:"clusters"`
	ActiveClusterIDs []int64       `json:"active_cluster_ids"`
	Articles         []Article     `json:"articles"`
}

// TopicPreviewArticle is a recent article matching a draft custom topic.
type TopicPreviewArticle struct {
	ID          int64     `json:"id"`
	Title       string    `json:"title"`
	FeedTitle   string    `json:"feed_title"`
	URL         string    `json:"url"`
	Snippet     string    `json:"snippet,omitempty"`
	PublishedAt time.Time `json:"published_at"`
	Confidence  float64   `json:"confidence"`
}

// TopicPreview reports which recent articles match a draft topic name and prompt.
type TopicPreview struct {
	Matches      []TopicPreviewArticle `json:"matches"`
	ScannedCount int                   `json:"scanned_count"`
	TotalRecent  int                   `json:"total_recent"`
	LookbackDays int                   `json:"lookback_days"`
}

// DiscoveredFeed is a feed URL found by site auto-discovery.
type DiscoveredFeed struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Type  string `json:"type"`
}

// HealthStatus reports server, database, and pipeline health.
type HealthStatus struct {
	Status               string     `json:"status"`
	Version              string     `json:"version,omitempty"`
	DBOK                 bool       `json:"db_ok"`
	PendingJobs          int64      `json:"pending_jobs"`
	FailedJobs           int64      `json:"failed_jobs"`
	DelayedJobs          int64      `json:"delayed_jobs"`
	FeedCount            int64      `json:"feed_count"`
	ArticleCount         int64      `json:"article_count"`
	EmbeddedArticleCount int64      `json:"embedded_article_count"`
	LastClusterRun       *time.Time `json:"last_cluster_run,omitempty"`
}

// Job is one durable background job from the Postgres queue.
type Job struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	DedupeKey string    `json:"dedupe_key,omitempty"`
	Payload   []byte    `json:"payload"`
	Status    string    `json:"status"`
	Attempts  int       `json:"attempts"`
	RunAfter  time.Time `json:"run_after"`
	LastError string    `json:"last_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// FeedbackDiscoveredSource is redacted metadata for one source exposed by a Feedback instance.
type FeedbackDiscoveredSource struct {
	Platform        string `json:"platform"`
	Kind            string `json:"kind"`
	Title           string `json:"title"`
	Slug            string `json:"slug"`
	StoredItemCount int    `json:"stored_item_count"`
	LastError       string `json:"last_error,omitempty"`
}

// SocialSourceConfig holds per-source display and polling preferences.
type SocialSourceConfig struct {
	VoiceScope        string                     `json:"voice_scope"`
	IncludeReposts    bool                       `json:"include_reposts"`
	IncludeReplies    bool                       `json:"include_replies"`
	ShowInlineDesktop bool                       `json:"show_inline_desktop"`
	DisabledSources   []string                   `json:"disabled_sources,omitempty"`
	DiscoveredSources []FeedbackDiscoveredSource `json:"discovered_sources,omitempty"`
}

// SocialSource is a connected social account or external collector source.
type SocialSource struct {
	ID              int64              `json:"id"`
	Platform        string             `json:"platform"`
	AccountID       string             `json:"account_id"`
	Handle          string             `json:"handle"`
	ServiceURL      string             `json:"service_url,omitempty"`
	AuthMode        string             `json:"auth_mode"`
	Config          SocialSourceConfig `json:"config"`
	FollowsCount    int                `json:"follows_count"`
	LastPostAt      *time.Time         `json:"last_post_at,omitempty"`
	FollowsSyncedAt *time.Time         `json:"follows_synced_at,omitempty"`
	LastSyncedAt    *time.Time         `json:"last_synced_at,omitempty"`
	LastError       string             `json:"last_error,omitempty"`
	ErrorCount      int                `json:"error_count"`
	Enabled         bool               `json:"enabled"`
	CreatedAt       time.Time          `json:"created_at"`
	UpdatedAt       time.Time          `json:"updated_at"`
}

// SocialAccount is a normalized social author across supported platforms.
type SocialAccount struct {
	ID           int64     `json:"id"`
	Platform     string    `json:"platform"`
	RemoteID     string    `json:"remote_id"`
	Handle       string    `json:"handle"`
	DisplayName  string    `json:"display_name,omitempty"`
	AvatarURL    string    `json:"avatar_url,omitempty"`
	ProfileURL   string    `json:"profile_url,omitempty"`
	IsFollowed   bool      `json:"is_followed"`
	Muted        bool      `json:"muted"`
	AffinityBias float64   `json:"affinity_bias,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// SocialVoice is one ranked social commentary post attached to a story.
type SocialVoice struct {
	PostID             int64     `json:"post_id"`
	AccountID          int64     `json:"account_id"`
	Platform           string    `json:"platform"`
	RemoteID           string    `json:"remote_id"`
	PostURL            string    `json:"post_url"`
	Handle             string    `json:"handle"`
	DisplayName        string    `json:"display_name,omitempty"`
	AvatarURL          string    `json:"avatar_url,omitempty"`
	ProfileURL         string    `json:"profile_url,omitempty"`
	IsFollowed         bool      `json:"is_followed"`
	Text               string    `json:"text,omitempty"`
	QuotedText         string    `json:"quoted_text,omitempty"`
	QuotedURL          string    `json:"quoted_url,omitempty"`
	QuotedAuthorHandle string    `json:"quoted_author_handle,omitempty"`
	RepostedBy         []string  `json:"reposted_by,omitempty"`
	MatchKind          string    `json:"match_kind"`
	LikeCount          int       `json:"like_count"`
	RepostCount        int       `json:"repost_count"`
	ReplyCount         int       `json:"reply_count"`
	QuoteCount         int       `json:"quote_count"`
	PostedAt           time.Time `json:"posted_at"`
}

// SocialVoiceRef is a compact author attribution entry for the overflow footer.
type SocialVoiceRef struct {
	AccountID   int64  `json:"account_id"`
	Platform    string `json:"platform"`
	Handle      string `json:"handle"`
	DisplayName string `json:"display_name,omitempty"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	ProfileURL  string `json:"profile_url,omitempty"`
	PostURL     string `json:"post_url"`
	IsFollowed  bool   `json:"is_followed"`
}

// StoryVoicesSummary aggregates inline commentary and overflow attribution for a story.
type StoryVoicesSummary struct {
	TotalVoices   int              `json:"total_voices"`
	FollowedCount int              `json:"followed_count"`
	InlineVoices  []SocialVoice    `json:"inline_voices,omitempty"`
	AlsoVoices    []SocialVoiceRef `json:"also_voices,omitempty"`
	FetchedAt     *time.Time       `json:"fetched_at,omitempty"`
}

// SocialIngestLink is an outbound URL and optional link-card metadata extracted from a post.
type SocialIngestLink struct {
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	ImageURL    string `json:"image_url,omitempty"`
	IsQuoteLink bool   `json:"is_quote_link,omitempty"`
}

// SocialIngestAuthor carries author metadata on an ingested social post.
type SocialIngestAuthor struct {
	RemoteID    string `json:"remote_id"`
	Handle      string `json:"handle"`
	DisplayName string `json:"display_name,omitempty"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	ProfileURL  string `json:"profile_url,omitempty"`
	IsFollowed  bool   `json:"is_followed,omitempty"`
}

// SocialIngestPost is the provider-agnostic push payload for POST /api/social/ingest.
type SocialIngestPost struct {
	Platform           string             `json:"platform"`
	RemoteID           string             `json:"remote_id"`
	PostURL            string             `json:"post_url"`
	Author             SocialIngestAuthor `json:"author"`
	Text               string             `json:"text,omitempty"`
	QuotedText         string             `json:"quoted_text,omitempty"`
	QuotedURL          string             `json:"quoted_url,omitempty"`
	QuotedAuthorHandle string             `json:"quoted_author_handle,omitempty"`
	ReplyRootRemoteID  string             `json:"reply_root_remote_id,omitempty"`
	IsReply            bool               `json:"is_reply,omitempty"`
	RepostedBy         []string           `json:"reposted_by,omitempty"`
	OutboundURLs       []SocialIngestLink `json:"outbound_urls,omitempty"`
	LikeCount          int                `json:"like_count,omitempty"`
	RepostCount        int                `json:"repost_count,omitempty"`
	ReplyCount         int                `json:"reply_count,omitempty"`
	QuoteCount         int                `json:"quote_count,omitempty"`
	PostedAt           time.Time          `json:"posted_at"`
}

// Embedder turns texts into embedding vectors using the named model.
type Embedder interface {
	Embed(ctx context.Context, model string, texts []string) ([][]float32, error)
}

// Decider scores prompts against a shared state with a System One decision
// model. The returned map is keyed by prompt name and holds probabilities.
type Decider interface {
	Decide(ctx context.Context, model string, state string, prompts map[string]string) (map[string]float64, error)
}

// TextGenerator asks a full LLM for structured JSON written into out.
type TextGenerator interface {
	GenerateJSON(ctx context.Context, model string, instructions string, input string, out any) error
}

// TokenUsage is what a provider reported about one request. Zero means it
// reported nothing.
type TokenUsage struct {
	InputTokens int
}

// MeteredTextGenerator is a TextGenerator that also reports token usage, which
// is the only sign that a server silently cut an input that was too long.
type MeteredTextGenerator interface {
	TextGenerator
	GenerateJSONWithUsage(ctx context.Context, model string, instructions string, input string, out any) (TokenUsage, error)
}

// ErrInputTooLong marks a request the provider rejected because the input does
// not fit the model's context window.
var ErrInputTooLong = errors.New("input too long for the model")

// ErrBudgetExceeded marks a request skipped because the configured daily AI
// token budget has been reached.
var ErrBudgetExceeded = errors.New("ai daily token budget exceeded")

// JobEnqueuer adds durable jobs to the Postgres queue.
type JobEnqueuer interface {
	Enqueue(ctx context.Context, kind string, dedupeKey string, payload any) error
}

// ScoreRecomputer recomputes ranking scores for recent articles.
type ScoreRecomputer interface {
	RecomputeRecent(ctx context.Context) error
}

// FeedPollerTrigger requests an immediate poll of one feed.
type FeedPollerTrigger interface {
	PollFeedNow(ctx context.Context, feedID int64) error
}

// FeedDiscoverer finds feed URLs for a site or feed URL.
type FeedDiscoverer interface {
	Discover(ctx context.Context, rawURL string) ([]DiscoveredFeed, error)
}

// MaxOPMLBytes is the input size limit for OPML imports.
const MaxOPMLBytes = 2 << 20

// OPMLCodec imports and exports feed subscriptions as OPML.
type OPMLCodec interface {
	ImportOPML(ctx context.Context, r io.Reader) (int, error)
	ExportOPML(ctx context.Context, w io.Writer) error
}

// AIUsageTotals aggregates AI request, error, token, and latency metrics.
type AIUsageTotals struct {
	Requests       int64 `json:"requests"`
	Errors         int64 `json:"errors"`
	HTTP402        int64 `json:"http_402"`
	HTTP429        int64 `json:"http_429"`
	InputTokens    int64 `json:"input_tokens"`
	OutputTokens   int64 `json:"output_tokens"`
	TotalLatencyMs int64 `json:"total_latency_ms"`
}

// AIUsageRow is one daily aggregate row grouped by role, provider, and model.
type AIUsageRow struct {
	Day      string `json:"day"`
	Role     string `json:"role"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	AIUsageTotals
}

// AIUsageRoleSummary aggregates AI usage across the queried window per role.
type AIUsageRoleSummary struct {
	Role string `json:"role"`
	AIUsageTotals
}

// AIUsageResponse is returned by GET /api/stats/ai.
type AIUsageResponse struct {
	Days             int                  `json:"days"`
	DailyTokenBudget int64                `json:"daily_token_budget"`
	TodayTokens      int64                `json:"today_tokens"`
	Totals           AIUsageTotals        `json:"totals"`
	ByRole           []AIUsageRoleSummary `json:"by_role"`
	Daily            []AIUsageRow         `json:"daily"`
}

// FeedRule defines one deterministic pre-AI filter or routing rule evaluated
// when feed articles are ingested.
type FeedRule struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	FeedID        *int64    `json:"feed_id,omitempty"`
	Priority      int       `json:"priority"`
	Enabled       bool      `json:"enabled"`
	TitleRegex    string    `json:"title_regex,omitempty"`
	URLRegex      string    `json:"url_regex,omitempty"`
	AuthorRegex   string    `json:"author_regex,omitempty"`
	MinWords      int       `json:"min_words"`
	MaxWords      int       `json:"max_words"`
	Action        string    `json:"action"`
	ActionTopicID *int64    `json:"action_topic_id,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// RulePreviewHit is one recent article matched by a previewed FeedRule.
type RulePreviewHit struct {
	ArticleID   int64     `json:"article_id"`
	FeedID      int64     `json:"feed_id"`
	FeedTitle   string    `json:"feed_title"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Author      string    `json:"author,omitempty"`
	WordCount   int       `json:"word_count"`
	PublishedAt time.Time `json:"published_at"`
}

// RulePreviewResponse is returned by POST /api/rules/preview.
type RulePreviewResponse struct {
	Checked int              `json:"checked"`
	Matched int              `json:"matched"`
	Matches []RulePreviewHit `json:"matches"`
}

// FeedHealthSummary counts subscribed feeds by diagnostic status.
type FeedHealthSummary struct {
	Total   int `json:"total"`
	Healthy int `json:"healthy"`
	Failing int `json:"failing"`
	Stale   int `json:"stale"`
	Paused  int `json:"paused"`
}

// FeedHealthItem reports diagnostic health for one subscribed feed.
type FeedHealthItem struct {
	ID              int64      `json:"id"`
	Title           string     `json:"title"`
	URL             string     `json:"url"`
	SiteURL         string     `json:"site_url,omitempty"`
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	Paused          bool       `json:"paused"`
	ErrorCount      int        `json:"error_count"`
	LastError       string     `json:"last_error,omitempty"`
	LastPolledAt    *time.Time `json:"last_polled_at,omitempty"`
	NextPollAt      *time.Time `json:"next_poll_at,omitempty"`
	LatestArticleAt *time.Time `json:"latest_article_at,omitempty"`
	ArticleCount30d int        `json:"article_count_30d"`
	DaysSincePost   *int       `json:"days_since_post,omitempty"`
}

// FeedHealthResponse is returned by GET /api/feeds/health.
type FeedHealthResponse struct {
	StaleDays int               `json:"stale_days"`
	Summary   FeedHealthSummary `json:"summary"`
	Feeds     []FeedHealthItem  `json:"feeds"`
}

// Webhook describes one outbound signed webhook subscription. Plaintext signing
// secrets are never returned by the API.
type Webhook struct {
	ID                    int64      `json:"id"`
	Name                  string     `json:"name"`
	URL                   string     `json:"url"`
	HasSecret             bool       `json:"has_secret"`
	Events                []string   `json:"events"`
	TopicID               *int64     `json:"topic_id,omitempty"`
	MinIndependentSources int        `json:"min_independent_sources"`
	Enabled               bool       `json:"enabled"`
	LastStatus            *int       `json:"last_status,omitempty"`
	LastError             string     `json:"last_error,omitempty"`
	LastDeliveredAt       *time.Time `json:"last_delivered_at,omitempty"`
	FailureCount          int        `json:"failure_count"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

// WebhookEventPayload is the JSON body POSTed to outbound webhooks.
type WebhookEventPayload struct {
	ID         string `json:"id"`
	Event      string `json:"event"`
	OccurredAt string `json:"occurred_at"`
	Data       any    `json:"data"`
}

// AskRequest is the request body for POST /api/search/ask.
type AskRequest struct {
	Question string `json:"question"`
	Scope    string `json:"scope,omitempty"`
	ScopeID  int64  `json:"scope_id,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

// AskEvidence is one verbatim quote backing a claim in an AskResponse.
type AskEvidence struct {
	ArticleID int64  `json:"article_id"`
	Quote     string `json:"quote"`
}

// AskClaim is one quote-verified claim returned by Ask My Archive.
type AskClaim struct {
	Text     string        `json:"text"`
	Evidence []AskEvidence `json:"evidence"`
}

// AskSource describes one article cited in an AskResponse.
type AskSource struct {
	ArticleID   int64     `json:"article_id"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	FeedTitle   string    `json:"feed_title"`
	PublishedAt time.Time `json:"published_at"`
}

// AskResponse is returned by POST /api/search/ask.
type AskResponse struct {
	Question   string      `json:"question"`
	Summary    string      `json:"summary"`
	Claims     []AskClaim  `json:"claims"`
	Sources    []AskSource `json:"sources"`
	SearchMode string      `json:"search_mode"`
	Model      string      `json:"model"`
	Unverified bool        `json:"unverified"`
}
