import {
  useCallback,
  useRef,
  useState,
  type Dispatch,
  type MutableRefObject,
  type SetStateAction,
} from 'react'
import { apiClient } from '../api/client'
import type {
  Article,
  Edition,
  SidebarData,
  StreamItem,
  StreamScope,
} from '../api/types'
import type {
  OfflineMutation,
  OfflineMutationInput,
  OfflineStore,
} from '../lib/offlineStore'
import {
  adjustSidebarReadCounts,
  applyArticlesRead,
  describeError,
  isBrowserOffline,
  withItemRead,
  zeroScopeUnread,
} from './helpers'
import type { MarkAllSnapshot, ReaderToast, StoreSnapshot } from './types'

export interface UseMarkAllReadActionsParams {
  offlineStore: OfflineStore
  scope: StreamScope
  scopeId: number | null
  scopeRef: MutableRefObject<StreamScope>
  scopeIdRef: MutableRefObject<number | null>
  itemsRef: MutableRefObject<StreamItem[]>
  articlesRef: MutableRefObject<Record<number, Article>>
  sidebarRef: MutableRefObject<SidebarData | null>
  editionRef: MutableRefObject<Edition | null>
  prevPendingRef: MutableRefObject<number>
  setItems: Dispatch<SetStateAction<StreamItem[]>>
  setArticles: Dispatch<SetStateAction<Record<number, Article>>>
  setSidebar: Dispatch<SetStateAction<SidebarData | null>>
  setEdition: Dispatch<SetStateAction<Edition | null>>
  setError: Dispatch<SetStateAction<string | null>>
  setToast: Dispatch<SetStateAction<ReaderToast | null>>
  setIsOffline: Dispatch<SetStateAction<boolean>>
  setPendingSyncCount: Dispatch<SetStateAction<number>>
  restoreSnapshot: (snapshot: StoreSnapshot) => void
  queueOfflineMutation: (input: OfflineMutationInput) => Promise<OfflineMutation>
  refreshSidebar: () => Promise<void>
}

export interface MarkAllReadActionsResult {
  markAllRead: () => Promise<void>
  markLoadedRead: () => Promise<void>
  markTopicRead: (topicId: number) => Promise<void>
  undoMarkAllRead: () => Promise<void>
  canUndoMarkAll: boolean
  unreadBeforeMarkAll: number
}

