import type { StreamQuery } from '../api/client'
import type {
  Article,
  SidebarData,
  StreamItem,
  StreamPage,
  SyncCluster,
  TopicBadge,
} from '../api/types'
import type { LocalCorpus } from './offlineStore'

const SOCIAL_LINK_FEED_PREFIX = 'edition://social-links/'

export function socialLinkPlatformFromFeedURL(feedUrl?: string | null): string | null {
  if (!feedUrl) return null
  const trimmed = feedUrl.trim()
  if (!trimmed.startsWith(SOCIAL_LINK_FEED_PREFIX)) return null
  const plat = trimmed.slice(SOCIAL_LINK_FEED_PREFIX.length).trim().toLowerCase()
  if (!plat || plat.includes('/')) return null
  return plat
}

export function isSocialArticle(article: Article): boolean {
  return (
    article.feed_kind !== 'manual' &&
    (article.feed_kind === 'social' ||
      (article.social_link_platforms?.length ?? 0) > 0)
  )
}

function clamp(value: number, min: number, max: number): number {
  return Math.max(min, Math.min(max, value))
}

/**
 * Mirrors Go ranking.RankScore so local offline ranking matches online
 * ranking across every scope.
 */
export function computeRankScore(
  affinity: number,
  publishedAt: string,
  distinctFeedCount: number,
  nowMs: number = Date.now(),
  followedSharerCount: number = 0,
): number {
  const clamped = clamp(affinity, -1, 1)
  const publishedMs = Date.parse(publishedAt)
  const ageHours = Number.isNaN(publishedMs)
    ? 0
    : Math.max(0, (nowMs - publishedMs) / 3_600_000)
  const feeds = Math.max(1, distinctFeedCount)
  const sharers = Math.max(0, followedSharerCount)
  return (
    2.0 * clamped +
    Math.exp(-ageHours / 36.0) +
    0.35 * Math.log(feeds) +
    0.25 * Math.log1p(sharers)
  )
}

function matchesSearchText(haystack: string, terms: string[]): boolean {
  if (terms.length === 0) return true
  const lower = haystack.toLowerCase()
  return terms.every((term) => lower.includes(term))
}

function articleSearchText(article: Article): string {
  return [
    article.title,
    article.feed_title,
    article.author ?? '',
    article.snippet ?? '',
    article.content_text ?? '',
    article.extracted_text ?? '',
  ].join(' ')
}

function clusterSearchText(cluster: SyncCluster, members: Article[]): string {
  return [
    cluster.headline,
    cluster.overview_html ?? '',
    ...members.map(articleSearchText),
  ].join(' ')
}

function mergeTopicBadges(members: Article[], fallback?: TopicBadge[]): TopicBadge[] {
  const byId = new Map<number, TopicBadge>()
  for (const badge of fallback ?? []) {
    byId.set(badge.id, badge)
  }
  for (const member of members) {
    for (const badge of member.topics ?? []) {
      const existing = byId.get(badge.id)
      if (!existing || badge.confidence > existing.confidence) {
        byId.set(badge.id, badge)
      }
    }
  }
  return [...byId.values()].sort(
    (a, b) =>
      b.confidence - a.confidence || a.name.localeCompare(b.name) || a.id - b.id,
  )
}

export interface ReconciledCorpus {
  sidebar: SidebarData | null
  articlesById: Map<number, Article>
  clusters: SyncCluster[]
}

/**
 * Applies all pending offline outbox mutations on top of the synced corpus so
 * local reads always reflect offline triage (read, save, boost, mute, mark all).
 */
