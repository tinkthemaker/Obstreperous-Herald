import { useCallback, type Dispatch, type MutableRefObject, type SetStateAction } from 'react'
import { apiClient } from '../api/client'
import type {
  Article,
  ReadStateResult,
  SaveUrlInput,
  SaveUrlResult,
  SidebarData,
  StreamFilter,
  StreamItem,
  StreamScope,
  UpdateSavedInput,
} from '../api/types'
import { articleToStreamItem } from '../lib/localStream'
import type {
  OfflineMutation,
  OfflineMutationInput,
  OfflineStore,
} from '../lib/offlineStore'
import type { SyncClient } from '../lib/syncClient'
import {
  adjustSavedCounts,
  adjustSidebarReadCounts,
  applyArticlesRead,
  applyArticlesSaved,
  describeError,
  isBrowserOffline,
  withArticleSaved,
  withFeedback,
  withItemRead,
} from './helpers'
import type { StoreSnapshot } from './types'

export interface UseMutationActionsParams {
  offlineStore: OfflineStore
  syncClient: Pick<SyncClient, 'syncNow'>
  scope: StreamScope
  scopeRef: MutableRefObject<StreamScope>
  scopeIdRef: MutableRefObject<number | null>
  filterRef: MutableRefObject<StreamFilter>
  queryRef: MutableRefObject<string>
  itemsRef: MutableRefObject<StreamItem[]>
  articlesRef: MutableRefObject<Record<number, Article>>
  sidebarRef: MutableRefObject<SidebarData | null>
  setItems: Dispatch<SetStateAction<StreamItem[]>>
  setArticles: Dispatch<SetStateAction<Record<number, Article>>>
  setSidebar: Dispatch<SetStateAction<SidebarData | null>>
  setError: Dispatch<SetStateAction<string | null>>
  setIsOffline: Dispatch<SetStateAction<boolean>>
  captureSnapshot: () => StoreSnapshot
  restoreSnapshot: (snapshot: StoreSnapshot) => void
  queueOfflineMutation: (input: OfflineMutationInput) => Promise<OfflineMutation>
  refreshSidebar: () => Promise<void>
}

export interface MutationActionsResult {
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
}

