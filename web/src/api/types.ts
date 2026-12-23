export interface Category {
  id: number
  name: string
}

export interface TopicBadge {
  id: number
  slug: string
  name: string
  confidence: number
}

export interface Article {
  id: number
  feed_id: number
  feed_title: string
  feed_kind?: string
  guid: string
  url: string
  canonical_url?: string
  linked_urls?: string[]
  preview_html?: string
  image_url?: string
  title: string
  author?: string
  content_html?: string
  content_text?: string
  extracted_html?: string
  extracted_text?: string
  extraction_status?: string
  snippet?: string
  published_at: string
  fetched_at: string
  is_read: boolean
  is_saved: boolean
  saved_at?: string | null
  note?: string
  extraction_error?: string
  is_dimmed: boolean
  affinity_score: number
  feedback_value: -1 | 0 | 1
  followed_sharer_count?: number
  topics: TopicBadge[]
  social_link_platforms?: string[]
  source_group_id?: number
  source_group_reason?: string
}

export interface StreamItem {
  kind: 'cluster' | 'article'
  id: number
  headline: string
  overview_html?: string
  preview_html?: string
  image_url?: string
  snippet?: string
  published_at: string
  feed_id?: number
  feed_title?: string
  feed_kind?: string
  url?: string
  author?: string
  is_read: boolean
  is_saved: boolean
  saved_at?: string | null
  note?: string
  extraction_status?: string
  is_dimmed: boolean
  affinity_score: number
  rank_score: number
  feedback_value: -1 | 0 | 1
  distinct_feed_count: number
  independent_source_count?: number | null
  article_count: number
  topics: TopicBadge[]
  articles: Article[]
  voices?: StoryVoicesSummary
}

export type StreamScope = 'frontpage' | 'all' | 'topic' | 'feed' | 'saved' | 'social'

export type StreamSort = 'ranked' | 'chrono'

export type StreamFilter = 'unread' | 'all'

export interface StreamPage {
  items: StreamItem[]
  next_cursor?: string
  has_more: boolean
}

export interface SidebarTopic {
  id: number
  slug: string
  name: string
  description: string
  source?: 'auto' | 'manual'
  prompt?: string
  unread_count: number
  feedback_value: -1 | 0 | 1
  is_dimmed: boolean
  sort_score: number
}

export interface TopicRecord {
  id: number
  slug: string
  name: string
  description: string
  source: 'auto' | 'manual'
  prompt?: string
  status: string
}

export interface TopicPreviewArticle {
  id: number
  title: string
  feed_title: string
  url: string
  snippet?: string
  published_at: string
  confidence: number
}

export interface TopicPreview {
  matches: TopicPreviewArticle[]
  scanned_count: number
  total_recent: number
  lookback_days: number
}

export interface SidebarFeed {
  id: number
  kind: string
  title: string
  url: string
  category_id?: number
  category_name?: string
  unread_count: number
  last_error?: string
  error_count: number
  paused: boolean
}

export interface SidebarData {
  all_unread: number
  saved_count: number
  saved_total?: number
  social_unread?: number
  social_connected?: boolean
  topics: SidebarTopic[]
  feeds: SidebarFeed[]
  categories: Category[]
}

export interface EditionTopicBrief {
  id: number
  edition_id: number
  topic_id?: number | null
  topic_name: string
  topic_slug: string
  topic_source: string
  sort_order: number
  summary_md: string
  summary_html: string
  cited_article_ids: number[]
  story_count: number
  unread_count: number
  is_dimmed: boolean
  feedback_value: -1 | 0 | 1
  created_at: string
}

export interface EditionSummary {
  id: number
  cadence: string
  title: string
  period_start: string
  period_end: string
  source_article_count: number
  created_at: string
}

export interface Edition extends EditionSummary {
  summary_md: string
  summary_html: string
  topic_briefs: EditionTopicBrief[]
}

export interface LatestEditionResponse {
  edition: Edition | null
  generating: boolean
  ai_enabled: boolean
}

export type CoverageKind = 'cluster' | 'article'

export interface PreviousCoverageItem {
  kind: CoverageKind
  id: number
  article_id: number
  headline: string
  feed_title: string
  source_count: number
  url: string
  snippet: string
  published_at: string
  is_read: boolean
  confidence: number
}