export function reconcileCorpusWithOutbox(corpus: LocalCorpus): ReconciledCorpus {
  const articlesById = new Map<number, Article>()
  for (const article of corpus.articles) {
    articlesById.set(article.id, { ...article })
  }

  const clusterFeedback = new Map<number, -1 | 0 | 1>()
  const clusterReadOverride = new Map<number, boolean>()
  const topicFeedback = new Map<number, -1 | 0 | 1>()
  const deletedArticleIDs = new Set<number>()

  // Build cluster -> member lookup before replaying cluster_read.
  const clusterMembers = new Map<number, number[]>()
  for (const cluster of corpus.clusters) {
    clusterMembers.set(cluster.id, cluster.article_ids ?? [])
  }

  for (const mutation of corpus.outbox) {
    switch (mutation.kind) {
      case 'article_read': {
        const existing = articlesById.get(mutation.articleId)
        if (existing) {
          articlesById.set(mutation.articleId, {
            ...existing,
            is_read: mutation.isRead,
          })
        }
        break
      }
      case 'cluster_read': {
        clusterReadOverride.set(mutation.clusterId, mutation.isRead)
        for (const memberId of clusterMembers.get(mutation.clusterId) ?? []) {
          const existing = articlesById.get(memberId)
          if (existing) {
            articlesById.set(memberId, {
              ...existing,
              is_read: mutation.isRead,
            })
          }
        }
        break
      }
      case 'article_save': {
        const existing = articlesById.get(mutation.articleId)
        if (existing) {
          if (existing.feed_kind === 'manual' && !mutation.isSaved) {
            deletedArticleIDs.add(mutation.articleId)
            articlesById.delete(mutation.articleId)
          } else {
            articlesById.set(mutation.articleId, {
              ...existing,
              is_saved: mutation.isSaved,
            })
          }
        }
        break
      }
      case 'feedback': {
        if (mutation.targetType === 'article') {
          const existing = articlesById.get(mutation.targetId)
          if (existing) {
            articlesById.set(mutation.targetId, {
              ...existing,
              feedback_value: mutation.value,
              is_dimmed: mutation.value === -1,
              affinity_score:
                mutation.value !== 0 ? mutation.value : existing.affinity_score,
            })
          }
        } else if (mutation.targetType === 'cluster') {
          clusterFeedback.set(mutation.targetId, mutation.value)
        } else if (mutation.targetType === 'topic') {
          topicFeedback.set(mutation.targetId, mutation.value)
        }
        break
      }
      case 'mark_all_read': {
        for (const articleId of mutation.articleIds) {
          const existing = articlesById.get(articleId)
          if (existing) {
            articlesById.set(articleId, { ...existing, is_read: true })
          }
        }
        break
      }
    }
  }

  const clusters = corpus.clusters.map((cluster) => {
    const members = (cluster.article_ids ?? [])
      .map((id) => articlesById.get(id))
      .filter((a): a is Article => a !== undefined)
    const fb = clusterFeedback.get(cluster.id) ?? cluster.feedback_value
    const readOverride = clusterReadOverride.get(cluster.id)
    const allRead =
      members.length > 0
        ? members.every((m) => m.is_read)
        : (readOverride ?? cluster.is_read)
    const anySaved = members.some((m) => m.is_saved)
    const anyDimmed = members.some((m) => m.is_dimmed)
    return {
      ...cluster,
      feedback_value: fb,
      is_read: allRead,
      is_saved: anySaved,
      is_dimmed: fb === -1 || anyDimmed,
      affinity_score: fb !== 0 ? fb : cluster.affinity_score,
      topics: mergeTopicBadges(members, cluster.topics),
    }
  })

  // Apply topic feedback mutations onto sidebar and adjust counts for any local
  // read/save deltas relative to the un-mutated corpus.
  let sidebar: SidebarData | null = corpus.sidebar
    ? {
        ...corpus.sidebar,
        topics: corpus.sidebar.topics.map((topic) => {
          const fb = topicFeedback.get(topic.id)
          if (fb === undefined) return { ...topic }
          return {
            ...topic,
            feedback_value: fb,
            is_dimmed: fb === -1,
          }
        }),
        feeds: corpus.sidebar.feeds.map((feed) => ({ ...feed })),
      }
    : null

  if (sidebar && corpus.outbox.length > 0) {
    // Recompute saved_count and feed/topic/all_unread deltas from changed items
    // so sidebar counts stay accurate after offline reloads.
    const originalById = new Map<number, Article>()
    for (const a of corpus.articles) originalById.set(a.id, a)

    const clusteredOriginal = new Set<number>()
    const clusterOrigRead = new Map<number, boolean>()
    for (const c of corpus.clusters) {
      clusterOrigRead.set(c.id, c.is_read)
      for (const id of c.article_ids ?? []) clusteredOriginal.add(id)
    }

    let allDelta = 0
    let socialDelta = 0
    let savedDelta = 0
    let savedTotalDelta = 0
    const topicDeltas = new Map<number, number>()
    const feedDeltas = new Map<number, number>()
    const socialFeedIdByPlatform = new Map<string, number>()
    for (const feed of sidebar.feeds) {
      if (feed.kind !== 'social') continue
      const plat = socialLinkPlatformFromFeedURL(feed.url)
      if (plat) {
        socialFeedIdByPlatform.set(plat, feed.id)
      }
    }

    for (const [id, nextArticle] of articlesById) {
      const prevArticle = originalById.get(id)
      if (!prevArticle) continue
      const wasUnreadSaved = prevArticle.is_saved && !prevArticle.is_read
      const isUnreadSaved = nextArticle.is_saved && !nextArticle.is_read
      if (wasUnreadSaved !== isUnreadSaved) {
        savedDelta += isUnreadSaved ? 1 : -1
      }
      if (prevArticle.is_saved !== nextArticle.is_saved) {
        savedTotalDelta += nextArticle.is_saved ? 1 : -1
      }
      if (nextArticle.feed_kind !== 'manual' &&
          prevArticle.is_read !== nextArticle.is_read) {
        const d = nextArticle.is_read ? -1 : 1
        const affectedFeedIds = new Set<number>([nextArticle.feed_id])
        for (const plat of nextArticle.social_link_platforms ?? []) {
          const socialFeedId = socialFeedIdByPlatform.get(plat.toLowerCase())
          if (socialFeedId !== undefined) {
            affectedFeedIds.add(socialFeedId)
          }
        }
        for (const fid of affectedFeedIds) {
          feedDeltas.set(fid, (feedDeltas.get(fid) ?? 0) + d)
        }
        if (!clusteredOriginal.has(id)) {
          allDelta += d
          if (isSocialArticle(nextArticle)) {
            socialDelta += d
          }
          for (const badge of nextArticle.topics ?? []) {
            topicDeltas.set(badge.id, (topicDeltas.get(badge.id) ?? 0) + d)
          }
        }
      }
    }
    for (const id of deletedArticleIDs) {
      const prevArticle = originalById.get(id)
      if (prevArticle?.is_saved && !prevArticle.is_read) {
        savedDelta -= 1
      }
      if (prevArticle?.is_saved) {
        savedTotalDelta -= 1
      }
    }

    for (const cluster of clusters) {
      const prevRead = clusterOrigRead.get(cluster.id)
      if (prevRead !== undefined && prevRead !== cluster.is_read) {
        const d = cluster.is_read ? -1 : 1
        allDelta += d
        const members = (cluster.article_ids ?? [])
          .map((id) => articlesById.get(id))
          .filter((a): a is Article => a !== undefined)
        if (members.some(isSocialArticle)) {
          socialDelta += d
        }
        for (const badge of cluster.topics ?? []) {
          topicDeltas.set(badge.id, (topicDeltas.get(badge.id) ?? 0) + d)
        }
      }
    }

    sidebar = {
      ...sidebar,
      all_unread: Math.max(0, sidebar.all_unread + allDelta),
      ...(sidebar.social_unread === undefined
        ? {}
        : {
            social_unread: Math.max(0, sidebar.social_unread + socialDelta),
          }),
      saved_count: Math.max(0, sidebar.saved_count + savedDelta),
      ...(sidebar.saved_total === undefined
        ? {}
        : {
            saved_total: Math.max(0, sidebar.saved_total + savedTotalDelta),
          }),
      topics: sidebar.topics.map((topic) => {
        const d = topicDeltas.get(topic.id) ?? 0
        return d === 0
          ? topic
          : { ...topic, unread_count: Math.max(0, topic.unread_count + d) }
      }),
      feeds: sidebar.feeds.map((feed) => {
        const d = feedDeltas.get(feed.id) ?? 0
        return d === 0
          ? feed
          : { ...feed, unread_count: Math.max(0, feed.unread_count + d) }
      }),
    }
  }

  return { sidebar, articlesById, clusters }
}