export function useMarkAllReadActions({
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
}: UseMarkAllReadActionsParams): MarkAllReadActionsResult {
  const [undoIds, setUndoIds] = useState<number[]>([])
  const [unreadBeforeMarkAll, setUnreadBeforeMarkAll] = useState(0)

  const undoIdsRef = useRef<number[]>(undoIds)
  const markAllSnapshotRef = useRef<MarkAllSnapshot | null>(null)
  const offlineMarkAllKeyRef = useRef<string | null>(null)

  undoIdsRef.current = undoIds

  const restoreMarkSnapshotState = useCallback((snapshot: MarkAllSnapshot) => {
    const itemFlags = new Map(
      snapshot.items.map((entry) => [`${entry.kind}:${entry.id}`, entry.is_read]),
    )
    const articleFlags = new Map(
      snapshot.articles.map((entry) => [entry.id, entry.is_read]),
    )
    setItems((prev) =>
      prev.map((item) => {
        const flag = itemFlags.get(`${item.kind}:${item.id}`)
        return flag === undefined ? item : withItemRead(item, flag)
      }),
    )
    setArticles((prev) => {
      let next = prev
      for (const [id, flag] of articleFlags) {
        const article = next[id]
        if (!article || article.is_read === flag) {
          continue
        }
        if (next === prev) {
          next = { ...prev }
        }
        next[id] = { ...article, is_read: flag }
      }
      return next
    })
    if (snapshot.sidebar) {
      setSidebar(snapshot.sidebar)
    }
  }, [setArticles, setItems, setSidebar])

  const captureMarkSnapshot = useCallback(
    (): MarkAllSnapshot => ({
      items: itemsRef.current.map((item) => ({
        kind: item.kind,
        id: item.id,
        is_read: item.is_read,
      })),
      articles: Object.values(articlesRef.current).map((article) => ({
        id: article.id,
        is_read: article.is_read,
      })),
      sidebar: sidebarRef.current,
    }),
    [articlesRef, itemsRef, sidebarRef],
  )

  const finishUndoMarkAll = useCallback((): void => {
    markAllSnapshotRef.current = null
    undoIdsRef.current = []
    setUndoIds([])
    setToast(null)
  }, [setToast])

  const undoMarkAllRead = useCallback(async () => {
    const ids = undoIdsRef.current
    const offlineKey = offlineMarkAllKeyRef.current
    const snapshot = markAllSnapshotRef.current
    if (ids.length === 0 && !offlineKey) {
      return
    }
    setError(null)

    if (offlineKey) {
      const pending = await offlineStore.listMutations()
      if (pending.some((m) => m.key === offlineKey)) {
        await offlineStore.removeMutation(offlineKey)
        const remaining = await offlineStore.listMutations()
        setPendingSyncCount(remaining.length)
        prevPendingRef.current = remaining.length
        if (snapshot) {
          restoreMarkSnapshotState(snapshot)
        }
        offlineMarkAllKeyRef.current = null
        finishUndoMarkAll()
        return
      }
      offlineMarkAllKeyRef.current = null
    }

    if (isBrowserOffline()) {
      const pending = await offlineStore.listMutations()
      const idSet = new Set(ids)
      const queued = pending.filter(
        (mutation) =>
          mutation.kind === 'article_read' &&
          mutation.isRead &&
          idSet.has(mutation.articleId),
      )
      if (queued.length > 0) {
        await Promise.all(
          queued.map((mutation) => offlineStore.removeMutation(mutation.key)),
        )
        const remaining = await offlineStore.listMutations()
        setPendingSyncCount(remaining.length)
        prevPendingRef.current = remaining.length
        if (snapshot) {
          restoreMarkSnapshotState(snapshot)
        }
        finishUndoMarkAll()
        return
      }
    }

    try {
      await apiClient.setArticlesRead(ids, false)
      if (snapshot) {
        restoreMarkSnapshotState(snapshot)
      }
      finishUndoMarkAll()
      await refreshSidebar()
    } catch (err) {
      setError(describeError(err, 'undo mark all as read'))
    }
  }, [
    finishUndoMarkAll,
    offlineStore,
    prevPendingRef,
    refreshSidebar,
    restoreMarkSnapshotState,
    setError,
    setPendingSyncCount,
  ])

  const markLoadedRead = useCallback(async () => {
    const snapshotSidebar = sidebarRef.current
    const snapshotItems = itemsRef.current
    const snapshotArticles = articlesRef.current
    const wasUnread = snapshotItems.filter((item) => !item.is_read)
    const loadedArticleIds = [
      ...new Set(
        snapshotItems.flatMap((item) =>
          (item.kind === 'cluster' ? item.articles : [item])
            .filter((article) => !article.is_read)
            .map((article) => article.id),
        ),
      ),
    ]
    if (loadedArticleIds.length === 0) {
      setToast({ message: 'No loaded unread items' })
      return
    }

    const markSnapshot = captureMarkSnapshot()
    setError(null)
    let nextSidebar = snapshotSidebar
    for (const item of wasUnread) {
      nextSidebar = adjustSidebarReadCounts(nextSidebar, item, true, undefined, undefined, {
        articlesCache: articlesRef.current,
        activeScope: scopeRef.current,
        activeScopeId: scopeIdRef.current,
      })
    }
    setItems(snapshotItems.map((item) => withItemRead(item, true)))
    setArticles((prev) => applyArticlesRead(prev, loadedArticleIds, true))
    setSidebar(nextSidebar)
    offlineMarkAllKeyRef.current = null
    markAllSnapshotRef.current = markSnapshot
    undoIdsRef.current = loadedArticleIds
    setUndoIds(loadedArticleIds)
    const markedLabel = `Marked ${wasUnread.length} loaded ${wasUnread.length === 1 ? 'item' : 'items'} read`

    if (isBrowserOffline()) {
      setIsOffline(true)
      for (const articleId of loadedArticleIds) {
        await queueOfflineMutation({
          kind: 'article_read',
          articleId,
          isRead: true,
        })
      }
      setToast({ message: `${markedLabel} (will sync when online)`, undo: undoMarkAllRead })
      return
    }

    try {
      await apiClient.setArticlesRead(loadedArticleIds, true)
      setToast({ message: markedLabel, undo: undoMarkAllRead })
      await refreshSidebar()
    } catch (err) {
      restoreSnapshot({
        items: snapshotItems,
        articles: snapshotArticles,
        sidebar: snapshotSidebar,
      })
      markAllSnapshotRef.current = null
      undoIdsRef.current = []
      setUndoIds([])
      setError(describeError(err, 'mark loaded items read'))
    }
  }, [
    articlesRef,
    captureMarkSnapshot,
    itemsRef,
    queueOfflineMutation,
    refreshSidebar,
    restoreSnapshot,
    scopeIdRef,
    scopeRef,
    setArticles,
    setError,
    setIsOffline,
    setItems,
    setSidebar,
    setToast,
    sidebarRef,
    undoMarkAllRead,
  ])

  const markAllRead = useCallback(async () => {
    if (scope === 'saved') {
      return
    }
    const snapshotSidebar = sidebarRef.current
    const snapshotItems = itemsRef.current
    const snapshotArticles = articlesRef.current
    const wasUnread = snapshotItems.filter((item) => !item.is_read)
    const markSnapshot = captureMarkSnapshot()
    setError(null)
    setItems(snapshotItems.map((item) => withItemRead(item, true)))
    setArticles((prev) =>
      applyArticlesRead(
        prev,
        Object.values(prev).map((article) => article.id),
        true,
      ),
    )
    setSidebar(zeroScopeUnread(snapshotSidebar, scope, scopeId))
    setUnreadBeforeMarkAll(snapshotSidebar?.all_unread ?? wasUnread.length)
    const beforeTimestamp = new Date().toISOString()

    if (isBrowserOffline()) {
      const affectedIds: number[] = []
      const seen = new Set<number>()
      for (const item of wasUnread) {
        if (item.kind === 'cluster') {
          for (const member of item.articles) {
            if (!member.is_read && !seen.has(member.id)) {
              seen.add(member.id)
              affectedIds.push(member.id)
            }
          }
        } else if (!seen.has(item.id)) {
          seen.add(item.id)
          affectedIds.push(item.id)
        }
      }
      setIsOffline(true)
      // Offline replay intentionally keeps beforeTimestamp so articles
      // published while offline are not wiped out on reconnect.
      const record = await queueOfflineMutation({
        kind: 'mark_all_read',
        scope,
        scopeId,
        beforeTimestamp,
        articleIds: affectedIds,
      })
      offlineMarkAllKeyRef.current = record.key
      markAllSnapshotRef.current = markSnapshot
      undoIdsRef.current = affectedIds
      setUndoIds(affectedIds)
      const markedCount = wasUnread.length
      setToast({
        message: `Marked ${markedCount} ${markedCount === 1 ? 'article' : 'articles'} read (will sync when online)`,
        undo: undoMarkAllRead,
      })
      return
    }

    try {
      const result = await apiClient.markAllRead({
        scope,
        id: scopeId,
        before_timestamp: beforeTimestamp,
        all: true,
      })
      const affected = Array.isArray(result.affected_article_ids)
        ? result.affected_article_ids
        : []
      offlineMarkAllKeyRef.current = null
      if (affected.length === 0) {
        markAllSnapshotRef.current = null
        undoIdsRef.current = []
        setUndoIds([])
        setToast({ message: 'No unread articles to mark read' })
      } else {
        markAllSnapshotRef.current = markSnapshot
        undoIdsRef.current = affected
        setUndoIds(affected)
        setToast({
          message: `Marked ${affected.length} ${
            affected.length === 1 ? 'article' : 'articles'
          } read`,
          undo: undoMarkAllRead,
        })
      }
      await refreshSidebar()
    } catch (err) {
      restoreSnapshot({
        items: snapshotItems,
        articles: snapshotArticles,
        sidebar: snapshotSidebar,
      })
      setError(describeError(err, 'mark all as read'))
    }
  }, [
    articlesRef,
    captureMarkSnapshot,
    itemsRef,
    queueOfflineMutation,
    refreshSidebar,
    restoreSnapshot,
    scope,
    scopeId,
    setArticles,
    setError,
    setIsOffline,
    setItems,
    setSidebar,
    setToast,
    sidebarRef,
    undoMarkAllRead,
  ])

  const markTopicRead = useCallback(
    async (topicId: number) => {
      const topic = sidebarRef.current?.topics.find(
        (entry) => entry.id === topicId,
      )
      const topicName = topic?.name ?? 'topic'
      const snapshotSidebar = sidebarRef.current
      const snapshotEdition = editionRef.current
      const beforeTimestamp = new Date().toISOString()
      setError(null)
      setSidebar((prev) =>
        prev
          ? {
              ...prev,
              topics: prev.topics.map((entry) =>
                entry.id === topicId
                  ? { ...entry, unread_count: 0 }
                  : entry,
              ),
            }
          : prev,
      )
      setEdition((prev) =>
        prev
          ? {
              ...prev,
              topic_briefs: prev.topic_briefs.map((brief) =>
                brief.topic_id === topicId
                  ? { ...brief, unread_count: 0 }
                  : brief,
              ),
            }
          : prev,
      )

      if (isBrowserOffline()) {
        setIsOffline(true)
        await queueOfflineMutation({
          kind: 'mark_all_read',
          scope: 'topic',
          scopeId: topicId,
          beforeTimestamp,
          articleIds: [],
        })
        setToast({
          message: `Marked ${topicName} read (will sync when online)`,
        })
        return
      }

      try {
        await apiClient.markAllRead({
          scope: 'topic',
          id: topicId,
          before_timestamp: beforeTimestamp,
        })
        setToast({ message: `Marked ${topicName} read` })
        await refreshSidebar()
      } catch (err) {
        if (snapshotSidebar) {
          setSidebar(snapshotSidebar)
        }
        if (snapshotEdition) {
          setEdition(snapshotEdition)
        }
        setError(describeError(err, 'mark topic read'))
      }
    },
    [
      editionRef,
      queueOfflineMutation,
      refreshSidebar,
      setEdition,
      setError,
      setIsOffline,
      setSidebar,
      setToast,
      sidebarRef,
    ],
  )

  return {
    markAllRead,
    markLoadedRead,
    markTopicRead,
    undoMarkAllRead,
    canUndoMarkAll: undoIds.length > 0,
    unreadBeforeMarkAll,
  }
}