export function useMutationActions({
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
}: UseMutationActionsParams): MutationActionsResult {
  const applyFeedbackState = useCallback(
    (
      targetType: 'article' | 'cluster' | 'topic',
      targetId: number,
      value: -1 | 0 | 1,
      isDimmed: boolean,
    ) => {
      if (targetType === 'cluster') {
        setItems((prev) =>
          prev.map((item) =>
            item.kind === 'cluster' && item.id === targetId
              ? withFeedback(item, value, isDimmed)
              : item,
          ),
        )
        return
      }
      if (targetType === 'article') {
        setArticles((prev) => {
          const article = prev[targetId]
          if (!article) {
            return prev
          }
          return { ...prev, [targetId]: withFeedback(article, value, isDimmed) }
        })
        setItems((prev) =>
          prev.map((item) => {
            if (item.kind === 'article' && item.id === targetId) {
              return withFeedback(item, value, isDimmed)
            }
            if (!item.articles.some((article) => article.id === targetId)) {
              return item
            }
            return {
              ...item,
              articles: item.articles.map((article) =>
                article.id === targetId
                  ? withFeedback(article, value, isDimmed)
                  : article,
              ),
            }
          }),
        )
        return
      }
      setSidebar((prev) =>
        prev
          ? {
              ...prev,
              topics: prev.topics.map((topic) =>
                topic.id === targetId
                  ? withFeedback(topic, value, isDimmed)
                  : topic,
              ),
            }
          : prev,
      )
    },
    [setArticles, setItems, setSidebar],
  )

  const setFeedback = useCallback(
    async (
      targetType: 'article' | 'cluster' | 'topic',
      targetId: number,
      value: -1 | 0 | 1,
    ) => {
      const snapshot = captureSnapshot()
      setError(null)
      applyFeedbackState(targetType, targetId, value, value === -1)
      if (isBrowserOffline()) {
        setIsOffline(true)
        await queueOfflineMutation({
          kind: 'feedback',
          targetType,
          targetId,
          value,
        })
        return
      }
      try {
        const response = await apiClient.setFeedback(targetType, targetId, value)
        applyFeedbackState(
          response.target_type,
          response.target_id,
          response.value,
          response.is_dimmed,
        )
      } catch (err) {
        restoreSnapshot(snapshot)
        setError(describeError(err, 'update feedback'))
      }
    },
    [applyFeedbackState, captureSnapshot, queueOfflineMutation, restoreSnapshot, setError, setIsOffline],
  )

  const reconcileArticleRead = useCallback(
    (articleId: number, result: ReadStateResult) => {
      const isRead = result.is_read
      const affected = result.affected_article_ids
      setArticles((prev) => {
        let next = applyArticlesRead(prev, [articleId], isRead)
        if (affected && affected.length > 0) {
          next = applyArticlesRead(next, affected, isRead)
        }
        return next
      })
      setItems((prev) =>
        prev.map((item) => {
          const direct = item.kind === 'article' && item.id === articleId
          const member = item.articles.some((article) => article.id === articleId)
          if (!direct && !member) {
            return item
          }
          const articlesNext = item.articles.map((article) =>
            article.id === articleId || affected?.includes(article.id)
              ? { ...article, is_read: isRead }
              : article,
          )
          const itemRead = direct
            ? isRead
            : articlesNext.length > 0 && articlesNext.every((article) => article.is_read)
          return { ...item, is_read: itemRead, articles: articlesNext }
        }),
      )
    },
    [setArticles, setItems],
  )

  const toggleArticleRead = useCallback(
    async (articleId: number, isRead?: boolean) => {
      const snapshot = captureSnapshot()
      const directItem = itemsRef.current.find(
        (item) => item.kind === 'article' && item.id === articleId,
      )
      const clusterItem = directItem
        ? undefined
        : itemsRef.current.find(
            (item) =>
              item.kind === 'cluster' &&
              item.articles.some((article) => article.id === articleId),
          )
      const cached = articlesRef.current[articleId]
      if (!directItem && !clusterItem && !cached) {
        return
      }
      const memberArticle = clusterItem?.articles.find(
        (article) => article.id === articleId,
      )
      const currentRead =
        directItem?.is_read ?? memberArticle?.is_read ?? cached?.is_read ?? false
      const nextRead = isRead ?? !currentRead
      if (currentRead === nextRead) {
        return
      }
      setError(null)
      setArticles((prev) => applyArticlesRead(prev, [articleId], nextRead))
      if (directItem) {
        setItems((prev) =>
          prev.map((item) =>
            item.kind === 'article' && item.id === articleId
              ? withItemRead(item, nextRead)
              : item,
          ),
        )
        setSidebar((prev) =>
          directItem.is_read === nextRead
            ? prev
            : adjustSidebarReadCounts(prev, directItem, nextRead, undefined, undefined, {
                articlesCache: articlesRef.current,
                activeScope: scopeRef.current,
                activeScopeId: scopeIdRef.current,
              }),
        )
      } else if (clusterItem) {
        setItems((prev) =>
          prev.map((item) => {
            if (item.kind !== 'cluster' || item.id !== clusterItem.id) {
              return item
            }
            const members = item.articles.map((article) =>
              article.id === articleId
                ? { ...article, is_read: nextRead }
                : article,
            )
            const clusterRead =
              members.length > 0 && members.every((article) => article.is_read)
            return { ...item, is_read: clusterRead, articles: members }
          }),
        )
        setSidebar((prev) => {
          if (clusterItem.is_read === nextRead) {
            return prev
          }
          const updatedMembers = clusterItem.articles.map((article) =>
            article.id === articleId
              ? { ...article, is_read: nextRead }
              : article,
          )
          const clusterRead =
            updatedMembers.length > 0 &&
            updatedMembers.every((article) => article.is_read)
          if (clusterRead !== clusterItem.is_read) {
            return adjustSidebarReadCounts(
              prev,
              clusterItem,
              clusterRead,
              memberArticle?.feed_id,
              clusterRead ? undefined : (memberArticle?.is_saved ? 1 : 0),
              {
                articlesCache: articlesRef.current,
                activeScope: scopeRef.current,
                activeScopeId: scopeIdRef.current,
                memberArticleId: memberArticle?.id,
                memberSocialPlatforms: memberArticle?.social_link_platforms,
              },
            )
          }
          return memberArticle?.is_saved
            ? adjustSavedCounts(prev, nextRead ? -1 : 1, 0)
            : prev
        })
      }
      if (isBrowserOffline()) {
        setIsOffline(true)
        await queueOfflineMutation({
          kind: 'article_read',
          articleId,
          isRead: nextRead,
        })
        return
      }
      try {
        reconcileArticleRead(articleId, await apiClient.setArticleRead(articleId, nextRead))
      } catch (err) {
        restoreSnapshot(snapshot)
        setError(describeError(err, 'update read state'))
      }
    },
    [
      articlesRef,
      captureSnapshot,
      itemsRef,
      queueOfflineMutation,
      reconcileArticleRead,
      restoreSnapshot,
      scopeIdRef,
      scopeRef,
      setArticles,
      setError,
      setIsOffline,
      setItems,
      setSidebar,
    ],
  )

  const toggleClusterRead = useCallback(
    async (clusterId: number, opts?: { item?: StreamItem; isRead?: boolean }) => {
      const snapshot = captureSnapshot()
      const target =
        opts?.item && opts.item.kind === 'cluster' && opts.item.id === clusterId
          ? opts.item
          : itemsRef.current.find(
              (item) => item.kind === 'cluster' && item.id === clusterId,
            )
      if (!target) {
        return
      }
      const nextRead = opts?.isRead ?? !target.is_read
      if (nextRead === target.is_read) {
        return
      }
      setError(null)
      const memberIds = target.articles.map((article) => article.id)
      setItems((prev) =>
        prev.map((item) =>
          item.kind === 'cluster' && item.id === clusterId
            ? withItemRead(item, nextRead)
            : item,
        ),
      )
      setArticles((prev) => applyArticlesRead(prev, memberIds, nextRead))
      setSidebar((prev) =>
        adjustSidebarReadCounts(prev, target, nextRead, undefined, undefined, {
          articlesCache: articlesRef.current,
          activeScope: scopeRef.current,
          activeScopeId: scopeIdRef.current,
        }),
      )
      if (isBrowserOffline()) {
        setIsOffline(true)
        await queueOfflineMutation({
          kind: 'cluster_read',
          clusterId,
          isRead: nextRead,
        })
        return
      }
      try {
        const result = await apiClient.setClusterRead(clusterId, nextRead)
        if (result.is_read !== nextRead) {
          setItems((prev) =>
            prev.map((item) =>
              item.kind === 'cluster' && item.id === clusterId
                ? withItemRead(item, result.is_read)
                : item,
            ),
          )
          setArticles((prev) =>
            applyArticlesRead(
              prev,
              result.affected_article_ids ?? memberIds,
              result.is_read,
            ),
          )
        }
      } catch (err) {
        restoreSnapshot(snapshot)
        setError(describeError(err, 'update read state'))
      }
    },
    [
      articlesRef,
      captureSnapshot,
      itemsRef,
      queueOfflineMutation,
      restoreSnapshot,
      scopeIdRef,
      scopeRef,
      setArticles,
      setError,
      setIsOffline,
      setItems,
      setSidebar,
    ],
  )

  const toggleSave = useCallback(
    async (articleId: number, isSaved?: boolean) => {
      const snapshot = captureSnapshot()
      const cached = articlesRef.current[articleId]
      const directItem = itemsRef.current.find(
        (item) => item.kind === 'article' && item.id === articleId,
      )
      const clusterMember = itemsRef.current
        .find(
          (item) =>
            item.kind === 'cluster' &&
            item.articles.some((article) => article.id === articleId),
        )
        ?.articles.find((article) => article.id === articleId)
      const current =
        cached?.is_saved ?? directItem?.is_saved ?? clusterMember?.is_saved
      const nextSaved = isSaved ?? !(current ?? false)
      const articleIsRead =
        cached?.is_read ?? directItem?.is_read ?? clusterMember?.is_read ?? false
      const feedKind = cached?.feed_kind ?? directItem?.feed_kind
      const removingManual = feedKind === 'manual' && !nextSaved
      setError(null)
      setArticles((prev) => applyArticlesSaved(prev, [articleId], nextSaved))
      setItems((prev) => prev
        .map((item) => withArticleSaved(item, articleId, nextSaved))
        .filter((item) =>
          !(removingManual && item.kind === 'article' && item.id === articleId)))
      if (removingManual) {
        setArticles((prev) => {
          const next = { ...prev }
          delete next[articleId]
          return next
        })
      }
      const totalDelta = nextSaved ? 1 : -1
      const nextSidebar =
        current !== undefined && current !== nextSaved
          ? adjustSavedCounts(
              sidebarRef.current,
              articleIsRead ? 0 : totalDelta,
              totalDelta,
            )
          : null
      if (nextSidebar) {
        setSidebar(nextSidebar)
      }
      if (isBrowserOffline()) {
        setIsOffline(true)
        await queueOfflineMutation({
          kind: 'article_save',
          articleId,
          isSaved: nextSaved,
        })
        return
      }
      try {
        const result = await apiClient.setArticleSaved(articleId, nextSaved)
        const resultId = result.article_id ?? articleId
        setArticles((prev) =>
          applyArticlesSaved(prev, [resultId], result.is_saved),
        )
        setItems((prev) =>
          prev.map((item) =>
            withArticleSaved(item, resultId, result.is_saved),
          ),
        )
        if (!result.is_saved && current === true) {
          if (removingManual) {
            await offlineStore.removeArticle(resultId)
          } else if (cached) {
            await offlineStore.saveArticles([
              { ...cached, is_saved: false, saved_at: null },
            ])
          }
          if (nextSidebar) {
            await offlineStore.saveSidebar(nextSidebar)
          }
        }
        await offlineStore.removeMutation(`article_save:${resultId}`)
      } catch (err) {
        restoreSnapshot(snapshot)
        setError(describeError(err, 'save article'))
      }
    },
    [
      articlesRef,
      captureSnapshot,
      itemsRef,
      offlineStore,
      queueOfflineMutation,
      restoreSnapshot,
      setArticles,
      setError,
      setIsOffline,
      setItems,
      setSidebar,
      sidebarRef,
    ],
  )

  const saveUrl = useCallback(
    async (input: SaveUrlInput): Promise<SaveUrlResult> => {
      const result = await apiClient.saveUrl(input)
      const article = result.article
      const prior = articlesRef.current[article.id]
      const wasUnread = Boolean(prior?.is_saved && !prior.is_read)
      const isUnread = Boolean(article.is_saved && !article.is_read)
      const countDelta = Number(isUnread) - Number(wasUnread)
      const totalDelta =
        Number(article.is_saved) - Number(prior?.is_saved ?? false)
      const item = articleToStreamItem(article, Date.now())
      setArticles((prev) => ({ ...prev, [article.id]: article }))
      const savedScope = scopeRef.current === 'saved'
      const blankQuery = queryRef.current.trim() === ''
      const visibleInFilter = filterRef.current === 'all' ||
        (article.is_saved && !article.is_read)
      setItems((prev) => savedScope
        ? visibleInFilter && blankQuery
          ? [item, ...prev.filter((e) => !(e.kind === 'article' && e.id === article.id))]
          : prev
        : prev.map((e) => (e.kind === 'article' && e.id === article.id ? item : e)))
      setSidebar((prev) => adjustSavedCounts(prev, countDelta, totalDelta))
      void offlineStore.saveArticles([article])
      if (!isBrowserOffline()) {
        void refreshSidebar()
      }
      void syncClient.syncNow()
      return result
    },
    [
      articlesRef,
      filterRef,
      offlineStore,
      queryRef,
      refreshSidebar,
      scopeRef,
      setArticles,
      setItems,
      setSidebar,
      syncClient,
    ],
  )

  const updateSavedMeta = useCallback(
    async (articleId: number, patch: UpdateSavedInput): Promise<Article> => {
      const article = await apiClient.updateSaved(articleId, patch)
      setArticles((prev) => ({ ...prev, [article.id]: article }))
      setItems((prev) => prev.map((item) => item.kind === 'article' && item.id === article.id
        ? { ...item, headline: article.title, note: article.note }
        : item))
      void offlineStore.saveArticles([article])
      return article
    },
    [offlineStore, setArticles, setItems],
  )

  const refetchSaved = useCallback(
    async (articleId: number): Promise<Article> => {
      const article = await apiClient.refetchSaved(articleId)
      setArticles((prev) => ({ ...prev, [article.id]: article }))
      setItems((prev) =>
        prev.map((item) =>
          item.kind === 'article' && item.id === article.id
            ? {
                ...item,
                headline: article.title,
                snippet: article.snippet,
                image_url: article.image_url,
                extraction_status: article.extraction_status,
                feed_title: article.feed_title,
              }
            : item,
        ),
      )
      void offlineStore.saveArticles([article])
      return article
    },
    [offlineStore, setArticles, setItems],
  )

  const deleteSaved = useCallback(
    async (articleId: number): Promise<void> => {
      const cached = articlesRef.current[articleId]
      const direct = itemsRef.current.find((i) => i.kind === 'article' && i.id === articleId)
      const wasUnread = cached ? cached.is_saved && !cached.is_read
        : Boolean(direct?.is_saved && !direct.is_read)
      const feedKind = cached?.feed_kind ?? direct?.feed_kind
      const applyLocalState = (): SidebarData | null => {
        setArticles((prev) => {
          const article = prev[articleId]
          if (!article) return prev
          const next = { ...prev }
          if (article.feed_kind === 'manual') delete next[articleId]
          else next[articleId] = { ...article, is_saved: false, saved_at: null }
          return next
        })
        setItems((prev) => prev
          .filter((item) => !(scope === 'saved' && item.kind === 'article' && item.id === articleId))
          .map((item) => withArticleSaved(item, articleId, false)))
        const nextSidebar = adjustSavedCounts(
          sidebarRef.current,
          wasUnread ? -1 : 0,
          -1,
        )
        setSidebar(nextSidebar)
        return nextSidebar
      }
      const persistLocalState = async (): Promise<void> => {
        if (feedKind === 'manual') {
          await offlineStore.removeArticle(articleId)
        } else if (cached) {
          await offlineStore.saveArticles([
            { ...cached, is_saved: false, saved_at: null },
          ])
        }
      }
      if (isBrowserOffline()) {
        setIsOffline(true)
        applyLocalState()
        await queueOfflineMutation({
          kind: 'article_save',
          articleId,
          isSaved: false,
        })
        return
      }
      await apiClient.deleteSaved(articleId)
      const nextSidebar = applyLocalState()
      await persistLocalState()
      if (nextSidebar) {
        await offlineStore.saveSidebar(nextSidebar)
      }
      await offlineStore.removeMutation(`article_save:${articleId}`)
    },
    [
      articlesRef,
      itemsRef,
      offlineStore,
      queueOfflineMutation,
      scope,
      setArticles,
      setIsOffline,
      setItems,
      setSidebar,
      sidebarRef,
    ],
  )

  return {
    toggleArticleRead,
    toggleClusterRead,
    toggleSave,
    saveUrl,
    updateSavedMeta,
    refetchSaved,
    deleteSaved,
    setFeedback,
  }
}
