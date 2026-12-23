import { ApiError } from '../api/client'
import type {
  Article,
  CoverageKind,
  SidebarData,
  StreamFilter,
  StreamItem,
  StreamScope,
} from '../api/types'
import { socialLinkPlatformFromFeedURL } from '../lib/localStream'
import type { OfflineMutation } from '../lib/offlineStore'

export function clampZero(value: number): number {
  return value < 0 ? 0 : value
}

export function describeError(error: unknown, action: string): string {
  if (error instanceof ApiError && error.message.length > 0 && !/^HTTP \d+$/.test(error.message)) {
    return error.message
  }
  return `Couldn't ${action}. Please try again.`
}

/**
 * Whether the reply came from something between here and Edition, such as a
 * proxy that stopped waiting. Edition's own errors always say what is wrong.
 */
export function isGatewayError(error: unknown): boolean {
  return error instanceof ApiError && error.status >= 502 && /^HTTP \d+$/.test(error.message)
}

export function defaultFilterForScope(scope: StreamScope): StreamFilter {
  return scope === 'feed' || scope === 'frontpage' || scope === 'saved'
    ? 'all'
    : 'unread'
}

export function coverageCacheKey(kind: CoverageKind, id: number): string {
  return `${kind}:${id}`
}

export function isBrowserOffline(): boolean {
  return typeof navigator !== 'undefined' && navigator.onLine === false
}

export function withItemRead(item: StreamItem, isRead: boolean): StreamItem {
  return {
    ...item,
    is_read: isRead,
    articles: item.articles.map((article) =>
      article.is_read === isRead ? article : { ...article, is_read: isRead },
    ),
  }
}

export function applyArticlesRead(
  cache: Record<number, Article>,
  articleIds: number[],
  isRead: boolean,
): Record<number, Article> {
  let next = cache
  for (const id of articleIds) {
    const article = next[id]
    if (!article || article.is_read === isRead) {
      continue
    }
    if (next === cache) {
      next = { ...cache }
    }
    next[id] = { ...article, is_read: isRead }
  }
  return next
}

export function applyArticlesSaved(
  cache: Record<number, Article>,
  articleIds: number[],
  isSaved: boolean,
): Record<number, Article> {
  let next = cache
  for (const id of articleIds) {
    const article = next[id]
    if (!article || article.is_saved === isSaved) {
      continue
    }
    if (next === cache) {
      next = { ...cache }
    }
    next[id] = { ...article, is_saved: isSaved }
  }
  return next
}

export function withArticleSaved(
  item: StreamItem,
  articleId: number,
  isSaved: boolean,
): StreamItem {
  if (item.kind === 'article' && item.id === articleId) {
    return { ...item, is_saved: isSaved }
  }
  if (!item.articles.some((article) => article.id === articleId)) {
    return item
  }
  const articles = item.articles.map((article) =>
    article.id === articleId ? { ...article, is_saved: isSaved } : article,
  )
  if (item.kind === 'cluster') {
    return {
      ...item,
      is_saved: articles.some((article) => article.is_saved),
      articles,
    }
  }
  return { ...item, articles }
}

export function adjustSavedCounts(
  sidebar: SidebarData | null,
  countDelta: number,
  totalDelta: number,
): SidebarData | null {
  if (!sidebar) return sidebar
  return {
    ...sidebar,
    saved_count: clampZero(sidebar.saved_count + countDelta),
    ...(sidebar.saved_total === undefined ? {} : {
      saved_total: clampZero(sidebar.saved_total + totalDelta),
    }),
  }
}

export function withFeedback<
  T extends { is_dimmed: boolean; feedback_value: -1 | 0 | 1 },
>(target: T, value: -1 | 0 | 1, isDimmed: boolean): T {
  return { ...target, is_dimmed: isDimmed, feedback_value: value }
}

