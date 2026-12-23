import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { apiClient, ApiError } from '../api/client'
import type { StreamQuery } from '../api/client'
import type {
  Article,
  AuthStatus,
  SidebarData,
  StreamFilter,
  StreamItem,
  StreamScope,
  StreamSort,
  SyncMeta,
} from '../api/types'
import { isSocialArticle, queryLocalStream } from '../lib/localStream'
import {
  defaultOfflineStore,
  streamCacheKey,
  type OfflineMutation,
  type OfflineMutationInput,
  type OfflineStore,
} from '../lib/offlineStore'
import { createSyncClient } from '../lib/syncClient'
import type { SyncPhase } from '../lib/syncEngine'
import {
  applyQueuedMutationsToArticle,
  applyQueuedMutationsToItems,
  applyQueuedMutationsToSidebar,
  coverageCacheKey,
  defaultFilterForScope,
  describeError,
  isBrowserOffline,
  mergeArticlesCache,
} from './helpers'
import type { ReaderStore, ReaderToast, StoreSnapshot } from './types'
import { useAuthActions } from './useAuthActions'
import { useComparisons } from './useComparisons'
import { useEditionActions } from './useEditionActions'
import { useMarkAllReadActions } from './useMarkAllReadActions'
import { useMutationActions } from './useMutationActions'

export type { ReaderStore, ReaderToast }
export { coverageCacheKey }