export function articleToStreamItem(article: Article, nowMs: number): StreamItem {
  return {
    kind: 'article',
    id: article.id,
    headline: article.title,
    snippet: article.snippet,
    preview_html: article.preview_html,
    image_url: article.image_url,
    published_at: article.published_at,
    feed_id: article.feed_id,
    feed_title: article.feed_title,
    feed_kind: article.feed_kind,
    url: article.url,
    author: article.author,
    is_read: article.is_read,
    is_saved: article.is_saved,
    saved_at: article.saved_at,
    note: article.note,
    extraction_status: article.extraction_status,
    is_dimmed: article.is_dimmed,
    affinity_score: article.affinity_score,
    rank_score: computeRankScore(
      article.affinity_score,
      article.published_at,
      1,
      nowMs,
      article.followed_sharer_count ?? 0,
    ),
    feedback_value: article.feedback_value,
    distinct_feed_count: 1,
    article_count: 1,
    topics: article.topics ?? [],
    articles: [article],
  }
}

/**
 * Executes any Edition StreamQuery (scope, topic, feed, saved, sort, filter,
 * full-text search) entirely against the synced local IndexedDB corpus.
 */
export function queryLocalStream(
  corpus: LocalCorpus,
  query: StreamQuery,
  nowMs: number = Date.now(),
): { page: StreamPage; sidebar: SidebarData | null; articles: Record<number, Article> } {
  const reconciled = reconcileCorpusWithOutbox(corpus)
  const sort = query.sort ?? 'ranked'
  const filter = query.filter ?? 'unread'
  const searchTerms = (query.q ?? '')
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .filter(Boolean)

  const clusteredArticleIDs = new Set<number>()
  for (const cluster of reconciled.clusters) {
    for (const id of cluster.article_ids ?? []) {
      clusteredArticleIDs.add(id)
    }
  }

  const items: StreamItem[] = []

  if (query.scope === 'all' || query.scope === 'topic' || query.scope === 'social') {
    for (const cluster of reconciled.clusters) {
      const members = (cluster.article_ids ?? [])
        .map((id) => reconciled.articlesById.get(id))
        .filter((a): a is Article => a !== undefined)
      if (members.length === 0) continue

      if (query.scope === 'topic' && query.id != null) {
        const hasTopic = (cluster.topics ?? []).some((t) => t.id === query.id)
        if (!hasTopic) continue
      }
      if (query.scope === 'social' && !members.some(isSocialArticle)) continue
      if (filter === 'unread' && cluster.is_read) continue
      if (
        searchTerms.length > 0 &&
        !matchesSearchText(clusterSearchText(cluster, members), searchTerms)
      ) {
        continue
      }

      items.push({
        kind: 'cluster',
        id: cluster.id,
        headline: cluster.headline,
        overview_html: cluster.overview_html,
        image_url: cluster.image_url,
        published_at: cluster.published_at,
        is_read: cluster.is_read,
        is_saved: cluster.is_saved,
        is_dimmed: cluster.is_dimmed,
        affinity_score: cluster.affinity_score,
        rank_score: computeRankScore(
          cluster.affinity_score,
          cluster.published_at,
          cluster.independent_source_count != null && cluster.independent_source_count > 0
            ? cluster.independent_source_count
            : cluster.distinct_feed_count,
          nowMs,
          cluster.followed_sharer_count ?? 0,
        ),
        feedback_value: cluster.feedback_value,
        distinct_feed_count: cluster.distinct_feed_count,
        independent_source_count: cluster.independent_source_count,
        article_count: members.length,
        topics: cluster.topics ?? [],
        articles: members,
      })
    }

    for (const article of reconciled.articlesById.values()) {
      if (clusteredArticleIDs.has(article.id)) continue
      if (article.feed_kind === 'manual') continue
      if (query.scope === 'topic' && query.id != null) {
        const hasTopic = (article.topics ?? []).some((t) => t.id === query.id)
        if (!hasTopic) continue
      }
      if (query.scope === 'social' && !isSocialArticle(article)) continue
      if (filter === 'unread' && article.is_read) continue
      if (
        searchTerms.length > 0 &&
        !matchesSearchText(articleSearchText(article), searchTerms)
      ) {
        continue
      }
      items.push(articleToStreamItem(article, nowMs))
    }
  } else if (query.scope === 'feed' && query.id != null) {
    const targetFeed = reconciled.sidebar?.feeds.find((f) => f.id === query.id)
    const socialLinkPlat =
      targetFeed?.kind === 'social'
        ? socialLinkPlatformFromFeedURL(targetFeed.url)
        : null
    for (const article of reconciled.articlesById.values()) {
      if (article.feed_kind === 'manual') continue
      const matchesFeed = socialLinkPlat
        ? article.feed_id === query.id ||
          (article.social_link_platforms?.some(
            (plat) => plat.toLowerCase() === socialLinkPlat,
          ) ??
            false)
        : article.feed_id === query.id
      if (!matchesFeed) continue
      if (filter === 'unread' && article.is_read) continue
      if (
        searchTerms.length > 0 &&
        !matchesSearchText(articleSearchText(article), searchTerms)
      ) {
        continue
      }
      items.push(articleToStreamItem(article, nowMs))
    }
  } else if (query.scope === 'saved') {
    for (const article of reconciled.articlesById.values()) {
      if (!article.is_saved) continue
      if (filter === 'unread' && article.is_read) continue
      if (
        searchTerms.length > 0 &&
        !matchesSearchText(articleSearchText(article), searchTerms)
      ) {
        continue
      }
      items.push(articleToStreamItem(article, nowMs))
    }
  }

  items.sort((a, b) => {
    if (sort === 'ranked') {
      if (a.is_dimmed !== b.is_dimmed) return a.is_dimmed ? 1 : -1
      if (a.rank_score !== b.rank_score) return b.rank_score - a.rank_score
    }
    const saved = query.scope === 'saved'
    const aTime = Date.parse(saved ? (a.saved_at ?? a.published_at) : a.published_at) || 0
    const bTime = Date.parse(saved ? (b.saved_at ?? b.published_at) : b.published_at) || 0
    if (aTime !== bTime) return bTime - aTime
    return b.id - a.id
  })

  const limit = query.limit ?? 100
  const sliced = items.slice(0, limit)
  const articlesMap: Record<number, Article> = {}
  for (const [id, article] of reconciled.articlesById) {
    articlesMap[id] = article
  }

  return {
    page: {
      items: sliced,
      has_more: items.length > sliced.length,
    },
    sidebar: reconciled.sidebar,
    articles: articlesMap,
  }
}