export function adjustSidebarReadCounts(
  sidebar: SidebarData | null,
  item: StreamItem,
  isRead: boolean,
  feedIdOverride?: number,
  savedFlipOverride?: number,
  opts?: {
    articlesCache?: Record<number, Article>
    activeScope?: StreamScope
    activeScopeId?: number | null
    memberArticleId?: number
    memberSocialPlatforms?: string[]
  },
): SidebarData | null {
  if (!sidebar) {
    return sidebar
  }
  const delta = isRead ? -1 : 1
  const manual = item.feed_kind === 'manual'
  const savedCount = savedFlipOverride ?? (item.kind === 'cluster'
    ? item.articles.filter(
        (article) => article.is_saved && article.is_read !== isRead,
      ).length
    : item.is_saved && item.is_read !== isRead ? 1 : 0)
  const savedDelta = savedCount * delta
  const topicIds = new Set(item.topics.map((topic) => topic.id))
  const socialFeedIdByPlatform = new Map<string, number>()
  for (const feed of sidebar.feeds) {
    if (feed.kind !== 'social') continue
    const plat = socialLinkPlatformFromFeedURL(feed.url)
    if (plat) socialFeedIdByPlatform.set(plat, feed.id)
  }
  let activeSocialFeedId: number | undefined
  if (opts?.activeScope === 'feed' && opts.activeScopeId != null) {
    const activeFeed = sidebar.feeds.find((f) => f.id === opts.activeScopeId)
    if (activeFeed?.kind === 'social' && socialLinkPlatformFromFeedURL(activeFeed.url)) {
      activeSocialFeedId = activeFeed.id
    }
  }

  const feedDeltas = new Map<number, number>()
  const recordArticleFeedDeltas = (
    articleId: number,
    feedId: number,
    platforms?: string[],
  ) => {
    const affected = new Set<number>([feedId])
    const resolvedPlatforms =
      platforms ?? opts?.articlesCache?.[articleId]?.social_link_platforms ?? []
    for (const plat of resolvedPlatforms) {
      const socialFeedId = socialFeedIdByPlatform.get(plat.toLowerCase())
      if (socialFeedId !== undefined) affected.add(socialFeedId)
    }
    if (activeSocialFeedId !== undefined) affected.add(activeSocialFeedId)
    for (const fid of affected) {
      feedDeltas.set(fid, (feedDeltas.get(fid) ?? 0) + delta)
    }
  }

  if (feedIdOverride !== undefined) {
    recordArticleFeedDeltas(
      opts?.memberArticleId ?? item.id,
      feedIdOverride,
      opts?.memberSocialPlatforms,
    )
  } else if (item.articles.length > 0) {
    for (const article of item.articles) {
      recordArticleFeedDeltas(
        article.id,
        article.feed_id,
        article.social_link_platforms,
      )
    }
  } else if (item.feed_id !== undefined) {
    recordArticleFeedDeltas(item.id, item.feed_id)
  }
  const hasSocialSignal =
    item.feed_kind === 'social' ||
    item.articles.some(
      (article) =>
        article.feed_kind === 'social' ||
        (article.social_link_platforms?.length ??
          opts?.articlesCache?.[article.id]?.social_link_platforms?.length ??
          0) > 0,
    ) ||
    (opts?.articlesCache?.[item.id]?.social_link_platforms?.length ?? 0) > 0 ||
    opts?.activeScope === 'social' ||
    activeSocialFeedId !== undefined
  return {
    ...sidebar,
    all_unread: manual ? sidebar.all_unread : clampZero(sidebar.all_unread + delta),
    ...(hasSocialSignal && !manual && sidebar.social_unread !== undefined
      ? { social_unread: clampZero(sidebar.social_unread + delta) }
      : {}),
    saved_count: clampZero(sidebar.saved_count + savedDelta),
    topics: manual ? sidebar.topics : sidebar.topics.map((topic) =>
      topicIds.has(topic.id)
        ? { ...topic, unread_count: clampZero(topic.unread_count + delta) }
        : topic,
    ),
    feeds: manual ? sidebar.feeds : sidebar.feeds.map((feed) => {
      const feedDelta = feedDeltas.get(feed.id)
      return feedDelta === undefined
        ? feed
        : { ...feed, unread_count: clampZero(feed.unread_count + feedDelta) }
    }),
  }
}

export function zeroScopeUnread(
  sidebar: SidebarData | null,
  scope: StreamScope,
  scopeId: number | null,
): SidebarData | null {
  if (!sidebar) {
    return sidebar
  }
  if (scope === 'all') {
    return {
      ...sidebar,
      all_unread: 0,
      ...(sidebar.social_unread === undefined ? {} : { social_unread: 0 }),
      topics: sidebar.topics.map((topic) => ({ ...topic, unread_count: 0 })),
      feeds: sidebar.feeds.map((feed) => ({ ...feed, unread_count: 0 })),
    }
  }
  if (scope === 'feed') {
    const unread =
      sidebar.feeds.find((feed) => feed.id === scopeId)?.unread_count ?? 0
    return {
      ...sidebar,
      all_unread: clampZero(sidebar.all_unread - unread),
      feeds: sidebar.feeds.map((feed) =>
        feed.id === scopeId ? { ...feed, unread_count: 0 } : feed,
      ),
    }
  }
  if (scope === 'topic') {
    const unread =
      sidebar.topics.find((topic) => topic.id === scopeId)?.unread_count ?? 0
    return {
      ...sidebar,
      all_unread: clampZero(sidebar.all_unread - unread),
      topics: sidebar.topics.map((topic) =>
        topic.id === scopeId ? { ...topic, unread_count: 0 } : topic,
      ),
    }
  }
  if (scope === 'social') {
    return {
      ...sidebar,
      ...(sidebar.social_unread === undefined ? {} : { social_unread: 0 }),
      feeds: sidebar.feeds.map((feed) =>
        feed.kind === 'social' ? { ...feed, unread_count: 0 } : feed,
      ),
    }
  }
  return sidebar
}

