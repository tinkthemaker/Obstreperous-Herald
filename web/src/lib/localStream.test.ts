import scoreFixtures from '../../../internal/ranking/testdata/scores.json'
import { describe, expect, it } from 'vitest'
import type { Article, SidebarData, SyncCluster } from '../api/types'
import { computeRankScore, queryLocalStream } from './localStream'
import type { LocalCorpus } from './offlineStore'

const NOW = Date.parse('2026-11-28T12:00:00Z')

function makeArticle(id: number, overrides: Partial<Article> = {}): Article {
  return {
    id,
    feed_id: 1,
    feed_title: 'Techmeme',
    guid: `guid-${id}`,
    url: `https://example.com/${id}`,
    title: `Article ${id}`,
    snippet: `Snippet ${id}`,
    content_text: `Body text for article ${id}`,
    published_at: '2026-11-28T10:00:00Z',
    fetched_at: '2026-11-28T10:05:00Z',
    is_read: false,
    is_saved: false,
    is_dimmed: false,
    affinity_score: 0,
    feedback_value: 0,
    topics: [],
    ...overrides,
  }
}

const sidebar: SidebarData = {
  all_unread: 3,
  saved_count: 1,
  topics: [
    {
      id: 7,
      slug: 'photo',
      name: 'Photography',
      description: 'Cameras',
      unread_count: 2,
      feedback_value: 0,
      is_dimmed: false,
      sort_score: 2,
    },
    {
      id: 8,
      slug: 'ai',
      name: 'AI',
      description: 'AI news',
      unread_count: 1,
      feedback_value: 0,
      is_dimmed: false,
      sort_score: 1,
    },
  ],
  feeds: [
    {
      id: 1,
      kind: 'rss',
      title: 'Techmeme',
      url: 'https://techmeme.example/feed',
      unread_count: 2,
      error_count: 0,
      paused: false,
    },
    {
      id: 2,
      kind: 'rss',
      title: 'Leica Rumors',
      url: 'https://leica.example/feed',
      unread_count: 2,
      error_count: 0,
      paused: false,
    },
  ],
  categories: [],
}

const cluster: SyncCluster = {
  id: 100,
  headline: 'Leica Q3 firmware 5.0 released',
  overview_html: '<p>Focus bracketing arrives.</p>',
  published_at: '2026-11-28T11:00:00Z',
  updated_at: '2026-11-28T11:05:00Z',
  is_read: false,
  is_saved: false,
  is_dimmed: false,
  affinity_score: 0.2,
  feedback_value: 0,
  distinct_feed_count: 2,
  article_count: 2,
  topics: [{ id: 7, slug: 'photo', name: 'Photography', confidence: 0.9 }],
  article_ids: [10, 11],
}

const baseCorpus: LocalCorpus = {
  sidebar,
  clusters: [cluster],
  articles: [
    makeArticle(10, {
      feed_id: 2,
      feed_title: 'Leica Rumors',
      title: 'Leica Q3 firmware',
      topics: [{ id: 7, slug: 'photo', name: 'Photography', confidence: 0.9 }],
    }),
    makeArticle(11, {
      feed_id: 1,
      feed_title: 'Techmeme',
      title: 'Leica update coverage',
      topics: [{ id: 7, slug: 'photo', name: 'Photography', confidence: 0.8 }],
    }),
    makeArticle(20, {
      feed_id: 1,
      feed_title: 'Techmeme',
      title: 'OpenAI ships new reasoning model',
      published_at: '2026-11-28T11:30:00Z',
      topics: [{ id: 8, slug: 'ai', name: 'AI', confidence: 0.95 }],
    }),
    makeArticle(30, {
      feed_id: 2,
      feed_title: 'Leica Rumors',
      title: 'Saved camera guide',
      is_read: true,
      is_saved: true,
      published_at: '2026-11-20T09:00:00Z',
      topics: [{ id: 7, slug: 'photo', name: 'Photography', confidence: 0.85 }],
    }),
  ],
  syncMeta: null,
  outbox: [],
}