export interface PreviousCoverage {
  items: PreviousCoverageItem[]
  cached: boolean
  embedded_coverage_pct: number
}

export interface ComparisonGroup {
  article_id: number
  reprint_ids: number[]
  link_post_ids: number[]
  same_feed_ids: number[]
  text: 'full' | 'partial'
}

export interface ComparisonEvidence {
  article_id: number
  quote: string
}

/** A claim in plain text, with a quote from each source that makes it. */
export interface ComparisonStatement {
  text: string
  evidence: ComparisonEvidence[]
}

export interface ComparisonConflict {
  subject: string
  positions: ComparisonStatement[]
}

export interface ComparisonResult {
  shared: ComparisonStatement[]
  single_source: ComparisonStatement[]
  conflicts: ComparisonConflict[]
  sources: Array<{ article_id: number; text: 'full' | 'partial'; truncated: boolean }>
}

/** Copies saved by earlier versions lack the optional fields. */
export interface ClusterComparison {
  cluster_id: number
  status: 'none' | 'ready' | 'outdated' | 'same_text'
  independent_source_count: number | null
  groups: ComparisonGroup[]
  ai_available?: boolean
  compared_source_count?: number
  comparison?: ComparisonResult | null
  /** The model only accepted half of each source's text. */
  shortened?: boolean
  single_source_checked?: boolean
  /** Why claims that only one source makes are not listed. */
  single_source_skipped?: 'off' | 'unavailable'
  new_source_count?: number
  generated_at?: string | null
}

export interface AISettings {
  check_single_source: boolean
  comparison_text_limit: number
}

export interface DiscoveredFeed {
  url: string
  title: string
  type: string
}

export interface AuthStatus {
  auth_enabled: boolean
  authenticated: boolean
  setup_required?: boolean
  auth_method?: 'password' | 'passkey' | 'oidc' | ''
  username?: string
  passkey_count?: number
  passkeys_enabled?: boolean
  oidc_enabled?: boolean
  oidc_only?: boolean
  oidc_provider_name?: string
}

export interface PasskeyRecord {
  id: number
  user_id: number
  name: string
  backup_eligible: boolean
  backup_state: boolean
  created_at: string
  last_used_at?: string | null
}

export interface PasskeyChallengeResponse {
  challenge_id: string
  options: unknown
}

export interface PasskeyRegisterFinishResponse {
  passkey: PasskeyRecord
  auth: AuthStatus
}

export interface DeviceAuthLookup {
  user_code: string
  client_name: string
  status: string
  expires_at: string
}

export interface DeviceAuthDecision {
  status: 'approved' | 'denied'
  client_name: string
}

export interface HealthStatus {
  status: string
  version?: string
  db_ok: boolean
  pending_jobs: number
  failed_jobs?: number
  delayed_jobs?: number
  feed_count: number
  article_count: number
  last_cluster_run?: string
}

export interface MarkAllReadResponse {
  affected_article_ids: number[]
}

export interface MarkAllReadRequest {
  scope: StreamScope
  id?: number | null
  before_timestamp: string
  all?: boolean
}

export interface FeedbackResponse {
  target_type: 'article' | 'cluster' | 'topic'
  target_id: number
  value: -1 | 0 | 1
  is_dimmed: boolean
}

export interface ReadStateResult {
  is_read: boolean
  article_id?: number
  cluster_id?: number
  affected_article_ids?: number[]
}

export interface BulkReadResult {
  updated?: number
  affected_article_ids?: number[]
}

export interface SaveResult {
  article_id?: number
  is_saved: boolean
}

export interface APIToken {
  id: number
  name: string
  token_prefix: string
  created_at: string
  last_used_at?: string | null
}

export interface SaveUrlInput {
  url: string
  title?: string
  note?: string
  content_html?: string
  saved_via?: 'web' | 'shortcut' | 'share' | 'bookmarklet' | 'api'
  wait?: boolean
}

export interface SaveUrlResult {
  article: Article
  created: boolean
  deduplicated: boolean
}

export interface UpdateSavedInput {
  title?: string
  note?: string
}