export function applyQueuedMutationsToItems(
  items: StreamItem[],
  mutations: OfflineMutation[],
): StreamItem[] {
  if (mutations.length === 0 || items.length === 0) {
    return items
  }
  let next = items
  for (const m of mutations) {
    if (m.kind === 'article_read') {
      next = next.map((item) => {
        if (item.kind === 'article' && item.id === m.articleId) {
          return withItemRead(item, m.isRead)
        }
        if (!item.articles.some((a) => a.id === m.articleId)) {
          return item
        }
        const members = item.articles.map((a) =>
          a.id === m.articleId ? { ...a, is_read: m.isRead } : a,
        )
        const allRead = members.length > 0 && members.every((a) => a.is_read)
        return { ...item, is_read: allRead, articles: members }
      })
    } else if (m.kind === 'cluster_read') {
      next = next.map((item) =>
        item.kind === 'cluster' && item.id === m.clusterId
          ? withItemRead(item, m.isRead)
          : item,
      )
    } else if (m.kind === 'article_save') {
      next = next.map((item) =>
        withArticleSaved(item, m.articleId, m.isSaved),
      )
    } else if (m.kind === 'feedback') {
      if (m.targetType === 'cluster') {
        next = next.map((item) =>
          item.kind === 'cluster' && item.id === m.targetId
            ? withFeedback(item, m.value, m.value === -1)
            : item,
        )
      } else if (m.targetType === 'article') {
        next = next.map((item) => {
          if (item.kind === 'article' && item.id === m.targetId) {
            return withFeedback(item, m.value, m.value === -1)
          }
          if (!item.articles.some((a) => a.id === m.targetId)) {
            return item
          }
          return {
            ...item,
            articles: item.articles.map((a) =>
              a.id === m.targetId
                ? withFeedback(a, m.value, m.value === -1)
                : a,
            ),
          }
        })
      }
    }
  }
  return next
}

export function applyQueuedMutationsToArticle(
  article: Article,
  mutations: OfflineMutation[],
): Article {
  let next = article
  for (const m of mutations) {
    if (m.kind === 'article_read' && m.articleId === article.id) {
      next = { ...next, is_read: m.isRead }
    } else if (m.kind === 'article_save' && m.articleId === article.id) {
      next = { ...next, is_saved: m.isSaved }
    } else if (
      m.kind === 'feedback' &&
      m.targetType === 'article' &&
      m.targetId === article.id
    ) {
      next = withFeedback(next, m.value, m.value === -1)
    }
  }
  return next
}

export function applyQueuedMutationsToSidebar(
  sidebar: SidebarData | null,
  mutations: OfflineMutation[],
): SidebarData | null {
  if (!sidebar || mutations.length === 0) {
    return sidebar
  }
  let next = sidebar
  for (const m of mutations) {
    if (m.kind === 'feedback' && m.targetType === 'topic') {
      next = {
        ...next,
        topics: next.topics.map((topic) =>
          topic.id === m.targetId
            ? withFeedback(topic, m.value, m.value === -1)
            : topic,
        ),
      }
    }
  }
  return next
}

export function mergeArticlesCache(
  prev: Record<number, Article>,
  incoming: Record<number, Article>,
): Record<number, Article> {
  const keys = Object.keys(incoming)
  if (keys.length === 0) return prev
  let next = prev
  for (const key of keys) {
    const id = Number(key)
    const fresh = incoming[id]
    const existing = prev[id]
    const prevPlats = existing?.social_link_platforms ?? []
    const nextPlats = fresh.social_link_platforms ?? []
    const samePlats =
      prevPlats.length === nextPlats.length &&
      prevPlats.every((p, idx) => p === nextPlats[idx])
    if (
      existing &&
      existing.is_read === fresh.is_read &&
      existing.is_saved === fresh.is_saved &&
      existing.feedback_value === fresh.feedback_value &&
      existing.is_dimmed === fresh.is_dimmed &&
      existing.content_html === fresh.content_html &&
      existing.extracted_html === fresh.extracted_html &&
      samePlats
    ) {
      continue
    }
    if (next === prev) {
      next = { ...prev }
    }
    next[id] = fresh
  }
  return next
}