export function useReaderStore(
  offlineStore: OfflineStore = defaultOfflineStore,
  options?: { initialScope?: StreamScope },
): ReaderStore {
  const [auth, setAuth] = useState<AuthStatus | null>(null)
  const isAuthenticated = Boolean(
    auth && !auth.setup_required && (!auth.auth_enabled || auth.authenticated),
  )

  const initialScope = options?.initialScope ?? 'frontpage'
  const [scope, setScopeState] = useState<StreamScope>(initialScope)
  const [scopeId, setScopeIdState] = useState<number | null>(null)
  const [sort, setSortState] = useState<StreamSort>('ranked')
  const [filter, setFilterState] = useState<StreamFilter>(() =>
    defaultFilterForScope(initialScope),
  )
  // scopeRef/filterRef make scope switches visible to in-flight async work
  // immediately, before React commits the re-render that recreates callbacks
  // like saveUrl. App.tsx calls selectScope('saved') and then the pre-switch
  // store's saveUrl, so a closure over scope would still read the old value
  // when the POST resolves.
  const scopeRef = useRef<StreamScope>(initialScope)
  const filterRef = useRef<StreamFilter>(defaultFilterForScope(initialScope))
  const scopeIdRef = useRef<number | null>(null)
  const [query, setQueryState] = useState('')
  const queryRef = useRef('')

  const [sidebar, setSidebar] = useState<SidebarData | null>(null)
  const [items, setItems] = useState<StreamItem[]>([])
  const [articles, setArticles] = useState<Record<number, Article>>({})
  const [loading, setLoading] = useState(false)
  const [loadingMore, setLoadingMore] = useState(false)
  const [loadMoreError, setLoadMoreError] = useState<string | null>(null)
  const [hasMore, setHasMore] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const [toast, setToast] = useState<ReaderToast | null>(null)

  const [isOffline, setIsOffline] = useState<boolean>(() => isBrowserOffline())
  const [pendingSyncCount, setPendingSyncCount] = useState(0)
  const [syncing, setSyncing] = useState(false)
  const [syncPhase, setSyncPhase] = useState<SyncPhase>(() =>
    isBrowserOffline() ? 'offline' : 'idle',
  )
  const [syncMeta, setSyncMeta] = useState<SyncMeta | null>(null)

  const syncClient = useMemo(
    () => createSyncClient({ store: offlineStore }),
    [offlineStore],
  )

  const cursorRef = useRef<string | null>(null)
  const loadingMoreRef = useRef(false)
  const itemsRef = useRef(items)
  const articlesRef = useRef(articles)
  const sidebarRef = useRef(sidebar)
  const prevPendingRef = useRef(0)
  const sessionGenRef = useRef(0)
  const refreshGenRef = useRef(0)
  const streamQueryRef = useRef<StreamQuery>({
    scope,
    id: scopeId ?? undefined,
    sort,
    filter,
    q: query || undefined,
  })
  const refreshRef = useRef<(() => Promise<void>) | null>(null)

  itemsRef.current = items
  articlesRef.current = articles
  sidebarRef.current = sidebar
  scopeRef.current = scope
  filterRef.current = filter
  scopeIdRef.current = scopeId
  queryRef.current = query
  streamQueryRef.current = {
    scope,
    id: scopeId ?? undefined,
    sort,
    filter,
    q: query || undefined,
  }

  const queueOfflineMutation = useCallback(
    async (input: OfflineMutationInput): Promise<OfflineMutation> => {
      const record = await offlineStore.enqueueMutation(input)
      const queued = await offlineStore.listMutations()
      setPendingSyncCount(queued.length)
      prevPendingRef.current = queued.length
      syncClient.notifyOutboxChanged()
      return record
    },
    [offlineStore, syncClient],
  )

  useEffect(() => {
    void offlineStore.listMutations().then((queued) => {
      setPendingSyncCount(queued.length)
      prevPendingRef.current = queued.length
    })
    void offlineStore.loadSyncMeta().then((meta) => {
      if (meta) {
        setSyncMeta(meta)
      }
    })
  }, [offlineStore])

  const hydrateFromLocalCorpus = useCallback(
    async (
      streamQuery: StreamQuery,
      opts?: { replaceItems?: boolean },
    ): Promise<boolean> => {
      const sessionGen = sessionGenRef.current
      const corpus = await offlineStore.loadCorpus()
      if (sessionGen !== sessionGenRef.current) return false
      setPendingSyncCount(corpus.outbox.length)
      prevPendingRef.current = corpus.outbox.length
      if (corpus.syncMeta) {
        setSyncMeta(corpus.syncMeta)
      }

      const hasCorpus = corpus.articles.length > 0 || corpus.clusters.length > 0
      const cacheKey = streamCacheKey(streamQuery)
      const corpusHasSocial = corpus.articles.some(isSocialArticle)
      const useLocalSocial =
        streamQuery.scope !== 'social' ||
        corpusHasSocial ||
        !(await offlineStore.loadStream(cacheKey))
      if (sessionGen !== sessionGenRef.current) return false
      if (hasCorpus && useLocalSocial) {
        const local = queryLocalStream(corpus, { ...streamQuery, limit: 250 })
        if (local.sidebar) {
          setSidebar(local.sidebar)
        }
        setArticles((prev) => mergeArticlesCache(prev, local.articles))
        if (opts?.replaceItems !== false) {
          const existingVoices = new Map(
            itemsRef.current.filter((it) => it.voices).map((it) => [`${it.kind}:${it.id}`, it.voices]),
          )
          const merged = existingVoices.size > 0
            ? local.page.items.map((it) => (it.voices ? it : { ...it, voices: existingVoices.get(`${it.kind}:${it.id}`) }))
            : local.page.items
          itemsRef.current = merged
          setItems(merged)
        }
        return true
      }

      const [cachedSidebar, cachedPage] = await Promise.all([
        offlineStore.loadSidebar(),
        offlineStore.loadStream(cacheKey),
      ])
      if (sessionGen !== sessionGenRef.current) return false
      let served = false
      if (cachedSidebar) {
        setSidebar(applyQueuedMutationsToSidebar(cachedSidebar, corpus.outbox))
        served = true
      }
      if (cachedPage && opts?.replaceItems !== false) {
        const reconciled = applyQueuedMutationsToItems(cachedPage.items, corpus.outbox)
        itemsRef.current = reconciled
        setItems(reconciled)
        served = true
      }
      return served
    },
    [offlineStore],
  )

  useEffect(() => {
    const unsubscribe = syncClient.subscribe((status) => {
      const sessionGen = sessionGenRef.current
      setSyncing(status.phase === 'syncing')
      setSyncPhase(status.phase)
      const previousPending = prevPendingRef.current
      prevPendingRef.current = status.pendingOutbox
      setPendingSyncCount(status.pendingOutbox)
      if (status.syncMeta !== null || (status.dataChanged && status.phase === 'idle')) {
        setSyncMeta(status.syncMeta)
      }

      if (status.authExpired) {
        setAuth((prev) =>
          prev && prev.auth_enabled ? { ...prev, authenticated: false } : prev,
        )
        setToast({ message: 'Sign in to sync your offline changes' })
        return
      }

      if (status.phase === 'offline') {
        setIsOffline(true)
        return
      }

      if (status.phase === 'idle' && !isBrowserOffline()) {
        setIsOffline(false)
      }

      if (status.dataChanged) {
        const flushedAll = previousPending > 0 && status.pendingOutbox === 0
        if (flushedAll) {
          setToast({
            message: `Synced ${previousPending} offline ${
              previousPending === 1 ? 'change' : 'changes'
            }`,
          })
        }
        void hydrateFromLocalCorpus(streamQueryRef.current, {
          replaceItems: itemsRef.current.length === 0 || isBrowserOffline(),
        }).then(() => {
          if (sessionGen !== sessionGenRef.current) {
            return
          }
          if (flushedAll && !isBrowserOffline()) {
            void refreshRef.current?.()
          }
        })
      }
    })
    return () => {
      unsubscribe()
      syncClient.stop()
    }
  }, [syncClient, hydrateFromLocalCorpus])

  const captureSnapshot = useCallback(
    (): StoreSnapshot => ({
      items: itemsRef.current,
      articles: articlesRef.current,
      sidebar: sidebarRef.current,
    }),
    [],
  )

  const restoreSnapshot = useCallback((snapshot: StoreSnapshot) => {
    itemsRef.current = snapshot.items
    setItems(snapshot.items)
    setArticles(snapshot.articles)
    setSidebar(snapshot.sidebar)
  }, [])

  const showToast = useCallback((nextToast: ReaderToast) => {
    setToast(nextToast)
  }, [])

  const dismissToast = useCallback(() => {
    setToast(null)
  }, [])

  const clearError = useCallback(() => {
    setError(null)
  }, [])

  useEffect(() => {
    if (isAuthenticated) {
      syncClient.start()
      return
    }
    syncClient.stop()
  }, [isAuthenticated, syncClient])

  const editionActions = useEditionActions({
    offlineStore,
    isAuthenticated,
    itemsRef,
    setItems,
    setError,
    captureSnapshot,
    restoreSnapshot,
    refreshRef,
  })
  const {
    applyLatestEdition,
    clearVisibleMutedVoices,
    resetEditionState,
    editionRef,
    setEdition,
  } = editionActions

  const { resetComparisons, ...comparisons } = useComparisons(offlineStore)

  const clearLocalSession = useCallback(async () => {
    sessionGenRef.current += 1
    refreshGenRef.current += 1
    prevPendingRef.current = 0
    // Before the wipe, so a late reply cannot be saved again after it.
    resetComparisons()
    try {
      await syncClient.clearLocalData()
    } catch {
      // Best-effort local storage wipe; always continue clearing in-memory state.
    } finally {
      setPendingSyncCount(0)
      setSyncMeta(null)
      setToast(null)
      setItems([])
      setArticles({})
      setSidebar(null)
      resetEditionState()
    }
  }, [resetComparisons, resetEditionState, syncClient])

  const authActions = useAuthActions({
    setAuth,
    offlineStore,
    setIsOffline,
    setError,
    clearLocalSession,
  })

  const selectScope = useCallback(
    (nextScope: StreamScope, nextScopeId: number | null = null) => {
      scopeRef.current = nextScope
      scopeIdRef.current = nextScopeId
      filterRef.current = defaultFilterForScope(nextScope)
      setScopeState(nextScope)
      setScopeIdState(nextScopeId)
      setFilterState(defaultFilterForScope(nextScope))
      const leavingSaved = streamQueryRef.current.scope === 'saved' &&
        (nextScope === 'all' || nextScope === 'topic' || nextScope === 'social')
      setSortState((prev) =>
        nextScope === 'saved' ? 'chrono' : leavingSaved ? 'ranked' : prev,
      )
    },
    [],
  )

  const setSort = useCallback((nextSort: StreamSort) => {
    setSortState(nextSort)
  }, [])

  const toggleSort = useCallback(() => {
    setSortState((prev) => (prev === 'ranked' ? 'chrono' : 'ranked'))
  }, [])

  const setFilter = useCallback((nextFilter: StreamFilter) => {
    filterRef.current = nextFilter
    setFilterState(nextFilter)
  }, [])

  const toggleFilter = useCallback(() => {
    const nextFilter = filterRef.current === 'unread' ? 'all' : 'unread'
    filterRef.current = nextFilter
    setFilterState(nextFilter)
  }, [])

  const setQuery = useCallback((nextQuery: string) => {
    queryRef.current = nextQuery
    setQueryState(nextQuery)
  }, [])

  const refreshSidebar = useCallback(async () => {
    try {
      const fresh = await apiClient.getSidebar()
      setSidebar(fresh)
      setIsOffline(false)
      void offlineStore.saveSidebar(fresh)
    } catch (err) {
      const cached = await offlineStore.loadSidebar()
      if (cached && !(err instanceof ApiError)) {
        setSidebar(cached)
        setIsOffline(true)
        return
      }
      setError(describeError(err, 'refresh the sidebar'))
    }
  }, [offlineStore])

  const refresh = useCallback(async () => {
    const refreshGen = ++refreshGenRef.current
    const gen = sessionGenRef.current
    // A new stream refresh abandons any in-flight loadMore and drops any
    // previous-scope cursor so infinite scroll cannot fetch with a stale token.
    cursorRef.current = null
    setHasMore(false)
    loadingMoreRef.current = false
    setLoadingMore(false)
    setError(null)
    setLoadMoreError(null)
    const streamQuery: StreamQuery = {
      scope,
      id: scopeId ?? undefined,
      sort,
      filter,
      q: query || undefined,
    }
    const cacheKey = streamCacheKey(streamQuery)
    const isFrontpage = scope === 'frontpage'

    if (isBrowserOffline()) {
      await hydrateFromLocalCorpus(streamQuery, { replaceItems: true })
      if (refreshGen !== refreshGenRef.current || gen !== sessionGenRef.current) {
        return
      }
      setIsOffline(true)
      cursorRef.current = null
      setHasMore(false)
      setLoading(false)
      return
    }

    // Hydrate instantly from the local IndexedDB corpus before hitting the network
    // so switching scopes, sorts, or cold-booting renders without a spinner.
    const hydratedLocally = await hydrateFromLocalCorpus(streamQuery, {
      replaceItems: true,
    })
    if (refreshGen !== refreshGenRef.current || gen !== sessionGenRef.current) {
      return
    }
    if (!hydratedLocally) {
      setLoading(true)
    }

    const [sidebarResult, streamResult, editionResult] = await Promise.allSettled([
      apiClient.getSidebar(),
      isFrontpage ? Promise.resolve(null) : apiClient.getStream(streamQuery),
      isFrontpage ? apiClient.getLatestEdition() : Promise.resolve(null),
    ])
    if (refreshGen !== refreshGenRef.current || gen !== sessionGenRef.current) {
      return
    }
    const queued = await offlineStore.listMutations()
    if (refreshGen !== refreshGenRef.current || gen !== sessionGenRef.current) {
      return
    }
    if (sidebarResult.status === 'fulfilled') {
      setSidebar(applyQueuedMutationsToSidebar(sidebarResult.value, queued))
      void offlineStore.saveSidebar(sidebarResult.value)
    }
    if (editionResult.status === 'fulfilled' && editionResult.value !== null) {
      applyLatestEdition(editionResult.value)
    }
    if (streamResult.status === 'fulfilled' && streamResult.value !== null) {
      const reconciled = applyQueuedMutationsToItems(streamResult.value.items, queued)
      clearVisibleMutedVoices(reconciled)
      itemsRef.current = reconciled
      setItems(reconciled)
      cursorRef.current = streamResult.value.next_cursor ?? null
      setHasMore(streamResult.value.has_more)
      setIsOffline(false)
      void offlineStore.saveStream(cacheKey, streamResult.value)
    }
    const failure =
      streamResult.status === 'rejected'
        ? streamResult.reason
        : sidebarResult.status === 'rejected'
          ? sidebarResult.reason
          : null
    if (failure !== null) {
      if (!(failure instanceof ApiError)) {
        const servedFromCache =
          hydratedLocally ||
          (await hydrateFromLocalCorpus(streamQuery, { replaceItems: true }))
        if (refreshGen !== refreshGenRef.current || gen !== sessionGenRef.current) {
          return
        }
        if (servedFromCache) {
          cursorRef.current = null
          setHasMore(false)
          setIsOffline(true)
          setLoading(false)
          return
        }
      }
      setError(describeError(failure, 'load the stream'))
    }
    setLoading(false)
  }, [
    scope,
    scopeId,
    sort,
    filter,
    query,
    offlineStore,
    hydrateFromLocalCorpus,
    applyLatestEdition,
    clearVisibleMutedVoices,
  ])

  refreshRef.current = refresh

  const syncNow = useCallback(async () => {
    const sessionGen = sessionGenRef.current
    await syncClient.syncNow()
    if (
      sessionGen !== sessionGenRef.current ||
      syncClient.getStatus().authExpired
    ) {
      return
    }
    if (!isBrowserOffline()) {
      setIsOffline(false)
      await refresh()
    }
  }, [syncClient, refresh])

  useEffect(() => {
    if (typeof window === 'undefined') return
    const handleOffline = () => {
      setIsOffline(true)
    }
    const handleOnline = () => {
      setIsOffline(false)
    }
    window.addEventListener('offline', handleOffline)
    window.addEventListener('online', handleOnline)
    return () => {
      window.removeEventListener('offline', handleOffline)
      window.removeEventListener('online', handleOnline)
    }
  }, [])

  useEffect(() => {
    setLoadMoreError(null)
  }, [scope, scopeId, sort, filter, query])

  const loadMore = useCallback(async () => {
    const cursor = cursorRef.current
    if (scope === 'frontpage' || !cursor || !hasMore || loadingMoreRef.current) {
      return
    }
    if (isBrowserOffline()) {
      setIsOffline(true)
      return
    }
    const sessionGen = sessionGenRef.current
    const refreshGen = refreshGenRef.current
    const isStale = () =>
      sessionGen !== sessionGenRef.current || refreshGen !== refreshGenRef.current
    loadingMoreRef.current = true
    setLoadingMore(true)
    setLoadMoreError(null)
    setError(null)
    try {
      const page = await apiClient.getStream({
        scope,
        id: scopeId ?? undefined,
        sort,
        filter,
        q: query || undefined,
        cursor,
      })
      if (isStale()) {
        return
      }
      const queued = await offlineStore.listMutations()
      if (isStale()) {
        return
      }
      const incoming = applyQueuedMutationsToItems(page.items, queued)
      setItems((prev) => {
        const seen = new Set(prev.map((item) => `${item.kind}:${item.id}`))
        const unique = incoming.filter(
          (item) => !seen.has(`${item.kind}:${item.id}`),
        )
        return unique.length === 0 ? prev : [...prev, ...unique]
      })
      cursorRef.current = page.next_cursor ?? null
      setHasMore(page.has_more)
    } catch (err) {
      if (isStale()) {
        return
      }
      const message = describeError(err, 'load more items')
      setLoadMoreError(message)
      setError(message)
    } finally {
      if (!isStale()) {
        loadingMoreRef.current = false
        setLoadingMore(false)
      }
    }
  }, [scope, scopeId, sort, filter, query, hasMore, offlineStore])

  const prefetchArticles = useCallback(async (fromIndex: number, count = 3) => {
    if (isBrowserOffline()) {
      return
    }
    const targets = itemsRef.current.slice(fromIndex, fromIndex + count)
    const cachedIds = new Set(Object.keys(articlesRef.current).map(Number))
    const ids: number[] = []
    for (const item of targets) {
      const candidates =
        item.kind === 'cluster' ? item.articles.map((article) => article.id) : [item.id]
      for (const id of candidates) {
        if (cachedIds.has(id) || ids.includes(id)) {
          continue
        }
        ids.push(id)
      }
    }
    if (ids.length === 0) {
      return
    }
    const results = await Promise.allSettled(ids.map((id) => apiClient.getArticle(id)))
    const loaded: Article[] = []
    setArticles((prev) => {
      let next = prev
      for (const result of results) {
        if (result.status !== 'fulfilled') {
          continue
        }
        loaded.push(result.value)
        if (next === prev) {
          next = { ...prev }
        }
        next[result.value.id] = result.value
      }
      return next
    })
    if (loaded.length > 0) {
      void offlineStore.saveArticles(loaded)
    }
  }, [offlineStore])

  const getCachedArticle = useCallback(
    (articleId: number): Article | undefined => articles[articleId],
    [articles],
  )

  const loadArticle = useCallback(
    async (articleId: number): Promise<void> => {
      if (articlesRef.current[articleId]) {
        return
      }
      setError(null)
      if (isBrowserOffline()) {
        const [cached, queued] = await Promise.all([
          offlineStore.loadArticle(articleId),
          offlineStore.listMutations(),
        ])
        if (cached) {
          const reconciled = applyQueuedMutationsToArticle(cached, queued)
          setArticles((prev) =>
            prev[reconciled.id] ? prev : { ...prev, [reconciled.id]: reconciled },
          )
          return
        }
      }
      try {
        const article = await apiClient.getArticle(articleId)
        setArticles((prev) =>
          prev[article.id] ? prev : { ...prev, [article.id]: article },
        )
        void offlineStore.saveArticles([article])
      } catch (err) {
        const [cached, queued] = await Promise.all([
          offlineStore.loadArticle(articleId),
          offlineStore.listMutations(),
        ])
        if (cached && !(err instanceof ApiError)) {
          const reconciled = applyQueuedMutationsToArticle(cached, queued)
          setArticles((prev) =>
            prev[reconciled.id] ? prev : { ...prev, [reconciled.id]: reconciled },
          )
          setIsOffline(true)
          return
        }
        setError(describeError(err, 'load the article'))
      }
    },
    [offlineStore],
  )

  const mutationActions = useMutationActions({
    offlineStore,
    syncClient,
    scope,
    scopeRef,
    scopeIdRef,
    filterRef,
    queryRef,
    itemsRef,
    articlesRef,
    sidebarRef,
    setItems,
    setArticles,
    setSidebar,
    setError,
    setIsOffline,
    captureSnapshot,
    restoreSnapshot,
    queueOfflineMutation,
    refreshSidebar,
  })

  const markAllReadActions = useMarkAllReadActions({
    offlineStore,
    scope,
    scopeId,
    scopeRef,
    scopeIdRef,
    itemsRef,
    articlesRef,
    sidebarRef,
    editionRef,
    prevPendingRef,
    setItems,
    setArticles,
    setSidebar,
    setEdition,
    setError,
    setToast,
    setIsOffline,
    setPendingSyncCount,
    restoreSnapshot,
    queueOfflineMutation,
    refreshSidebar,
  })

  return {
    auth,
    authLoading: authActions.authLoading,
    authVerified: authActions.authVerified,
    offerPasskeyEnrollment: authActions.offerPasskeyEnrollment,
    refreshAuth: authActions.refreshAuth,
    setup: authActions.setup,
    login: authActions.login,
    loginWithPasskey: authActions.loginWithPasskey,
    registerPasskey: authActions.registerPasskey,
    dismissPasskeyPrompt: authActions.dismissPasskeyPrompt,
    logout: authActions.logout,
    logoutAll: authActions.logoutAll,

    scope,
    scopeId,
    sort,
    filter,
    query,
    selectScope,
    setSort,
    toggleSort,
    setFilter,
    toggleFilter,
    setQuery,

    sidebar,
    items,
    articles,
    loading,
    loadingMore,
    loadMoreError,
    hasMore,
    error,
    clearError,
    refresh,
    refreshSidebar,
    loadMore,
    prefetchArticles,
    getCachedArticle,
    loadArticle,

    edition: editionActions.edition,
    editionList: editionActions.editionList,
    selectedEditionId: editionActions.selectedEditionId,
    editionLoading: editionActions.editionLoading,
    editionGenerating: editionActions.editionGenerating,
    aiEnabled: editionActions.aiEnabled,
    selectEdition: editionActions.selectEdition,
    refreshEdition: editionActions.refreshEdition,
    previousCoverageByKey: editionActions.previousCoverageByKey,
    loadingCoverageKeys: editionActions.loadingCoverageKeys,
    coverageErrorsByKey: editionActions.coverageErrorsByKey,
    loadPreviousCoverage: editionActions.loadPreviousCoverage,
    ...comparisons,
    loadStoryVoices: editionActions.loadStoryVoices,
    muteSocialAccount: editionActions.muteSocialAccount,
    unmuteSocialAccount: editionActions.unmuteSocialAccount,

    toggleArticleRead: mutationActions.toggleArticleRead,
    toggleClusterRead: mutationActions.toggleClusterRead,
    toggleSave: mutationActions.toggleSave,
    saveUrl: mutationActions.saveUrl,
    updateSavedMeta: mutationActions.updateSavedMeta,
    refetchSaved: mutationActions.refetchSaved,
    deleteSaved: mutationActions.deleteSaved,
    setFeedback: mutationActions.setFeedback,
    markAllRead: markAllReadActions.markAllRead,
    markLoadedRead: markAllReadActions.markLoadedRead,
    markTopicRead: markAllReadActions.markTopicRead,
    undoMarkAllRead: markAllReadActions.undoMarkAllRead,
    canUndoMarkAll: markAllReadActions.canUndoMarkAll,
    unreadBeforeMarkAll: markAllReadActions.unreadBeforeMarkAll,

    toast,
    showToast,
    dismissToast,

    isOffline,
    pendingSyncCount,
    syncing,
    syncPhase,
    syncMeta,
    syncNow,
  }
}