describe('queryLocalStream', () => {
  it('carries independent source counts and leaves older cached stories unknown', () => {
    const query = { scope: 'all', sort: 'ranked', filter: 'unread' } as const
    const counted = queryLocalStream(
      { ...baseCorpus, clusters: [{ ...cluster, independent_source_count: 1 }] },
      query,
      NOW,
    )
    expect(counted.page.items[0].independent_source_count).toBe(1)
    const cached = queryLocalStream(baseCorpus, query, NOW)
    expect(cached.page.items[0].independent_source_count).toBeUndefined()
  })

  it('filters by topic, feed, saved, unread/all, and full-text search offline', () => {
    // All unread: cluster 100 + standalone 20 (article 30 is read, 10 & 11 are clustered).
    const allUnread = queryLocalStream(
      baseCorpus,
      { scope: 'all', sort: 'ranked', filter: 'unread' },
      NOW,
    )
    expect(allUnread.page.items.map((i) => `${i.kind}:${i.id}`)).toEqual([
      'cluster:100',
      'article:20',
    ])

    // Topic filter: Photography -> only cluster 100 when unread; includes 30 when filter='all'.
    const photoUnread = queryLocalStream(
      baseCorpus,
      { scope: 'topic', id: 7, sort: 'ranked', filter: 'unread' },
      NOW,
    )
    expect(photoUnread.page.items.map((i) => `${i.kind}:${i.id}`)).toEqual([
      'cluster:100',
    ])

    const photoAll = queryLocalStream(
      baseCorpus,
      { scope: 'topic', id: 7, sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(photoAll.page.items.map((i) => `${i.kind}:${i.id}`)).toEqual([
      'cluster:100',
      'article:30',
    ])

    // Feed filter: Leica Rumors shows flat articles including clustered member 10.
    const feedItems = queryLocalStream(
      baseCorpus,
      { scope: 'feed', id: 2, sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(feedItems.page.items.map((i) => i.id)).toEqual([10, 30])

    // Saved scope honors unread: article 30 is read, so it is archived.
    const saved = queryLocalStream(
      baseCorpus,
      { scope: 'saved', sort: 'chrono', filter: 'unread' },
      NOW,
    )
    expect(saved.page.items.map((i) => i.id)).toEqual([])

    const savedAll = queryLocalStream(
      baseCorpus,
      { scope: 'saved', sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(savedAll.page.items.map((i) => i.id)).toEqual([30])

    // Offline full-text search matches across headlines and overview text.
    const search = queryLocalStream(
      baseCorpus,
      { scope: 'all', sort: 'ranked', filter: 'all', q: 'focus bracketing' },
      NOW,
    )
    expect(search.page.items.map((i) => `${i.kind}:${i.id}`)).toEqual([
      'cluster:100',
    ])
  })

  it('reconciles queued outbox mutations (read, mute, save, mark_all_read) and sidebar counts', () => {
    const withOutbox: LocalCorpus = {
      ...baseCorpus,
      outbox: [
        {
          key: 'feedback:cluster:100',
          kind: 'feedback',
          targetType: 'cluster',
          targetId: 100,
          value: -1,
          updatedAt: NOW - 3000,
        },
        {
          key: 'article_save:20',
          kind: 'article_save',
          articleId: 20,
          isSaved: true,
          updatedAt: NOW - 2000,
        },
        {
          key: 'mark_all_read:topic:8',
          kind: 'mark_all_read',
          scope: 'topic',
          scopeId: 8,
          beforeTimestamp: '2026-11-28T12:00:00Z',
          articleIds: [20],
          updatedAt: NOW - 1000,
        },
      ],
    }

    // Ranked all stories puts muted cluster 100 below unmuted article 20.
    const rankedAll = queryLocalStream(
      withOutbox,
      { scope: 'all', sort: 'ranked', filter: 'all' },
      NOW,
    )
    expect(rankedAll.page.items[0].id).toBe(20)
    expect(rankedAll.page.items[0].is_read).toBe(true)
    expect(rankedAll.page.items[0].is_saved).toBe(true)
    expect(rankedAll.page.items[rankedAll.page.items.length - 1]).toMatchObject({
      kind: 'cluster',
      id: 100,
      is_dimmed: true,
    })

    // Sidebar counts reflect offline mark_all_read and offline save.
    expect(rankedAll.sidebar?.all_unread).toBe(2)
    // Article 20 ends saved but read, so the unread saved count is unchanged.
    expect(rankedAll.sidebar?.saved_count).toBe(1)
    expect(rankedAll.sidebar?.topics.find((t) => t.id === 8)?.unread_count).toBe(0)
  })

  it('filters saved scope by unread/all and orders by saved_at descending', () => {
    const savedCorpus: LocalCorpus = {
      ...baseCorpus,
      sidebar: { ...sidebar, saved_count: 2, saved_total: 3 },
      clusters: [],
      articles: [
        makeArticle(41, {
          is_saved: true,
          saved_at: '2026-11-20T09:00:00Z',
          published_at: '2026-11-28T11:00:00Z',
        }),
        makeArticle(42, {
          is_saved: true,
          is_read: true,
          saved_at: '2026-11-29T09:00:00Z',
          published_at: '2026-11-01T09:00:00Z',
        }),
        makeArticle(43, {
          is_saved: true,
          saved_at: '2026-11-27T09:00:00Z',
          published_at: '2026-01-01T09:00:00Z',
          note: 'Weekend read',
          extraction_status: 'ok',
          feed_kind: 'rss',
        }),
      ],
    }

    const unread = queryLocalStream(
      savedCorpus,
      { scope: 'saved', sort: 'chrono', filter: 'unread' },
      NOW,
    )
    expect(unread.page.items.map((item) => item.id)).toEqual([43, 41])
    expect(unread.page.items[0]).toMatchObject({
      feed_kind: 'rss',
      saved_at: '2026-11-27T09:00:00Z',
      note: 'Weekend read',
      extraction_status: 'ok',
    })

    const all = queryLocalStream(
      savedCorpus,
      { scope: 'saved', sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(all.page.items.map((item) => item.id)).toEqual([42, 43, 41])
  })

  it('isolates manual feed articles from all/topic streams and unread deltas', () => {
    const manual = makeArticle(50, {
      feed_id: 9,
      feed_title: 'Saved URLs',
      feed_kind: 'manual',
      is_saved: true,
      saved_at: '2026-11-28T09:30:00Z',
      note: 'Read later',
      topics: [{ id: 7, slug: 'photo', name: 'Photography', confidence: 0.9 }],
    })
    const rss = makeArticle(60, {
      topics: [{ id: 7, slug: 'photo', name: 'Photography', confidence: 0.9 }],
    })
    const manualCorpus: LocalCorpus = {
      ...baseCorpus,
      sidebar: { ...sidebar, all_unread: 1, saved_count: 1, saved_total: 1 },
      clusters: [],
      articles: [manual, rss],
      outbox: [
        {
          key: 'article_read:50',
          kind: 'article_read',
          articleId: 50,
          isRead: true,
          updatedAt: NOW,
        },
      ],
    }

    const all = queryLocalStream(
      manualCorpus,
      { scope: 'all', sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(all.page.items.map((item) => item.id)).toEqual([60])

    const topic = queryLocalStream(
      manualCorpus,
      { scope: 'topic', id: 7, sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(topic.page.items.map((item) => item.id)).toEqual([60])

    const saved = queryLocalStream(
      manualCorpus,
      { scope: 'saved', sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(saved.page.items.map((item) => item.id)).toEqual([50])
    expect(saved.page.items[0].is_read).toBe(true)

    // Reading a manual bookmark changes neither all_unread, topics, nor feeds.
    expect(saved.sidebar?.all_unread).toBe(1)
    expect(saved.sidebar?.topics.find((t) => t.id === 7)?.unread_count).toBe(2)
    expect(saved.sidebar?.feeds.find((f) => f.id === 1)?.unread_count).toBe(2)
    // It does archive the saved item, so the unread saved count drops.
    expect(saved.sidebar?.saved_count).toBe(0)
  })

  it('counts unread saved items and removes unsaved manual rows offline', () => {
    const unread = makeArticle(70, { saved_at: '2026-11-29T09:00:00Z' })
    const read = makeArticle(71, {
      is_read: true,
      saved_at: '2026-11-28T09:00:00Z',
    })
    const manualSaved = makeArticle(72, {
      feed_id: 9,
      feed_title: 'Saved URLs',
      feed_kind: 'manual',
      is_saved: true,
      saved_at: '2026-11-28T09:30:00Z',
    })
    const saveCorpus: LocalCorpus = {
      ...baseCorpus,
      sidebar: { ...sidebar, saved_count: 1, saved_total: 1 },
      clusters: [],
      articles: [unread, read, manualSaved],
      outbox: [
        {
          key: 'article_save:70',
          kind: 'article_save',
          articleId: 70,
          isSaved: true,
          updatedAt: NOW - 2000,
        },
        {
          key: 'article_save:71',
          kind: 'article_save',
          articleId: 71,
          isSaved: true,
          updatedAt: NOW - 1000,
        },
        {
          key: 'article_save:72',
          kind: 'article_save',
          articleId: 72,
          isSaved: false,
          updatedAt: NOW,
        },
      ],
    }

    const saved = queryLocalStream(
      saveCorpus,
      { scope: 'saved', sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(saved.page.items.map((item) => item.id)).toEqual([70, 71])
    expect(saved.sidebar?.saved_count).toBe(1)
    expect(saved.articles[72]).toBeUndefined()
  })

  it('keeps saved_total in sync with queued save and unsave mutations', () => {
    const unsavedCorpus: LocalCorpus = {
      ...baseCorpus,
      sidebar: { ...sidebar, saved_count: 2, saved_total: 3 },
      clusters: [],
      articles: [
        makeArticle(70, { is_saved: true, saved_at: '2026-11-29T09:00:00Z' }),
        makeArticle(72, {
          feed_id: 9,
          feed_title: 'Saved URLs',
          feed_kind: 'manual',
          is_saved: true,
          saved_at: '2026-11-28T09:30:00Z',
        }),
      ],
      outbox: [
        {
          key: 'article_save:72',
          kind: 'article_save',
          articleId: 72,
          isSaved: false,
          updatedAt: NOW - 1000,
        },
      ],
    }

    const unsaved = queryLocalStream(
      unsavedCorpus,
      { scope: 'saved', sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(unsaved.page.items.map((item) => item.id)).toEqual([70])
    expect(unsaved.sidebar?.saved_count).toBe(1)
    expect(unsaved.sidebar?.saved_total).toBe(2)

    const savedCorpus: LocalCorpus = {
      ...baseCorpus,
      sidebar: { ...sidebar, saved_count: 1, saved_total: 2 },
      clusters: [],
      articles: [
        makeArticle(70, { is_saved: true, saved_at: '2026-11-29T09:00:00Z' }),
        makeArticle(73),
      ],
      outbox: [
        {
          key: 'article_save:73',
          kind: 'article_save',
          articleId: 73,
          isSaved: true,
          updatedAt: NOW,
        },
      ],
    }

    const saved = queryLocalStream(
      savedCorpus,
      { scope: 'saved', sort: 'chrono', filter: 'all' },
      NOW,
    )
    expect(saved.page.items.map((item) => item.id).sort()).toEqual([70, 73])
    expect(saved.sidebar?.saved_count).toBe(2)
    expect(saved.sidebar?.saved_total).toBe(3)
  })

  it('matches per-platform social link feeds, offline social scope, and decrements both RSS and X Links unread counts', () => {
    const socialSidebar: SidebarData = {
      all_unread: 4,
      saved_count: 0,
      social_unread: 3,
      social_connected: true,
      topics: [],
      feeds: [
        {
          id: 1,
          kind: 'rss',
          title: 'Techmeme',
          url: 'https://techmeme.example/feed',
          unread_count: 2,
          error_count: 0,
          paused: false,
        },
        {
          id: 50,
          kind: 'social',
          title: 'X Links',
          url: 'edition://social-links/x',
          category_id: 9,
          category_name: 'Social Links',
          unread_count: 2,
          error_count: 0,
          paused: false,
        },
        {
          id: 51,
          kind: 'social',
          title: 'Threads Links',
          url: 'edition://social-links/threads',
          category_id: 9,
          category_name: 'Social Links',
          unread_count: 1,
          error_count: 0,
          paused: false,
        },
      ],
      categories: [{ id: 9, name: 'Social Links' }],
    }

    const socialCorpus: LocalCorpus = {
      sidebar: socialSidebar,
      clusters: [
        {
          id: 200,
          headline: 'Clustered X Story',
          published_at: '2026-11-28T11:30:00Z',
          updated_at: '2026-11-28T11:30:00Z',
          is_read: false,
          is_saved: false,
          is_dimmed: false,
          affinity_score: 0.1,
          feedback_value: 0,
          distinct_feed_count: 1,
          article_count: 1,
          article_ids: [81],
        },
      ],
      articles: [
        makeArticle(80, {
          feed_id: 50,
          feed_kind: 'social',
          feed_title: 'Ars Technica',
          title: 'Promoted X Link',
          published_at: '2026-11-28T11:00:00Z',
          social_link_platforms: ['x'],
        }),
        makeArticle(81, {
          feed_id: 1,
          feed_kind: 'rss',
          feed_title: 'Techmeme',
          title: 'RSS Article Shared on X',
          published_at: '2026-11-28T10:30:00Z',
          social_link_platforms: ['x'],
        }),
        makeArticle(82, {
          feed_id: 1,
          feed_kind: 'rss',
          feed_title: 'Techmeme',
          title: 'RSS Article Shared on Threads',
          published_at: '2026-11-28T10:15:00Z',
          social_link_platforms: ['threads'],
        }),
        makeArticle(83, {
          feed_id: 1,
          feed_kind: 'rss',
          feed_title: 'Techmeme',
          title: 'Plain RSS Article',
          published_at: '2026-11-28T10:00:00Z',
        }),
        makeArticle(84, {
          feed_id: 99,
          feed_kind: 'manual',
          feed_title: 'Saved URLs',
          title: 'Manual Bookmark',
          is_saved: true,
          social_link_platforms: ['x'],
        }),
      ],
      syncMeta: null,
      outbox: [],
    }

    // scope: 'feed' targeting edition://social-links/x includes both promoted 80 and RSS 81.
    const xFeedResult = queryLocalStream(
      socialCorpus,
      { scope: 'feed', id: 50, sort: 'chrono', filter: 'unread' },
      NOW,
    )
    expect(xFeedResult.page.items.map((item) => item.id)).toEqual([80, 81])

    // scope: 'social' matches cluster 200 (member 81 has ['x']), promoted 80, and threads-shared 82 (excluding plain 83 and manual 84).
    const socialResult = queryLocalStream(
      socialCorpus,
      { scope: 'social', sort: 'chrono', filter: 'unread' },
      NOW,
    )
    expect(socialResult.page.items.map((item) => `${item.kind}:${item.id}`)).toEqual([
      'cluster:200',
      'article:80',
      'article:82',
    ])

    // Reading RSS article 81 (shared on X) decrements Techmeme, X Links, all_unread, and social_unread;
    // reading promoted article 80 (feed_id: 50 and social_link_platforms: ['x']) decrements X Links only once.
    const afterReads = queryLocalStream(
      {
        ...socialCorpus,
        outbox: [
          {
            key: 'article_read:81',
            kind: 'article_read',
            articleId: 81,
            isRead: true,
            updatedAt: NOW - 1000,
          },
          {
            key: 'article_read:80',
            kind: 'article_read',
            articleId: 80,
            isRead: true,
            updatedAt: NOW,
          },
        ],
      },
      { scope: 'feed', id: 50, sort: 'chrono', filter: 'unread' },
      NOW,
    )
    expect(afterReads.page.items).toEqual([])
    expect(afterReads.sidebar?.feeds.find((f) => f.id === 1)?.unread_count).toBe(1)
    expect(afterReads.sidebar?.feeds.find((f) => f.id === 50)?.unread_count).toBe(0)
    expect(afterReads.sidebar?.feeds.find((f) => f.id === 51)?.unread_count).toBe(1)
    expect(afterReads.sidebar?.all_unread).toBe(2)
    expect(afterReads.sidebar?.social_unread).toBe(1)
  })
})

describe('computeRankScore', () => {
  it('matches shared ranking fixtures to 1e-9', () => {
    const nowMs = Date.parse('2026-12-21T12:00:00Z')
    expect(scoreFixtures.length).toBeGreaterThan(0)
    for (const tc of scoreFixtures) {
      const publishedAt = new Date(nowMs - tc.age_hours * 3_600_000).toISOString()
      const got = computeRankScore(
        tc.affinity,
        publishedAt,
        tc.distinct_feed_count,
        nowMs,
        tc.followed_sharer_count,
      )
      expect(Math.abs(got - tc.expected), tc.name).toBeLessThanOrEqual(1e-9)
    }
  })

  it('defaults missing followed_sharer_count to 0 and boosts articles and clusters that have it', () => {
    const publishedAt = '2026-11-28T11:00:00Z'
    const boostedCorpus: LocalCorpus = {
      ...baseCorpus,
      clusters: [
        { ...cluster, id: 100, headline: 'Unshared cluster', followed_sharer_count: undefined },
        { ...cluster, id: 101, headline: 'Shared cluster', followed_sharer_count: 3, article_ids: [12] },
      ],
      articles: [
        makeArticle(10, { feed_id: 2, published_at: publishedAt }),
        makeArticle(11, { feed_id: 1, published_at: publishedAt }),
        makeArticle(12, { feed_id: 1, published_at: publishedAt }),
        makeArticle(20, { title: 'Unshared article', published_at: publishedAt }),
        makeArticle(21, { title: 'Shared article', published_at: publishedAt, followed_sharer_count: 4 }),
      ],
    }

    const result = queryLocalStream(
      boostedCorpus,
      { scope: 'all', sort: 'ranked', filter: 'unread' },
      NOW,
    )
    expect(result.page.items.map((i) => `${i.kind}:${i.id}`)).toEqual([
      'cluster:101',
      'cluster:100',
      'article:21',
      'article:20',
    ])
    const unsharedCluster = result.page.items.find((i) => i.kind === 'cluster' && i.id === 100)!
    const unsharedArticle = result.page.items.find((i) => i.kind === 'article' && i.id === 20)!
    expect(unsharedCluster.rank_score).toBeCloseTo(
      computeRankScore(cluster.affinity_score, cluster.published_at, cluster.distinct_feed_count, NOW, 0),
      9,
    )
    expect(unsharedArticle.rank_score).toBeCloseTo(
      computeRankScore(0, publishedAt, 1, NOW, 0),
      9,
    )
  })

  it('prefers independent_source_count over distinct_feed_count and falls back when unset', () => {
    const publishedAt = '2026-11-28T11:00:00Z'
    const testCorpus: LocalCorpus = {
      ...baseCorpus,
      clusters: [
        {
          ...cluster,
          id: 201,
          headline: 'Syndicated cluster',
          distinct_feed_count: 6,
          independent_source_count: 2,
          article_ids: [10],
        },
        {
          ...cluster,
          id: 202,
          headline: 'Independent cluster',
          distinct_feed_count: 4,
          independent_source_count: 4,
          article_ids: [11],
        },
        {
          ...cluster,
          id: 203,
          headline: 'Uncounted cluster',
          distinct_feed_count: 3,
          independent_source_count: undefined,
          article_ids: [12],
        },
      ],
      articles: [
        makeArticle(10, { feed_id: 1, published_at: publishedAt }),
        makeArticle(11, { feed_id: 2, published_at: publishedAt }),
        makeArticle(12, { feed_id: 3, published_at: publishedAt }),
      ],
    }

    const result = queryLocalStream(
      testCorpus,
      { scope: 'all', sort: 'ranked', filter: 'unread' },
      NOW,
    )
    expect(result.page.items.map((i) => i.id)).toEqual([202, 203, 201])
    const uncounted = result.page.items.find((i) => i.id === 203)!
    expect(uncounted.rank_score).toBeCloseTo(
      computeRankScore(cluster.affinity_score, cluster.published_at, 3, NOW, 0),
      9,
    )
  })
})