export interface CreateTokenResult {
  token: APIToken
  plaintext: string
}

export interface SyncCluster {
  id: number
  headline: string
  overview_html?: string
  image_url?: string
  published_at: string
  updated_at: string
  is_read: boolean
  is_saved: boolean
  is_dimmed: boolean
  affinity_score: number
  feedback_value: -1 | 0 | 1
  distinct_feed_count: number
  independent_source_count?: number | null
  article_count: number
  followed_sharer_count?: number
  topics?: TopicBadge[]
  article_ids: number[]
}

export interface SyncSnapshot {
  server_time: string
  full: boolean
  sidebar: SidebarData | null
  latest_edition?: Edition | null
  clusters: SyncCluster[]
  active_cluster_ids: number[]
  articles: Article[]
}

export interface SyncMeta {
  cursor: string | null
  lastSyncedAt: string | null
  articleCount: number
  clusterCount: number
  schemaVersion?: number
}

export interface PromptSetting {
  key: string
  title: string
  description: string
  output_contract: string
  default_prompt: string
  prompt: string
  is_custom: boolean
  updated_at?: string
}

export interface PromptSettingsResponse {
  prompts: PromptSetting[]
}

export type SocialVoiceScope = 'follows_and_network' | 'follows_only'

export interface FeedbackDiscoveredSource {
  platform: string
  kind: string
  title: string
  slug: string
  stored_item_count: number
  last_error?: string
}

export interface SocialSourceConfig {
  voice_scope: SocialVoiceScope
  include_reposts: boolean
  include_replies: boolean
  show_inline_desktop: boolean
  disabled_sources?: string[]
  discovered_sources?: FeedbackDiscoveredSource[]
}

export interface SocialSource {
  id: number
  platform: string
  account_id: string
  handle: string
  service_url?: string
  auth_mode: string
  config: SocialSourceConfig
  follows_count: number
  last_post_at?: string
  follows_synced_at?: string
  last_synced_at?: string
  last_error?: string
  error_count: number
  enabled: boolean
  created_at: string
  updated_at: string
}

export interface SocialAccount {
  id: number
  platform: string
  remote_id: string
  handle: string
  display_name?: string
  avatar_url?: string
  profile_url?: string
  is_followed: boolean
  muted: boolean
}

export interface SocialVoice {
  post_id: number
  account_id: number
  platform: string
  remote_id: string
  post_url: string
  handle: string
  display_name?: string
  avatar_url?: string
  profile_url?: string
  is_followed: boolean
  text?: string
  quoted_text?: string
  quoted_url?: string
  quoted_author_handle?: string
  reposted_by?: string[]
  match_kind: 'link' | 'quote_link' | 'semantic'
  like_count: number
  repost_count: number
  reply_count: number
  quote_count: number
  posted_at: string
}

export interface SocialVoiceRef {
  account_id: number
  platform: string
  handle: string
  display_name?: string
  avatar_url?: string
  profile_url?: string
  post_url: string
  is_followed: boolean
}

export interface StoryVoicesSummary {
  total_voices: number
  followed_count: number
  inline_voices?: SocialVoice[]
  also_voices?: SocialVoiceRef[]
  fetched_at?: string
}

export interface SocialSourcesResponse {
  sources: SocialSource[]
  muted_accounts: SocialAccount[]
}

export interface ConnectBlueskyInput {
  handle: string
  app_password: string
  voice_scope?: SocialVoiceScope
  include_reposts?: boolean
  include_replies?: boolean
}

export interface ConnectJSONFeedInput {
  feed_url: string
  label?: string
  treat_as_followed?: boolean
  voice_scope?: SocialVoiceScope
  include_reposts?: boolean
  include_replies?: boolean
  show_inline_desktop?: boolean
}

export interface ConnectFeedbackInput {
  url: string
  token?: string
  label?: string
  include_reposts?: boolean
  include_replies?: boolean
}

export interface UpdateSocialSourceInput {
  enabled?: boolean
  voice_scope?: SocialVoiceScope
  include_reposts?: boolean
  include_replies?: boolean
  show_inline_desktop?: boolean
  disabled_sources?: string[]
  config?: Partial<SocialSourceConfig>
}
