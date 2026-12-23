import type {
  Article,
  AuthStatus,
  ClusterComparison,
  CoverageKind,
  Edition,
  EditionSummary,
  PasskeyRecord,
  PreviousCoverage,
  SaveUrlInput,
  SaveUrlResult,
  SidebarData,
  SocialVoice,
  SocialVoiceRef,
  StoryVoicesSummary,
  StreamFilter,
  StreamItem,
  StreamScope,
  StreamSort,
  SyncMeta,
  UpdateSavedInput,
} from '../api/types'
import type { SyncPhase } from '../lib/syncEngine'

export interface ReaderToast {
  message: string
  undo?: () => void | Promise<void>
}

export interface ReaderStore {
  auth: AuthStatus | null
  authLoading: boolean
  authVerified: boolean
  offerPasskeyEnrollment: boolean
  refreshAuth: () => Promise<void>
  setup: (username: string, password: string) => Promise<void>
  login: (password: string, username?: string) => Promise<boolean>
  loginWithPasskey: (username?: string) => Promise<void>
  registerPasskey: (name: string) => Promise<PasskeyRecord>
  dismissPasskeyPrompt: () => void
  logout: () => Promise<void>
  logoutAll: () => Promise<void>

  scope: StreamScope
  scopeId: number | null
  sort: StreamSort
  filter: StreamFilter
  query: string
  selectScope: (scope: StreamScope, scopeId?: number | null) => void
  setSort: (sort: StreamSort) => void
  toggleSort: () => void
  setFilter: (filter: StreamFilter) => void
  toggleFilter: () => void
  setQuery: (query: string) => void

  sidebar: SidebarData | null
  items: StreamItem[]
  articles: Record<number, Article>
  loading: boolean
  loadingMore: boolean
  loadMoreError: string | null
  hasMore: boolean
  error: string | null
  clearError: () => void
  refresh: () => Promise<void>
  refreshSidebar: () => Promise<void>
  loadMore: () => Promise<void>
  prefetchArticles: (fromIndex: number, count?: number) => Promise<void>
  getCachedArticle: (articleId: number) => Article | undefined
  loadArticle: (articleId: number) => Promise<void>

  edition: Edition | null
  editionList: EditionSummary[]
  selectedEditionId: number | null
  editionLoading: boolean
  editionGenerating: boolean
  aiEnabled: boolean
  selectEdition: (id: number | null) => Promise<void>
  refreshEdition: () => Promise<void>
  previousCoverageByKey: Record<string, PreviousCoverage>
  loadingCoverageKeys: Record<string, boolean>
  coverageErrorsByKey: Record<string, string>
  loadPreviousCoverage: (
    kind: CoverageKind,
    id: number,
    refresh?: boolean,
  ) => Promise<void>
  comparisonsById: Record<number, ClusterComparison>
  loadingComparisonIds: Record<number, boolean>
  comparisonErrorsById: Record<number, string>
  loadComparison: (clusterId: number) => Promise<void>
  generatingComparisonIds: Record<number, boolean>
  generateErrorsById: Record<number, string>
  generateComparison: (clusterId: number) => Promise<void>
  loadStoryVoices: (kind: 'cluster' | 'article', id: number, refresh?: boolean) => Promise<StoryVoicesSummary>
  muteSocialAccount: (accountId: number) => Promise<boolean>
  unmuteSocialAccount: (accountId: number) => Promise<boolean>

  toggleArticleRead: (articleId: number, isRead?: boolean) => Promise<void>
  toggleClusterRead: (
    clusterId: number,
    opts?: { item?: StreamItem; isRead?: boolean },
  ) => Promise<void>
  toggleSave: (articleId: number, isSaved?: boolean) => Promise<void>
  saveUrl: (input: SaveUrlInput) => Promise<SaveUrlResult>
  updateSavedMeta: (articleId: number, patch: UpdateSavedInput) => Promise<Article>
  refetchSaved: (articleId: number) => Promise<Article>
  deleteSaved: (articleId: number) => Promise<void>
  setFeedback: (
    targetType: 'article' | 'cluster' | 'topic',
    targetId: number,
    value: -1 | 0 | 1,
  ) => Promise<void>
  markAllRead: () => Promise<void>
  markLoadedRead: () => Promise<void>
  markTopicRead: (topicId: number) => Promise<void>
  undoMarkAllRead: () => Promise<void>
  canUndoMarkAll: boolean
  unreadBeforeMarkAll: number

  toast: ReaderToast | null
  showToast: (toast: ReaderToast) => void
  dismissToast: () => void

  isOffline: boolean
  pendingSyncCount: number
  syncing: boolean
  syncPhase: SyncPhase
  syncMeta: SyncMeta | null
  syncNow: () => Promise<void>
}

export interface StoreSnapshot {
  items: StreamItem[]
  articles: Record<number, Article>
  sidebar: SidebarData | null
}

export interface MarkAllSnapshot {
  items: Array<{ kind: StreamItem['kind']; id: number; is_read: boolean }>
  articles: Array<{ id: number; is_read: boolean }>
  sidebar: SidebarData | null
}

export interface MutedAccountVoiceBackup {
  inline: SocialVoice[]
  also: SocialVoiceRef[]
  inlineIndex: number
  alsoIndex: number
  followedDelta: number
}
