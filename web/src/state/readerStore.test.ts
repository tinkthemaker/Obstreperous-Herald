import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type {
  Article,
  AuthStatus,
  Edition,
  LatestEditionResponse,
  PasskeyRecord,
  PreviousCoverage,
  SidebarData,
  StreamItem,
  StreamPage,
  StoryVoicesSummary,
  SyncSnapshot,
  TopicBadge,
} from '../api/types'
import { createMemoryOfflineStore } from '../lib/offlineStore'
import { queryLocalStream } from '../lib/localStream'
import {
  isPasskeySupported,
  startPasskeyLogin,
  startPasskeyRegistration,
} from '../lib/webauthn'
import { useReaderStore } from './readerStore'

vi.mock('../lib/webauthn', () => ({
  isPasskeySupported: vi.fn(() => false),
  startPasskeyLogin: vi.fn(),
  startPasskeyRegistration: vi.fn(),
}))

type FetchRoute = (context: { url: URL; init?: RequestInit }) => Response | Promise<Response>
type Routes = Record<string, FetchRoute>

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T
}

function jsonResponse(body: unknown, status = 200): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  } as unknown as Response
}

function installFetch(routes: Routes) {
  const mock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const raw =
      typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    const url = new URL(raw, 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    const key = `${method} ${url.pathname}`
    const route = routes[key]
    if (!route) {
      return Promise.reject(new Error(`No mock route for ${key}`))
    }
    return Promise.resolve(route({ url, init }))
  })
  vi.stubGlobal('fetch', mock)
  return mock
}

function postBodies(
  fetchMock: ReturnType<typeof installFetch>,
  path: string,
): unknown[] {
  return fetchMock.mock.calls
    .filter(
      ([input, init]) =>
        String(input) === path &&
        (init?.method ?? 'GET').toUpperCase() === 'POST',
    )
    .map(([, init]) => JSON.parse(String(init?.body)))
}

function streamCalls(fetchMock: ReturnType<typeof installFetch>) {
  return fetchMock.mock.calls.filter(([input]) =>
    String(input).startsWith('/api/stream'),
  )
}

const authFixture: AuthStatus = { auth_enabled: false, authenticated: true }

function topicBadge(id: number, slug: string, name: string): TopicBadge {
  return { id, slug, name, confidence: 0.9 }
}

function articleFixture(id: number, feedId: number, title: string): Article {
  return {
    id,
    feed_id: feedId,
    feed_title: `Feed ${feedId}`,
    guid: `guid-${id}`,
    url: `https://example.com/${id}`,
    title,
    published_at: '2026-11-27T10:00:00Z',
    fetched_at: '2026-11-27T10:05:00Z',
    is_read: false,
    is_saved: false,
    is_dimmed: false,
    affinity_score: 0,
    feedback_value: 0,
    topics: [],
  }
}

const nixieBadge = topicBadge(7, 'nixie', 'Nixie')
const otherBadge = topicBadge(9, 'other', 'Other')

const sidebarFixture: SidebarData = {
  all_unread: 2,
  saved_count: 0,
  saved_total: 0,
  topics: [
    {
      id: 7,
      slug: 'nixie',
      name: 'Nixie',
      description: '',
      unread_count: 1,
      feedback_value: 0,
      is_dimmed: false,
      sort_score: 1,
    },
    {
      id: 9,
      slug: 'other',
      name: 'Other',
      description: '',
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
      title: 'Feed One',
      url: 'https://example.com/one',
      unread_count: 2,
      error_count: 0,
      paused: false,
    },
    {
      id: 2,
      kind: 'rss',
      title: 'Feed Two',
      url: 'https://example.com/two',
      unread_count: 1,
      error_count: 0,
      paused: false,
    },
  ],
  categories: [],
}

const clusterItem: StreamItem = {
  kind: 'cluster',
  id: 100,
  headline: 'Cluster One',
  published_at: '2026-11-27T10:00:00Z',
  is_read: false,
  is_saved: false,
  is_dimmed: false,
  affinity_score: 0.5,
  rank_score: 0.9,
  feedback_value: 0,
  distinct_feed_count: 1,
  article_count: 2,
  topics: [nixieBadge],
  articles: [articleFixture(10, 1, 'Article Ten'), articleFixture(11, 1, 'Article Eleven')],
}

const articleItem: StreamItem = {
  kind: 'article',
  id: 20,
  headline: 'Article Twenty',
  published_at: '2026-11-27T09:00:00Z',
  feed_id: 2,
  feed_title: 'Feed Two',
  url: 'https://example.com/20',
  is_read: false,
  is_saved: false,
  is_dimmed: false,
  affinity_score: 0.2,
  rank_score: 0.4,
  feedback_value: 0,
  distinct_feed_count: 1,
  article_count: 1,
  topics: [otherBadge],
  articles: [articleFixture(20, 2, 'Article Twenty')],
}

const manualArticleFixture: Article = {
  ...articleFixture(40, 3, 'Manual bookmark'),
  feed_kind: 'manual',
  feed_title: 'Saved URLs',
  is_saved: true,
  saved_at: '2026-11-28T09:00:00Z',
  note: 'Later',
  extraction_status: 'ok',
  topics: [nixieBadge],
}

const manualItemFixture: StreamItem = {
  kind: 'article',
  id: 40,
  headline: 'Manual bookmark',
  published_at: '2026-11-28T09:00:00Z',
  feed_id: 3,
  feed_title: 'Saved URLs',
  feed_kind: 'manual',
  url: 'https://example.com/40',
  is_read: false,
  is_saved: true,
  saved_at: '2026-11-28T09:00:00Z',
  note: 'Later',
  extraction_status: 'ok',
  is_dimmed: false,
  affinity_score: 0,
  rank_score: 0.2,
  feedback_value: 0,
  distinct_feed_count: 1,
  article_count: 1,
  topics: [nixieBadge],
  articles: [manualArticleFixture],
}

const streamPageFixture: StreamPage = {
  items: [clusterItem, articleItem],
  next_cursor: 'cursor-1',
  has_more: true,
}

function standaloneItem(id: number, feedId: number): StreamItem {
  return {
    kind: 'article',
    id,
    headline: `Standalone ${id}`,
    published_at: '2026-11-27T09:00:00Z',
    feed_id: feedId,
    feed_title: `Feed ${feedId}`,
    url: `https://example.com/${id}`,
    is_read: false,
    is_saved: false,
    is_dimmed: false,
    affinity_score: 0.1,
    rank_score: 0.1,
    feedback_value: 0,
    distinct_feed_count: 1,
    article_count: 1,
    topics: [],
    articles: [],
  }
}

function makeEdition(id: number, overrides: Partial<Edition> = {}): Edition {
  return {
    id,
    cadence: 'edition',
    title: `Edition ${id}`,
    period_start: '2026-11-28T00:00:00Z',
    period_end: '2026-11-29T00:00:00Z',
    source_article_count: 12,
    created_at: '2026-11-29T00:05:00Z',
    summary_md: 'Morning summary',
    summary_html: '<p>Morning summary</p>',
    topic_briefs: [],
    ...overrides,
  }
}

const previousCoverageFixture: PreviousCoverage = {
  items: [
    {
      kind: 'cluster',
      id: 55,
      article_id: 550,
      headline: 'Earlier Coverage',
      feed_title: 'History Feed',
      source_count: 2,
      url: 'https://example.com/earlier',
      snippet: 'Earlier snippet',
      published_at: '2026-11-01T09:00:00Z',
      is_read: false,
      confidence: 0.88,
    },
  ],
  cached: true,
  embedded_coverage_pct: 42,
}

function readerRoutes(overrides: Routes = {}): Routes {
  return {
    'GET /api/auth/status': () => jsonResponse(clone(authFixture)),
    'GET /api/sidebar': () => jsonResponse(clone(sidebarFixture)),
    'GET /api/stream': () => jsonResponse(clone(streamPageFixture)),
    'GET /api/editions/latest': () =>
      jsonResponse({ edition: null, generating: false, ai_enabled: true }),
    'GET /api/editions': () => jsonResponse([]),
    ...overrides,
  }
}

async function renderLoadedStore() {
  const hook = renderHook(() => useReaderStore())
  await waitFor(() => expect(hook.result.current.authLoading).toBe(false))
  act(() => {
    hook.result.current.selectScope('all', null)
  })
  await act(async () => {
    await hook.result.current.refresh()
  })
  return hook
}

function findItem(items: StreamItem[], kind: StreamItem['kind'], id: number): StreamItem {
  const item = items.find((candidate) => candidate.kind === kind && candidate.id === id)
  if (!item) {
    throw new Error(`Expected ${kind} ${id} in stream`)
  }
  return item
}

describe('useReaderStore', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    vi.mocked(isPasskeySupported).mockReturnValue(false)
    vi.mocked(startPasskeyLogin).mockReset()
    vi.mocked(startPasskeyRegistration).mockReset()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('TestOptimisticReadAndRollbackOnFailure', async () => {
    let settleRead: { resolve: (response: Response) => void; reject: (error: unknown) => void }
    const readResponse = new Promise<Response>((resolve, reject) => {
      settleRead = { resolve, reject }
    })
    installFetch(
      readerRoutes({
        'POST /api/clusters/100/read': () => readResponse,
      }),
    )

    const { result } = await renderLoadedStore()
    const cluster = findItem(result.current.items, 'cluster', 100)
    expect(cluster.is_read).toBe(false)

    let mutation!: Promise<void>
    act(() => {
      mutation = result.current.toggleClusterRead(100, { item: cluster })
    })

    const optimistic = findItem(result.current.items, 'cluster', 100)
    expect(optimistic.is_read).toBe(true)
    expect(optimistic.articles.every((member) => member.is_read)).toBe(true)
    expect(result.current.sidebar?.all_unread).toBe(1)
    expect(result.current.sidebar?.topics.find((topic) => topic.id === 7)?.unread_count).toBe(0)
    expect(result.current.sidebar?.feeds.find((feed) => feed.id === 1)?.unread_count).toBe(0)

    await act(async () => {
      settleRead!.reject(new Error('network down'))
      await mutation
    })

    const rolledBack = findItem(result.current.items, 'cluster', 100)
    expect(rolledBack.is_read).toBe(false)
    expect(rolledBack.articles.every((member) => !member.is_read)).toBe(true)
    expect(result.current.sidebar?.all_unread).toBe(2)
    expect(result.current.sidebar?.topics.find((topic) => topic.id === 7)?.unread_count).toBe(1)
    expect(result.current.sidebar?.feeds.find((feed) => feed.id === 1)?.unread_count).toBe(2)
    expect(result.current.error).toBeTruthy()
    expect(result.current.error).not.toContain('network down')
  })

  it('TestSoftDimDoesNotMarkRead', async () => {
    installFetch(
      readerRoutes({
        'POST /api/feedback': () =>
          jsonResponse({
            target_type: 'cluster',
            target_id: 100,
            value: -1,
            is_dimmed: true,
          }),
      }),
    )

    const { result } = await renderLoadedStore()

    await act(async () => {
      await result.current.setFeedback('cluster', 100, -1)
    })

    const item = findItem(result.current.items, 'cluster', 100)
    expect(item.is_dimmed).toBe(true)
    expect(item.feedback_value).toBe(-1)
    expect(item.is_read).toBe(false)
    expect(result.current.sidebar?.all_unread).toBe(2)
    expect(result.current.error).toBeNull()
  })

  it('TestSortFilterScopeQueryParams', async () => {
    const fetchMock = installFetch(readerRoutes())
    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))

    act(() => {
      result.current.selectScope('topic', 7)
      result.current.setSort('chrono')
      result.current.setFilter('all')
      result.current.setQuery('nixie')
    })
    await act(async () => {
      await result.current.refresh()
    })

    const streamCalls = fetchMock.mock.calls.filter(([input]) =>
      String(input).startsWith('/api/stream'),
    )
    expect(streamCalls.length).toBeGreaterThan(0)
    const lastCall = streamCalls[streamCalls.length - 1]
    const url = new URL(String(lastCall[0]), 'http://localhost')
    expect(url.searchParams.get('scope')).toBe('topic')
    expect(url.searchParams.get('id')).toBe('7')
    expect(url.searchParams.get('sort')).toBe('chrono')
    expect(url.searchParams.get('filter')).toBe('all')
    expect(url.searchParams.get('q')).toBe('nixie')
  })

  it('TestDefaultScopeFiltersForTopicFeedSavedAndAll', async () => {
    const fetchMock = installFetch(readerRoutes())
    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))

    expect(result.current.scope).toBe('frontpage')
    expect(result.current.filter).toBe('all')

    act(() => {
      result.current.selectScope('topic', 7)
    })
    expect(result.current.scope).toBe('topic')
    expect(result.current.scopeId).toBe(7)
    expect(result.current.filter).toBe('unread')

    act(() => {
      result.current.selectScope('feed', 1)
    })
    expect(result.current.scope).toBe('feed')
    expect(result.current.filter).toBe('all')

    act(() => {
      result.current.selectScope('saved', null)
    })
    expect(result.current.filter).toBe('all')
    expect(result.current.sort).toBe('chrono')

    act(() => {
      result.current.setFilter('unread')
    })
    expect(result.current.filter).toBe('unread')

    act(() => {
      result.current.selectScope('saved', null)
    })
    expect(result.current.filter).toBe('all')

    act(() => {
      result.current.selectScope('all', null)
    })
    expect(result.current.scope).toBe('all')
    expect(result.current.filter).toBe('unread')
    expect(result.current.sort).toBe('ranked')

    act(() => {
      result.current.selectScope('saved', null)
    })
    expect(result.current.sort).toBe('chrono')

    act(() => {
      result.current.selectScope('feed', 1)
    })
    expect(result.current.sort).toBe('chrono')

    act(() => {
      result.current.selectScope('saved', null)
    })
    act(() => {
      result.current.selectScope('topic', 7)
    })
    expect(result.current.filter).toBe('unread')
    expect(result.current.sort).toBe('ranked')

    fetchMock.mockClear()
    act(() => {
      result.current.selectScope('frontpage', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(fetchMock.mock.calls).not.toHaveLength(0)
    expect(
      fetchMock.mock.calls.some(([input]) => String(input).startsWith('/api/stream')),
    ).toBe(false)
  })

  it('TestSavedScopeDefaultsToAllShowingReadSavesAndUnreadFilterExcludesThem', async () => {
    const readSavedItem: StreamItem = {
      ...articleItem,
      is_read: true,
      is_saved: true,
      saved_at: '2026-11-28T12:00:00Z',
    }
    const fetchMock = installFetch(
      readerRoutes({
        'POST /api/articles/20/read': () =>
          jsonResponse({ article_id: 20, is_read: true }),
        'POST /api/articles/20/save': () =>
          jsonResponse({ article_id: 20, is_saved: true }),
        'GET /api/stream': ({ url }) => {
          if (url.searchParams.get('scope') !== 'saved') {
            return jsonResponse(clone(streamPageFixture))
          }
          return jsonResponse({
            items:
              url.searchParams.get('filter') === 'unread'
                ? [clone(manualItemFixture)]
                : [clone(readSavedItem), clone(manualItemFixture)],
            next_cursor: null,
            has_more: false,
          })
        },
      }),
    )

    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('all', null)
    })
    await act(async () => {
      await result.current.refresh()
    })

    // Reading then saving keeps the article read, so it must still be visible.
    await act(async () => {
      await result.current.toggleArticleRead(20, true)
    })
    await act(async () => {
      await result.current.toggleSave(20, true)
    })

    act(() => {
      result.current.selectScope('saved', null)
    })
    expect(result.current.filter).toBe('all')
    expect(result.current.sort).toBe('chrono')
    await act(async () => {
      await result.current.refresh()
    })

    const savedUrls = () =>
      streamCalls(fetchMock)
        .map(([input]) => new URL(String(input), 'http://localhost'))
        .filter((url) => url.searchParams.get('scope') === 'saved')
    expect(savedUrls().at(-1)?.searchParams.get('filter')).toBe('all')
    expect(result.current.items.map((item) => item.id)).toEqual([20, 40])

    act(() => {
      result.current.setFilter('unread')
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(savedUrls().at(-1)?.searchParams.get('filter')).toBe('unread')
    expect(result.current.items.map((item) => item.id)).toEqual([40])
  })

  it('TestEditionRefreshPollsUntilCompleteAndHydratesOffline', async () => {
    const offlineStore = createMemoryOfflineStore()
    const editionOne = makeEdition(1)
    const editionTwo = makeEdition(2, { title: 'Edition 2' })
    const latestResponses: LatestEditionResponse[] = [
      { edition: clone(editionOne), generating: false, ai_enabled: true },
      { edition: clone(editionOne), generating: true, ai_enabled: true },
      { edition: clone(editionOne), generating: true, ai_enabled: true },
      { edition: clone(editionTwo), generating: false, ai_enabled: true },
    ]
    let latestCalls = 0
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/editions/latest': () =>
          jsonResponse(
            clone(
              latestResponses[
                Math.min(latestCalls++, latestResponses.length - 1)
              ],
            ),
          ),
        'POST /api/editions/refresh': () =>
          jsonResponse({ status: 'queued' }, 202),
      }),
    )

    const { result, unmount } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    await waitFor(() => expect(result.current.edition?.id).toBe(1))
    expect(latestCalls).toBe(1)

    vi.useFakeTimers()
    try {
      await act(async () => {
        await result.current.refreshEdition()
      })
      expect(result.current.editionGenerating).toBe(true)
      expect(result.current.aiEnabled).toBe(true)

      await act(async () => {
        await vi.advanceTimersByTimeAsync(4000)
      })
      expect(result.current.editionGenerating).toBe(true)
      expect(latestCalls).toBe(2)

      await act(async () => {
        await vi.advanceTimersByTimeAsync(4000)
      })
      expect(result.current.editionGenerating).toBe(true)
      expect(latestCalls).toBe(3)

      await act(async () => {
        await vi.advanceTimersByTimeAsync(4000)
      })
      expect(result.current.editionGenerating).toBe(false)
      expect(result.current.edition?.id).toBe(2)
      expect((await offlineStore.loadLatestEdition())?.id).toBe(2)
    } finally {
      unmount()
      vi.useRealTimers()
    }

    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => false)
    try {
      const latestCallsBefore = fetchMock.mock.calls.filter(
        ([input]) => String(input) === '/api/editions/latest',
      ).length
      const offlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() =>
        expect(offlineHook.result.current.edition?.id).toBe(2),
      )
      expect(offlineHook.result.current.editionGenerating).toBe(false)
      const latestCallsAfter = fetchMock.mock.calls.filter(
        ([input]) => String(input) === '/api/editions/latest',
      ).length
      expect(latestCallsAfter).toBe(latestCallsBefore)
      offlineHook.unmount()
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestLoadPreviousCoverageCachesPerTargetAndServesOfflineColdBoot', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => online)
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/clusters/100/previous-coverage': ({ url }) =>
          jsonResponse({
            ...clone(previousCoverageFixture),
            cached: url.searchParams.get('refresh') !== '1',
          }),
      }),
    )

    try {
      const { result, unmount } = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(result.current.authLoading).toBe(false))

      await act(async () => {
        await result.current.loadPreviousCoverage('cluster', 100)
      })
      expect(
        result.current.previousCoverageByKey['cluster:100']?.items[0]?.headline,
      ).toBe('Earlier Coverage')
      expect(result.current.loadingCoverageKeys['cluster:100']).toBeUndefined()
      expect(result.current.coverageErrorsByKey['cluster:100']).toBeUndefined()
      expect(
        (await offlineStore.loadPreviousCoverage('cluster:100'))?.items[0]?.headline,
      ).toBe('Earlier Coverage')

      await act(async () => {
        await result.current.loadPreviousCoverage('cluster', 100, true)
      })
      const coverageCalls = fetchMock.mock.calls.filter(([input]) =>
        String(input).startsWith('/api/clusters/100/previous-coverage'),
      )
      expect(coverageCalls).toHaveLength(2)
      expect(String(coverageCalls[1][0])).toContain('refresh=1')
      unmount()

      online = false
      const offlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() =>
        expect(offlineHook.result.current.authLoading).toBe(false),
      )
      await act(async () => {
        await offlineHook.result.current.loadPreviousCoverage('cluster', 100)
      })
      expect(
        offlineHook.result.current.previousCoverageByKey['cluster:100']
          ?.items[0]?.headline,
      ).toBe('Earlier Coverage')
      offlineHook.unmount()
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('does not save a comparison that arrives while signing out', async () => {
    const memory = createMemoryOfflineStore()
    let reply: (response: Response) => void = () => {}
    const offlineStore = {
      ...memory,
      async clearAll() {
        await memory.clearAll()
        // The reply lands after the wipe but before sign-out has finished.
        reply(jsonResponse({ cluster_id: 100, status: 'none', groups: [] }))
        await new Promise((resolve) => setTimeout(resolve, 0))
      },
    }
    installFetch(
      readerRoutes({
        'POST /api/auth/logout': () => jsonResponse({}),
        'GET /api/clusters/100/comparison': () =>
          new Promise<Response>((resolve) => {
            reply = resolve
          }),
      }),
    )
    const { result, unmount } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => void result.current.loadComparison(100))
    await waitFor(() => expect(result.current.loadingComparisonIds[100]).toBe(true))
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0))
      await result.current.logout()
    })
    expect(await memory.loadComparison(100)).toBeNull()
    expect(result.current.comparisonsById).toEqual({})
    unmount()
  })

  it('TestMarkAllReadUndo', async () => {
    const fetchMock = installFetch(
      readerRoutes({
        'POST /api/stream/mark-all-read': () =>
          jsonResponse({ affected_article_ids: [10, 11, 20] }),
        'POST /api/articles/read-bulk': () =>
          jsonResponse({ affected_article_ids: [10, 11, 20] }),
      }),
    )

    const { result } = await renderLoadedStore()

    await act(async () => {
      await result.current.markAllRead()
    })

    expect(result.current.items.every((item) => item.is_read)).toBe(true)
    expect(result.current.canUndoMarkAll).toBe(true)
    expect(result.current.unreadBeforeMarkAll).toBe(2)
    expect(result.current.toast?.message).toBe('Marked 3 articles read')
    expect(result.current.toast?.undo).toBeTypeOf('function')

    await act(async () => {
      await result.current.undoMarkAllRead()
    })

    const bulkCall = fetchMock.mock.calls.find(
      ([input, init]) =>
        String(input) === '/api/articles/read-bulk' && init?.method === 'POST',
    )
    expect(bulkCall).toBeDefined()
    const body = JSON.parse(String(bulkCall![1]?.body)) as {
      article_ids: number[]
      is_read: boolean
    }
    expect(body.article_ids).toEqual([10, 11, 20])
    expect(body.is_read).toBe(false)
    expect(result.current.items.every((item) => !item.is_read)).toBe(true)
    expect(result.current.canUndoMarkAll).toBe(false)
  })

  it('TestMarkAllReadNoAffectedArticlesShowsNoUnreadToastWithoutUndo', async () => {
    installFetch(
      readerRoutes({
        'POST /api/stream/mark-all-read': () =>
          jsonResponse({ affected_article_ids: [] }),
      }),
    )

    const { result } = await renderLoadedStore()

    await act(async () => {
      await result.current.markAllRead()
    })

    expect(result.current.toast?.message).toBe('No unread articles to mark read')
    expect(result.current.toast?.undo).toBeUndefined()
    expect(result.current.canUndoMarkAll).toBe(false)
  })

  it('TestMarkTopicReadUsesTopicScopeAndRefreshesSidebar', async () => {
    const fetchMock = installFetch(
      readerRoutes({
        'POST /api/stream/mark-all-read': () =>
          jsonResponse({ affected_article_ids: [] }),
      }),
    )

    const { result } = await renderLoadedStore()
    expect(
      result.current.sidebar?.topics.find((topic) => topic.id === 7)
        ?.unread_count,
    ).toBe(1)

    await act(async () => {
      await result.current.markTopicRead(7)
    })

    const call = fetchMock.mock.calls.find(
      ([input, init]) =>
        String(input) === '/api/stream/mark-all-read' &&
        init?.method === 'POST',
    )
    expect(call).toBeDefined()
    const body = JSON.parse(String(call![1]?.body)) as {
      scope: string
      id: number
      before_timestamp: string
    }
    expect(body.scope).toBe('topic')
    expect(body.id).toBe(7)
    expect(Number.isNaN(Date.parse(body.before_timestamp))).toBe(false)
    expect(result.current.toast?.message).toBe('Marked Nixie read')
    expect(result.current.error).toBeNull()
  })

  it('TestOfflineMarkTopicReadQueuesMutation', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => online)
    installFetch(readerRoutes())

    try {
      const { result, unmount } = renderHook(() =>
        useReaderStore(offlineStore),
      )
      await waitFor(() => expect(result.current.authLoading).toBe(false))
      act(() => {
        result.current.selectScope('all', null)
      })
      await act(async () => {
        await result.current.refresh()
      })
      await waitFor(() =>
        expect(
          result.current.sidebar?.topics.find((topic) => topic.id === 9),
        ).toBeDefined(),
      )

      online = false
      await act(async () => {
        await result.current.markTopicRead(9)
      })

      expect(result.current.pendingSyncCount).toBe(1)
      expect(result.current.toast?.message).toBe(
        'Marked Other read (will sync when online)',
      )
      unmount()
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestPrefetchCachesArticleBodies', async () => {
    const prefetchPage: StreamPage = {
      items: [standaloneItem(21, 2), standaloneItem(22, 2), standaloneItem(23, 2)],
      has_more: false,
    }
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': () => jsonResponse(clone(prefetchPage)),
        'GET /api/articles/21': () =>
          jsonResponse(articleFixture(21, 2, 'Fetched Twenty One')),
        'GET /api/articles/22': () =>
          jsonResponse(articleFixture(22, 2, 'Fetched Twenty Two')),
        'GET /api/articles/23': () => Promise.reject(new Error('prefetch exploded')),
      }),
    )

    const { result } = await renderLoadedStore()

    await act(async () => {
      await result.current.prefetchArticles(0, 2)
    })

    expect(result.current.getCachedArticle(21)?.title).toBe('Fetched Twenty One')
    expect(result.current.getCachedArticle(22)?.title).toBe('Fetched Twenty Two')

    await act(async () => {
      await result.current.prefetchArticles(0, 2)
    })
    const refetched = fetchMock.mock.calls.filter(([input]) =>
      String(input).startsWith('/api/articles/21'),
    )
    expect(refetched).toHaveLength(1)

    await act(async () => {
      await result.current.prefetchArticles(2, 1)
    })

    expect(result.current.getCachedArticle(23)).toBeUndefined()
    expect(result.current.error).toBeNull()
  })

  it('TestLogin401AndLogoutTransitions', async () => {
    let loginStatus = 401
    let loginBody: unknown = { error: 'invalid password' }
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/login': () => jsonResponse(loginBody, loginStatus),
        'POST /api/auth/logout': () => jsonResponse({}),
      }),
    )

    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    expect(result.current.auth).toEqual({ auth_enabled: true, authenticated: false })

    let accepted = true
    await act(async () => {
      accepted = await result.current.login('wrong')
    })
    expect(accepted).toBe(false)
    expect(result.current.auth).toEqual({ auth_enabled: true, authenticated: false })
    expect(result.current.error).toBeNull()

    loginStatus = 200
    loginBody = { auth_enabled: true, authenticated: true }
    await act(async () => {
      accepted = await result.current.login('right')
    })
    expect(accepted).toBe(true)
    expect(result.current.auth).toEqual({ auth_enabled: true, authenticated: true })

    await act(async () => {
      await result.current.logout()
    })
    expect(result.current.auth).toEqual({ auth_enabled: true, authenticated: false })
  })

  it('TestLoginRateLimitAndNetworkErrorsStayVisible', async () => {
    let mode: 'rate-limit' | 'network' = 'rate-limit'
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/login': () => {
          if (mode === 'network') {
            return Promise.reject(new Error('Network offline'))
          }
          return jsonResponse(
            { error: 'Too many sign-in attempts. Try again in 60 seconds.' },
            429,
          )
        },
      }),
    )

    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))

    let accepted = true
    await act(async () => {
      accepted = await result.current.login('wrong')
    })
    expect(accepted).toBe(false)
    expect(result.current.error).toBe(
      'Too many sign-in attempts. Try again in 60 seconds.',
    )
    expect(result.current.auth).toEqual({
      auth_enabled: true,
      authenticated: false,
    })

    mode = 'network'
    await act(async () => {
      accepted = await result.current.login('wrong')
    })
    expect(accepted).toBe(false)
    expect(result.current.error).toBe('Network offline')
    expect(result.current.auth).toEqual({
      auth_enabled: true,
      authenticated: false,
    })
  })

  it('TestAuthVerifiedTracksServerVerificationAndOfflineMode', async () => {
    let settleAuth!: (response: Response) => void
    const authResponse = new Promise<Response>((resolve) => {
      settleAuth = resolve
    })
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () => authResponse,
      }),
    )

    const { result, unmount } = renderHook(() => useReaderStore())
    expect(result.current.authVerified).toBe(false)

    await act(async () => {
      settleAuth(jsonResponse(clone(authFixture)))
      await authResponse
    })
    await waitFor(() => expect(result.current.authVerified).toBe(true))
    unmount()

    const offlineStore = createMemoryOfflineStore()
    await offlineStore.saveAuth({ auth_enabled: true, authenticated: true })
    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => false)
    try {
      const offlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() =>
        expect(offlineHook.result.current.authVerified).toBe(true),
      )
      expect(offlineHook.result.current.auth).toMatchObject({
        auth_enabled: true,
        authenticated: true,
      })
      offlineHook.unmount()
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestLoadMoreAppendsAndAdvancesCursor', async () => {
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('cursor') === 'cursor-1'
            ? jsonResponse({ items: [standaloneItem(30, 1)], has_more: false })
            : jsonResponse(clone(streamPageFixture)),
      }),
    )

    const { result } = await renderLoadedStore()
    expect(result.current.items).toHaveLength(2)
    expect(result.current.hasMore).toBe(true)

    await act(async () => {
      await result.current.loadMore()
    })

    expect(result.current.items.map((item) => item.id)).toEqual([100, 20, 30])
    expect(result.current.hasMore).toBe(false)
    const streamCalls = fetchMock.mock.calls.filter(([input]) =>
      String(input).startsWith('/api/stream'),
    )
    expect(String(streamCalls[streamCalls.length - 1][0])).toContain('cursor=cursor-1')
  })

  it('TestLoadMoreDeduplicatesOverlappingItems', async () => {
    installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('cursor') === 'cursor-1'
            ? jsonResponse({
                items: [clone(clusterItem), standaloneItem(30, 1)],
                next_cursor: 'cursor-2',
                has_more: false,
              })
            : jsonResponse(clone(streamPageFixture)),
      }),
    )

    const { result } = await renderLoadedStore()

    await act(async () => {
      await result.current.loadMore()
    })

    expect(
      result.current.items.map((item) => `${item.kind}:${item.id}`),
    ).toEqual(['cluster:100', 'article:20', 'article:30'])
    expect(result.current.loadMoreError).toBeNull()
  })

  it('TestLoadMoreFailureSetsLoadMoreErrorUntilRetry', async () => {
    let failing = true
    installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) => {
          if (url.searchParams.get('cursor') !== 'cursor-1') {
            return jsonResponse(clone(streamPageFixture))
          }
          return failing
            ? Promise.reject(new Error('network blip'))
            : jsonResponse({
                items: [standaloneItem(30, 1)],
                next_cursor: 'cursor-2',
                has_more: false,
              })
        },
      }),
    )

    const { result } = await renderLoadedStore()

    await act(async () => {
      await result.current.loadMore()
    })
    expect(result.current.loadMoreError).toBeTruthy()
    expect(result.current.error).toBeTruthy()
    expect(result.current.items).toHaveLength(2)

    failing = false
    await act(async () => {
      await result.current.loadMore()
    })
    expect(result.current.loadMoreError).toBeNull()
    expect(result.current.items).toHaveLength(3)
  })

  it('TestLoadMoreDiscardsStaleResponseAfterScopeChange', async () => {
    let settleStalePage!: (response: Response) => void
    const stalePage = new Promise<Response>((resolve) => {
      settleStalePage = resolve
    })
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) => {
          if (url.searchParams.get('cursor') === 'cursor-1') {
            return stalePage
          }
          if (url.searchParams.get('cursor') === 'topic-cursor') {
            return jsonResponse({
              items: [standaloneItem(41, 1)],
              has_more: false,
            })
          }
          if (url.searchParams.get('scope') === 'topic') {
            return jsonResponse({
              items: [standaloneItem(40, 1)],
              next_cursor: 'topic-cursor',
              has_more: true,
            })
          }
          return jsonResponse(clone(streamPageFixture))
        },
      }),
    )

    const { result } = await renderLoadedStore()
    expect(result.current.hasMore).toBe(true)

    let staleLoad!: Promise<void>
    act(() => {
      staleLoad = result.current.loadMore()
    })
    expect(result.current.loadingMore).toBe(true)

    act(() => {
      result.current.selectScope('topic', 7)
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(result.current.items.map((item) => item.id)).toEqual([40])
    expect(result.current.hasMore).toBe(true)

    await act(async () => {
      settleStalePage(
        jsonResponse({
          items: [standaloneItem(30, 1)],
          next_cursor: 'cursor-2',
          has_more: false,
        }),
      )
      await staleLoad
    })

    expect(result.current.items.map((item) => item.id)).toEqual([40])
    expect(result.current.hasMore).toBe(true)
    expect(result.current.loadMoreError).toBeNull()
    expect(result.current.error).toBeNull()
    expect(result.current.loadingMore).toBe(false)

    // The stale response must not replace the new scope's cursor either.
    await act(async () => {
      await result.current.loadMore()
    })
    const streamCalls = fetchMock.mock.calls.filter(([input]) =>
      String(input).startsWith('/api/stream'),
    )
    expect(String(streamCalls[streamCalls.length - 1][0])).toContain(
      'cursor=topic-cursor',
    )
    expect(result.current.items.map((item) => item.id)).toEqual([40, 41])
  })

  it('TestMarkAllReadWholeFeedSendsAllFlagZeroesSidebarAndToastsAffectedCount', async () => {
    let settleMark!: (response: Response) => void
    const markResponse = new Promise<Response>((resolve) => {
      settleMark = resolve
    })
    const fetchMock = installFetch(
      readerRoutes({
        'POST /api/stream/mark-all-read': () => markResponse,
      }),
    )

    const { result } = await renderLoadedStore()
    act(() => {
      result.current.selectScope('feed', 1)
    })
    await act(async () => {
      await result.current.refresh()
    })

    let markPromise!: Promise<void>
    act(() => {
      markPromise = result.current.markAllRead()
    })

    expect(
      result.current.sidebar?.feeds.find((feed) => feed.id === 1)?.unread_count,
    ).toBe(0)
    expect(result.current.sidebar?.all_unread).toBe(0)
    expect(result.current.items.every((item) => item.is_read)).toBe(true)

    await act(async () => {
      settleMark(
        jsonResponse({
          affected_article_ids: Array.from({ length: 67 }, (_, index) => index + 1),
        }),
      )
      await markPromise
    })

    const body = postBodies(fetchMock, '/api/stream/mark-all-read')[0] as {
      scope: string
      id: number
      all: boolean
    }
    expect(body.scope).toBe('feed')
    expect(body.id).toBe(1)
    expect(body.all).toBe(true)
    expect(result.current.toast?.message).toBe('Marked 67 articles read')
  })

  it('TestMarkAllReadWholeTopicZeroesTopicUnreadOptimistically', async () => {
    let settleMark!: (response: Response) => void
    const markResponse = new Promise<Response>((resolve) => {
      settleMark = resolve
    })
    installFetch(
      readerRoutes({
        'POST /api/stream/mark-all-read': () => markResponse,
      }),
    )

    const { result } = await renderLoadedStore()
    act(() => {
      result.current.selectScope('topic', 7)
    })
    await act(async () => {
      await result.current.refresh()
    })

    let markPromise!: Promise<void>
    act(() => {
      markPromise = result.current.markAllRead()
    })

    expect(
      result.current.sidebar?.topics.find((topic) => topic.id === 7)?.unread_count,
    ).toBe(0)
    expect(
      result.current.sidebar?.topics.find((topic) => topic.id === 9)?.unread_count,
    ).toBe(1)
    expect(result.current.sidebar?.all_unread).toBe(1)

    await act(async () => {
      settleMark(jsonResponse({ affected_article_ids: [10, 11] }))
      await markPromise
    })
    expect(result.current.toast?.message).toBe('Marked 2 articles read')
  })

  it('TestMarkLoadedReadMarksOnlyLoadedUnreadArticlesAndSupportsUndo', async () => {
    let settleBulk!: (response: Response) => void
    const bulkResponse = new Promise<Response>((resolve) => {
      settleBulk = resolve
    })
    const fetchMock = installFetch(
      readerRoutes({
        'POST /api/articles/read-bulk': () => bulkResponse,
      }),
    )

    const { result } = await renderLoadedStore()

    let markPromise!: Promise<void>
    act(() => {
      markPromise = result.current.markLoadedRead()
    })

    expect(result.current.items.every((item) => item.is_read)).toBe(true)
    expect(result.current.sidebar?.all_unread).toBe(0)

    await act(async () => {
      settleBulk(jsonResponse({ affected_article_ids: [10, 11, 20] }))
      await markPromise
    })

    expect(postBodies(fetchMock, '/api/articles/read-bulk')[0]).toEqual({
      article_ids: [10, 11, 20],
      is_read: true,
    })
    expect(result.current.toast?.message).toBe('Marked 2 loaded items read')
    expect(result.current.canUndoMarkAll).toBe(true)

    await act(async () => {
      await result.current.undoMarkAllRead()
    })

    const bulkBodies = postBodies(fetchMock, '/api/articles/read-bulk')
    expect(bulkBodies[bulkBodies.length - 1]).toEqual({
      article_ids: [10, 11, 20],
      is_read: false,
    })
    expect(result.current.items.every((item) => !item.is_read)).toBe(true)
  })

  it('TestArticleReadAndSaveAreOptimistic', async () => {
    installFetch(
      readerRoutes({
        'POST /api/articles/20/read': () =>
          jsonResponse({ is_read: true, article_id: 20 }),
        'POST /api/articles/20/save': ({ init }) => {
          const body = JSON.parse(String(init?.body ?? '{}')) as {
            is_saved?: boolean
          }
          return jsonResponse({ article_id: 20, is_saved: body.is_saved === true })
        },
      }),
    )

    const { result } = await renderLoadedStore()

    await act(async () => {
      await result.current.toggleSave(20, true)
    })
    expect(findItem(result.current.items, 'article', 20).is_saved).toBe(true)
    expect(result.current.sidebar?.saved_count).toBe(1)
    expect(result.current.sidebar?.saved_total).toBe(1)

    let readPromise!: Promise<void>
    act(() => {
      readPromise = result.current.toggleArticleRead(20, true)
    })
    const optimisticRead = findItem(result.current.items, 'article', 20)
    expect(optimisticRead.is_read).toBe(true)
    expect(result.current.sidebar?.all_unread).toBe(1)
    expect(result.current.sidebar?.feeds.find((feed) => feed.id === 2)?.unread_count).toBe(0)
    expect(result.current.sidebar?.topics.find((topic) => topic.id === 9)?.unread_count).toBe(0)
    expect(result.current.sidebar?.saved_count).toBe(0)
    await act(async () => {
      await readPromise
    })

    await act(async () => {
      await result.current.toggleSave(20, false)
    })
    expect(findItem(result.current.items, 'article', 20).is_saved).toBe(false)
    expect(result.current.sidebar?.saved_count).toBe(0)
    expect(result.current.sidebar?.saved_total).toBe(0)
    expect(result.current.error).toBeNull()
  })

  it('TestToggleSaveOnClusterLeadUpdatesClusterAndSavedCount', async () => {
    installFetch(
      readerRoutes({
        'POST /api/articles/10/save': ({ init }) => {
          const body = JSON.parse(String(init?.body ?? '{}')) as {
            is_saved?: boolean
          }
          return jsonResponse({ article_id: 10, is_saved: body.is_saved === true })
        },
      }),
    )

    const { result } = await renderLoadedStore()
    const initialCluster = findItem(result.current.items, 'cluster', 100)
    expect(initialCluster.is_saved).toBe(false)
    expect(initialCluster.articles[0]?.is_saved).toBe(false)
    expect(result.current.sidebar?.saved_count).toBe(0)

    await act(async () => {
      await result.current.toggleSave(10, true)
    })

    const savedCluster = findItem(result.current.items, 'cluster', 100)
    expect(savedCluster.is_saved).toBe(true)
    expect(savedCluster.articles[0]?.is_saved).toBe(true)
    expect(savedCluster.articles[1]?.is_saved).toBe(false)
    expect(result.current.sidebar?.saved_count).toBe(1)
    expect(result.current.sidebar?.saved_total).toBe(1)
    expect(result.current.error).toBeNull()

    await act(async () => {
      await result.current.toggleSave(10, false)
    })

    const unsavedCluster = findItem(result.current.items, 'cluster', 100)
    expect(unsavedCluster.is_saved).toBe(false)
    expect(unsavedCluster.articles[0]?.is_saved).toBe(false)
    expect(result.current.sidebar?.saved_count).toBe(0)
    expect(result.current.sidebar?.saved_total).toBe(0)
    expect(result.current.error).toBeNull()
  })

  it('TestManualSavedArticleReadSkipsUnreadCountsButArchivesSavedItem', async () => {
    const manualSidebar: SidebarData = {
      ...clone(sidebarFixture),
      saved_count: 1,
      saved_total: 1,
    }
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () => jsonResponse(clone(manualSidebar)),
        'GET /api/stream': () =>
          jsonResponse({
            items: [clone(manualItemFixture)],
            next_cursor: null,
            has_more: false,
          }),
        'POST /api/articles/40/read': () =>
          jsonResponse({ is_read: true, article_id: 40 }),
      }),
    )

    const { result } = await renderLoadedStore()
    await act(async () => {
      await result.current.toggleArticleRead(40, true)
    })

    expect(result.current.sidebar?.all_unread).toBe(2)
    expect(
      result.current.sidebar?.topics.find((topic) => topic.id === 7)?.unread_count,
    ).toBe(1)
    expect(
      result.current.sidebar?.feeds.find((feed) => feed.id === 1)?.unread_count,
    ).toBe(2)
    expect(result.current.sidebar?.saved_count).toBe(0)
    expect(result.current.sidebar?.saved_total).toBe(1)
    expect(result.current.error).toBeNull()
  })

  it('TestSavedClusterMemberReadDecrementsSavedCountWithoutReadingCluster', async () => {
    const savedMemberCluster: StreamItem = {
      ...clone(clusterItem),
      is_saved: true,
      articles: [
        { ...articleFixture(10, 1, 'Article Ten'), is_saved: true },
        articleFixture(11, 1, 'Article Eleven'),
      ],
    }
    const savedMemberSidebar: SidebarData = {
      ...clone(sidebarFixture),
      saved_count: 1,
      saved_total: 1,
    }
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () => jsonResponse(clone(savedMemberSidebar)),
        'GET /api/stream': () =>
          jsonResponse({
            items: [savedMemberCluster],
            next_cursor: null,
            has_more: false,
          }),
        'POST /api/articles/10/read': () =>
          jsonResponse({ is_read: true, article_id: 10 }),
      }),
    )

    const { result } = await renderLoadedStore()
    await act(async () => {
      await result.current.toggleArticleRead(10, true)
    })

    expect(findItem(result.current.items, 'cluster', 100).is_read).toBe(false)
    expect(result.current.sidebar?.all_unread).toBe(2)
    expect(result.current.sidebar?.saved_count).toBe(0)
    expect(result.current.sidebar?.saved_total).toBe(1)
    expect(result.current.error).toBeNull()
  })

  it('TestSavedCountDecrementsOnlyForSavedMembersWhoseReadStateChanges', async () => {
    const partialCluster: StreamItem = {
      ...clone(clusterItem),
      is_saved: true,
      articles: [
        {
          ...articleFixture(10, 1, 'Article Ten'),
          is_read: true,
          is_saved: true,
        },
        {
          ...articleFixture(11, 1, 'Article Eleven'),
          is_saved: true,
        },
      ],
    }
    const partialSidebar: SidebarData = {
      ...clone(sidebarFixture),
      saved_count: 2,
      saved_total: 3,
    }
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () => jsonResponse(clone(partialSidebar)),
        'GET /api/stream': () =>
          jsonResponse({
            items: [partialCluster],
            next_cursor: null,
            has_more: false,
          }),
        'POST /api/clusters/100/read': () =>
          jsonResponse({ is_read: true, article_id: 100 }),
      }),
    )

    const { result } = await renderLoadedStore()
    expect(result.current.sidebar?.saved_count).toBe(2)

    await act(async () => {
      await result.current.toggleClusterRead(100)
    })

    expect(result.current.sidebar?.saved_count).toBe(1)
    expect(result.current.sidebar?.saved_total).toBe(3)
    expect(result.current.error).toBeNull()
  })

  it('TestMarkingOneSavedMemberUnreadIncrementsSavedCountOnce', async () => {
    const fullyReadSavedCluster: StreamItem = {
      ...clone(clusterItem),
      is_read: true,
      is_saved: true,
      articles: [
        {
          ...articleFixture(10, 1, 'Article Ten'),
          is_read: true,
          is_saved: true,
        },
        {
          ...articleFixture(11, 1, 'Article Eleven'),
          is_read: true,
          is_saved: true,
        },
      ],
    }
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(
            clone({ ...sidebarFixture, saved_count: 0, saved_total: 2 }),
          ),
        'GET /api/stream': () =>
          jsonResponse({
            items: [fullyReadSavedCluster],
            next_cursor: null,
            has_more: false,
          }),
        'POST /api/articles/10/read': () =>
          jsonResponse({ is_read: false, article_id: 10 }),
      }),
    )

    const { result } = await renderLoadedStore()
    expect(result.current.sidebar?.saved_count).toBe(0)
    expect(result.current.sidebar?.saved_total).toBe(2)

    await act(async () => {
      await result.current.toggleArticleRead(10, false)
    })

    expect(findItem(result.current.items, 'cluster', 100).is_read).toBe(false)
    expect(result.current.sidebar?.saved_count).toBe(1)
    expect(result.current.sidebar?.saved_total).toBe(2)
    expect(result.current.error).toBeNull()
  })

  it('TestUnsaveRemovesManualBookmarkFromOfflineCacheAndPersistsRssUnsave', async () => {
    const offlineStore = createMemoryOfflineStore()
    const rssSaved: Article = {
      ...articleFixture(20, 2, 'Article Twenty'),
      is_saved: true,
      saved_at: '2026-11-28T10:00:00Z',
    }
    await offlineStore.saveArticles([manualArticleFixture, rssSaved])
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(
            clone({ ...sidebarFixture, saved_count: 2, saved_total: 2 }),
          ),
        'GET /api/stream': () =>
          jsonResponse({
            items: [clone(manualItemFixture), clone(articleItem)],
            next_cursor: null,
            has_more: false,
          }),
        'POST /api/articles/40/save': ({ init }) => {
          const body = JSON.parse(String(init?.body ?? '{}')) as {
            is_saved?: boolean
          }
          return jsonResponse({ article_id: 40, is_saved: body.is_saved === true })
        },
        'POST /api/articles/20/save': ({ init }) => {
          const body = JSON.parse(String(init?.body ?? '{}')) as {
            is_saved?: boolean
          }
          return jsonResponse({ article_id: 20, is_saved: body.is_saved === true })
        },
      }),
    )

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('saved', null)
    })
    await act(async () => {
      await result.current.refresh()
    })

    await act(async () => {
      await result.current.toggleSave(40, false)
    })
    expect(await offlineStore.loadArticle(40)).toBeNull()

    await act(async () => {
      await result.current.toggleSave(20, false)
    })
    expect((await offlineStore.loadArticle(20))?.is_saved).toBe(false)

    const corpus = await offlineStore.loadCorpus()
    const saved = queryLocalStream(corpus, {
      scope: 'saved',
      sort: 'chrono',
      filter: 'all',
    })
    expect(saved.page.items.map((item) => item.id)).not.toContain(40)
    expect(saved.page.items.map((item) => item.id)).not.toContain(20)
  })

  it('TestOnlineUnsaveAndDeletePersistSidebarForOfflineSavedQueries', async () => {
    const offlineStore = createMemoryOfflineStore()
    const secondManual: Article = {
      ...manualArticleFixture,
      id: 41,
      guid: 'guid-41',
      url: 'https://example.com/41',
      title: 'Second bookmark',
      saved_at: '2026-11-28T08:00:00Z',
    }
    const secondManualItem: StreamItem = {
      ...manualItemFixture,
      id: 41,
      headline: 'Second bookmark',
      url: 'https://example.com/41',
      published_at: '2026-11-28T08:00:00Z',
      saved_at: '2026-11-28T08:00:00Z',
      articles: [secondManual],
    }
    await offlineStore.saveArticles([manualArticleFixture, secondManual])
    await offlineStore.saveSidebar({
      ...clone(sidebarFixture),
      saved_count: 2,
      saved_total: 2,
    })
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(
            clone({ ...sidebarFixture, saved_count: 2, saved_total: 2 }),
          ),
        'GET /api/stream': () =>
          jsonResponse({
            items: [clone(manualItemFixture), clone(secondManualItem)],
            next_cursor: null,
            has_more: false,
          }),
        'POST /api/articles/40/save': ({ init }) => {
          const body = JSON.parse(String(init?.body ?? '{}')) as {
            is_saved?: boolean
          }
          return jsonResponse({ article_id: 40, is_saved: body.is_saved === true })
        },
        'DELETE /api/saved/41': () => jsonResponse(null, 204),
      }),
    )
    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('saved', null)
    })
    await act(async () => {
      await result.current.refresh()
    })

    await offlineStore.enqueueMutation({
      kind: 'article_save',
      articleId: 40,
      isSaved: true,
    })
    await act(async () => {
      await result.current.toggleSave(40, false)
    })
    await act(async () => {
      await result.current.deleteSaved(41)
    })

    const mutationKeys = (await offlineStore.listMutations()).map((m) => m.key)
    expect(mutationKeys).not.toContain('article_save:40')
    expect(mutationKeys).not.toContain('article_save:41')
    const corpus = await offlineStore.loadCorpus()
    const saved = queryLocalStream(corpus, {
      scope: 'saved',
      sort: 'chrono',
      filter: 'all',
    })
    expect(saved.page.items).toEqual([])
    expect(saved.sidebar?.saved_count).toBe(0)
    expect(saved.sidebar?.saved_total).toBe(0)
  })

  it('TestOfflineUnsaveReconcilesSavedCountsFromUntouchedCacheAndOutbox', async () => {
    const offlineStore = createMemoryOfflineStore()
    const secondManual: Article = {
      ...manualArticleFixture,
      id: 41,
      guid: 'guid-41',
      url: 'https://example.com/41',
      title: 'Second bookmark',
      saved_at: '2026-11-28T08:00:00Z',
    }
    await offlineStore.saveArticles([manualArticleFixture, secondManual])
    await offlineStore.saveSidebar({
      ...clone(sidebarFixture),
      saved_count: 2,
      saved_total: 2,
    })
    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => false)
    installFetch(readerRoutes())

    try {
      const { result } = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(result.current.authLoading).toBe(false))
      act(() => {
        result.current.selectScope('saved', null)
      })
      await act(async () => {
        await result.current.refresh()
      })
      expect(
        result.current.items.map((item) => item.id).sort(),
      ).toEqual([40, 41])

      await act(async () => {
        await result.current.toggleSave(40, false)
      })

      // The cached server article must stay untouched so the outbox mutation
      // alone drives both visibility and saved_count/saved_total deltas.
      expect(await offlineStore.loadArticle(40)).toMatchObject({ is_saved: true })
      const corpus = await offlineStore.loadCorpus()
      const saved = queryLocalStream(corpus, {
        scope: 'saved',
        sort: 'chrono',
        filter: 'all',
      })
      expect(saved.page.items.map((item) => item.id)).toEqual([41])
      expect(saved.sidebar?.saved_count).toBe(1)
      expect(saved.sidebar?.saved_total).toBe(1)
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestSaveUrlCachesManualItemPrependsInSavedScopeAndUpdatesCounts', async () => {
    const freshArticle: Article = {
      ...articleFixture(41, 9, 'Fresh bookmark'),
      feed_kind: 'manual',
      feed_title: 'Saved URLs',
      is_saved: true,
      saved_at: '2026-11-28T12:00:00Z',
      note: 'Queued read',
      extraction_status: 'ok',
    }
    let created = true
    let savedOnServer = false
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(
            clone({
              ...sidebarFixture,
              saved_count: savedOnServer ? 1 : 0,
              saved_total: savedOnServer ? 1 : 0,
            }),
          ),
        'POST /api/saved': () => {
          savedOnServer = true
          const response = jsonResponse(
            {
              article: clone(freshArticle),
              created,
              deduplicated: !created,
            },
            created ? 201 : 200,
          )
          created = false
          return response
        },
      }),
    )
    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('saved', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(result.current.items.map((item) => item.id)).toEqual([100, 20])

    let saveResult: Awaited<ReturnType<typeof result.current.saveUrl>> | undefined
    await act(async () => {
      saveResult = await result.current.saveUrl({
        url: 'https://example.com/41',
        saved_via: 'web',
      })
    })

    expect(saveResult).toMatchObject({ created: true, deduplicated: false })
    expect(result.current.items[0]).toMatchObject({
      kind: 'article',
      id: 41,
      headline: 'Fresh bookmark',
      note: 'Queued read',
      feed_kind: 'manual',
    })
    expect(result.current.articles[41]?.saved_at).toBe(
      '2026-11-28T12:00:00Z',
    )
    await waitFor(() => expect(result.current.sidebar?.saved_count).toBe(1))
    expect(result.current.sidebar?.saved_total).toBe(1)

    // Re-saving the same URL keeps it at the top without double counting.
    await act(async () => {
      await result.current.saveUrl({ url: 'https://example.com/41' })
    })
    expect(result.current.items.filter((item) => item.id === 41)).toHaveLength(1)
    expect(result.current.items[0].id).toBe(41)
    expect(result.current.sidebar?.saved_count).toBe(1)
    expect(result.current.sidebar?.saved_total).toBe(1)
  })

  it('TestSaveUrlStartedBeforeSelectScopePrependsIntoCurrentSavedScope', async () => {
    const freshArticle: Article = {
      ...articleFixture(41, 9, 'Fresh bookmark'),
      feed_kind: 'manual',
      feed_title: 'Saved URLs',
      is_saved: true,
      saved_at: '2026-11-28T12:00:00Z',
      extraction_status: 'ok',
    }
    let resolveSave!: (response: Response) => void
    let savedOnServer = false
    const saveResponse = new Promise<Response>((resolve) => {
      resolveSave = resolve
    })
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(
            clone({
              ...sidebarFixture,
              saved_count: savedOnServer ? 1 : 0,
              saved_total: savedOnServer ? 1 : 0,
            }),
          ),
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({
                items: [clone(manualItemFixture)],
                next_cursor: null,
                has_more: false,
              })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () => saveResponse,
      }),
    )
    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    // Prime the store on Front Page so the saveUrl closure captured below
    // still closes over the pre-switch scope.
    await act(async () => {
      await result.current.refresh()
    })
    expect(result.current.scope).toBe('frontpage')

    // App.tsx calls selectScope('saved') and then saveUrl on the *same*
    // pre-switch store object (QuickSwitcher and the PWA share target both
    // do this). Hold the POST open until the Saved stream has resolved.
    let savePromise: Promise<Awaited<ReturnType<typeof result.current.saveUrl>>> | undefined
    act(() => {
      result.current.selectScope('saved', null)
      savePromise = result.current.saveUrl({
        url: 'https://example.com/41',
        saved_via: 'web',
      })
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(result.current.items.map((item) => item.id)).toEqual([40])

    resolveSave(
      jsonResponse(
        { article: clone(freshArticle), created: true, deduplicated: false },
        201,
      ),
    )
    savedOnServer = true
    let saveResult: Awaited<ReturnType<typeof result.current.saveUrl>> | undefined
    await act(async () => {
      saveResult = await savePromise
    })

    expect(saveResult).toMatchObject({ created: true, deduplicated: false })
    expect(result.current.items[0]).toMatchObject({
      kind: 'article',
      id: 41,
      headline: 'Fresh bookmark',
      feed_kind: 'manual',
    })
    expect(result.current.articles[41]?.saved_at).toBe('2026-11-28T12:00:00Z')
    await waitFor(() => expect(result.current.sidebar?.saved_count).toBe(1))
  })

  it('TestSaveUrlDeduplicatedPersistsOfflineRefreshesSidebarAndSkipsPrependDuringSearch', async () => {
    const offlineStore = createMemoryOfflineStore()
    let savedOnServer = false
    const dedupArticle: Article = {
      ...articleFixture(41, 9, 'Deduplicated bookmark'),
      feed_kind: 'manual',
      feed_title: 'Saved URLs',
      is_saved: true,
      saved_at: '2026-11-28T12:00:00Z',
    }
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(
            clone({
              ...sidebarFixture,
              saved_count: savedOnServer ? 1 : 0,
              saved_total: savedOnServer ? 1 : 0,
            }),
          ),
        'POST /api/saved': () => {
          savedOnServer = true
          return jsonResponse({
            article: clone(dedupArticle),
            created: false,
            deduplicated: true,
          })
        },
      }),
    )

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('saved', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    act(() => {
      result.current.setQuery('nothing matches')
    })
    const before = result.current.items.map((item) => `${item.kind}:${item.id}`)

    await act(async () => {
      await result.current.saveUrl({ url: 'https://example.com/41' })
    })

    expect(result.current.items.map((item) => `${item.kind}:${item.id}`)).toEqual(
      before,
    )
    expect((await offlineStore.loadArticle(41))?.title).toBe(
      'Deduplicated bookmark',
    )
    await waitFor(() => expect(result.current.sidebar?.saved_count).toBe(1))
    expect(result.current.sidebar?.saved_total).toBe(1)
  })

  it('TestUpdateSavedMetaAndRefetchSavedUpdateItemsAndCache', async () => {
    const offlineStore = createMemoryOfflineStore()
    const updatedArticle: Article = {
      ...articleFixture(20, 2, 'Renamed story'),
      is_saved: true,
      note: 'My note',
    }
    const refetchedArticle: Article = {
      ...updatedArticle,
      snippet: 'Fresh snippet',
      image_url: 'https://example.com/fresh.png',
      feed_title: 'Saved URLs',
      extraction_status: 'ok',
    }
    installFetch(
      readerRoutes({
        'PATCH /api/saved/20': () =>
          jsonResponse({ article: clone(updatedArticle) }),
        'POST /api/saved/20/refetch': () =>
          jsonResponse({ article: clone(refetchedArticle) }),
      }),
    )

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('all', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    await act(async () => {
      await result.current.updateSavedMeta(20, {
        title: 'Renamed story',
        note: 'My note',
      })
    })
    expect(result.current.articles[20]).toMatchObject({
      title: 'Renamed story',
      note: 'My note',
    })
    expect(findItem(result.current.items, 'article', 20)).toMatchObject({
      headline: 'Renamed story',
      note: 'My note',
    })
    expect(await offlineStore.loadArticle(20)).toMatchObject({
      title: 'Renamed story',
      note: 'My note',
    })

    await act(async () => {
      await result.current.refetchSaved(20)
    })
    expect(result.current.articles[20]?.extraction_status).toBe('ok')
    expect(findItem(result.current.items, 'article', 20)).toMatchObject({
      headline: 'Renamed story',
      snippet: 'Fresh snippet',
      image_url: 'https://example.com/fresh.png',
      extraction_status: 'ok',
      feed_title: 'Saved URLs',
    })
    expect((await offlineStore.loadArticle(20))?.extraction_status).toBe('ok')
  })

  it('TestDeleteSavedRemovesManualItemAndUpdatesSavedCounts', async () => {
    const manualSidebar: SidebarData = {
      ...clone(sidebarFixture),
      saved_count: 1,
      saved_total: 1,
    }
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () => jsonResponse(clone(manualSidebar)),
        'GET /api/stream': () =>
          jsonResponse({
            items: [clone(manualItemFixture)],
            next_cursor: null,
            has_more: false,
          }),
        'GET /api/articles/40': () =>
          jsonResponse(clone(manualArticleFixture)),
        'DELETE /api/saved/40': () => jsonResponse(null, 204),
      }),
    )

    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('saved', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(result.current.items).toHaveLength(1)
    await act(async () => {
      await result.current.loadArticle(40)
    })
    expect(result.current.articles[40]?.feed_kind).toBe('manual')

    await act(async () => {
      await result.current.deleteSaved(40)
    })

    expect(result.current.items).toHaveLength(0)
    expect(result.current.articles[40]).toBeUndefined()
    expect(result.current.sidebar?.saved_count).toBe(0)
    expect(result.current.sidebar?.saved_total).toBe(0)
    expect(result.current.error).toBeNull()
  })

  it('TestOfflineDeleteSavedRemovesManualBookmarkAndQueuesUnsave', async () => {
    const offlineStore = createMemoryOfflineStore()
    await offlineStore.saveArticles([manualArticleFixture])
    await offlineStore.saveSidebar({
      ...sidebarFixture,
      saved_count: 1,
      saved_total: 1,
    })
    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => false)
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(
            clone({ ...sidebarFixture, saved_count: 1, saved_total: 1 }),
          ),
        'GET /api/stream': () =>
          jsonResponse({
            items: [clone(manualItemFixture)],
            next_cursor: null,
            has_more: false,
          }),
      }),
    )

    try {
      const { result } = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(result.current.authLoading).toBe(false))
      act(() => {
        result.current.selectScope('saved', null)
      })
      await act(async () => {
        await result.current.refresh()
      })
      expect(result.current.items).toHaveLength(1)

      await act(async () => {
        await result.current.deleteSaved(40)
      })

      expect(result.current.items).toHaveLength(0)
      expect(result.current.articles[40]).toBeUndefined()
      expect(result.current.sidebar?.saved_count).toBe(0)
      expect(result.current.sidebar?.saved_total).toBe(0)
      expect(result.current.pendingSyncCount).toBe(1)
      expect(await offlineStore.listMutations()).toMatchObject([
        { kind: 'article_save', articleId: 40, isSaved: false },
      ])
      // The cached server row stays untouched; the outbox mutation alone
      // hides the bookmark and decrements the saved counts after reload.
      expect((await offlineStore.loadArticle(40))?.is_saved).toBe(true)
      const corpus = await offlineStore.loadCorpus()
      const saved = queryLocalStream(corpus, {
        scope: 'saved',
        sort: 'chrono',
        filter: 'all',
      })
      expect(saved.page.items).toEqual([])
      expect(saved.sidebar?.saved_count).toBe(0)
      expect(saved.sidebar?.saved_total).toBe(0)
      const deleteCalls = fetchMock.mock.calls.filter(
        ([input, init]) =>
          String(input) === '/api/saved/40' &&
          (init?.method ?? 'GET').toUpperCase() === 'DELETE',
      )
      expect(deleteCalls).toHaveLength(0)
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestMarkAllReadFailureRollsBackAndShowsBanner', async () => {
    installFetch(
      readerRoutes({
        'POST /api/stream/mark-all-read': () =>
          Promise.reject(new Error('server down')),
      }),
    )

    const { result } = await renderLoadedStore()
    await act(async () => {
      await result.current.markAllRead()
    })

    expect(result.current.items.every((item) => !item.is_read)).toBe(true)
    expect(result.current.sidebar?.all_unread).toBe(2)
    expect(result.current.canUndoMarkAll).toBe(false)
    expect(result.current.toast).toBeNull()
    expect(result.current.error).toBeTruthy()
  })

  it('TestOfflineCacheServesStreamsArticlesAndSyncsQueuedTriageOnReconnect', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi.spyOn(navigator, 'onLine', 'get').mockImplementation(() => online)

    const syncedCalls: string[] = []
    installFetch(
      readerRoutes({
        'GET /api/articles/20': () =>
          jsonResponse({ ...articleFixture(20, 2, 'Article Twenty'), content_html: '<p>Full offline body</p>' }),
        'POST /api/articles/20/read': () => {
          syncedCalls.push('article_read:20')
          return jsonResponse({ article_id: 20, is_read: true })
        },
        'POST /api/articles/20/save': () => {
          syncedCalls.push('article_save:20')
          return jsonResponse({ article_id: 20, is_saved: true })
        },
        'POST /api/feedback': () => {
          syncedCalls.push('feedback:cluster:100')
          return jsonResponse({ target_type: 'cluster', target_id: 100, value: -1, is_dimmed: true })
        },
      }),
    )

    try {
      // 1. Prime cache while online.
      const { result, unmount } = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(result.current.authLoading).toBe(false))
      act(() => {
        result.current.selectScope('all', null)
      })
      await act(async () => {
        await result.current.refresh()
        await result.current.prefetchArticles(0, 2)
      })
      expect(result.current.items).toHaveLength(2)
      unmount()

      // 2. Go offline and cold-boot a fresh store instance -> loads cached auth, sidebar, stream, and article.
      online = false
      const offlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(offlineHook.result.current.auth?.authenticated).toBe(true))
      act(() => {
        offlineHook.result.current.selectScope('all', null)
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
        await offlineHook.result.current.loadArticle(20)
      })
      expect(offlineHook.result.current.isOffline).toBe(true)
      expect(offlineHook.result.current.error).toBeNull()
      expect(offlineHook.result.current.items).toHaveLength(2)
      expect(offlineHook.result.current.articles[20]?.content_html).toBe('<p>Full offline body</p>')

      // 3. Triage offline -> optimistic updates stick and queue in outbox without rolling back.
      await act(async () => {
        await offlineHook.result.current.toggleArticleRead(20, true)
        await offlineHook.result.current.toggleSave(20, true)
        await offlineHook.result.current.setFeedback('cluster', 100, -1)
      })
      expect(findItem(offlineHook.result.current.items, 'article', 20).is_read).toBe(true)
      expect(findItem(offlineHook.result.current.items, 'article', 20).is_saved).toBe(true)
      expect(findItem(offlineHook.result.current.items, 'cluster', 100).is_dimmed).toBe(true)
      expect(offlineHook.result.current.pendingSyncCount).toBe(3)
      expect(syncedCalls).toHaveLength(0)

      // 4. Reconnect -> browser 'online' event automatically flushes all 3 queued changes.
      online = true
      await act(async () => {
        window.dispatchEvent(new Event('online'))
      })
      await waitFor(() => expect(offlineHook.result.current.pendingSyncCount).toBe(0))
      expect(syncedCalls).toEqual([
        'article_read:20',
        'article_save:20',
        'feedback:cluster:100',
      ])
      expect(offlineHook.result.current.isOffline).toBe(false)
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestOfflineReloadReappliesOutboxAndOnlineReloadAutoSyncs', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi.spyOn(navigator, 'onLine', 'get').mockImplementation(() => online)
    const synced: string[] = []

    installFetch(
      readerRoutes({
        'POST /api/articles/20/read': () => {
          synced.push('read:20')
          return jsonResponse({ article_id: 20, is_read: true })
        },
        'POST /api/feedback': () => {
          synced.push('mute:100')
          return jsonResponse({ target_type: 'cluster', target_id: 100, value: -1, is_dimmed: true })
        },
      }),
    )

    try {
      // Prime cache online, then unmount.
      const initial = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(initial.result.current.authLoading).toBe(false))
      act(() => {
        initial.result.current.selectScope('all', null)
      })
      await act(async () => {
        await initial.result.current.refresh()
      })
      initial.unmount()

      // Go offline, perform triage, unmount (simulate closing PWA while offline).
      online = false
      const offlineSession = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(offlineSession.result.current.auth?.authenticated).toBe(true))
      act(() => {
        offlineSession.result.current.selectScope('all', null)
      })
      await act(async () => {
        await offlineSession.result.current.refresh()
      })
      await act(async () => {
        await offlineSession.result.current.toggleArticleRead(20, true)
        await offlineSession.result.current.setFeedback('cluster', 100, -1)
      })
      offlineSession.unmount()

      // Cold-reload STILL offline -> queued edits remain visible on cached stream.
      const offlineReload = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(offlineReload.result.current.auth?.authenticated).toBe(true))
      act(() => {
        offlineReload.result.current.selectScope('all', null)
      })
      await act(async () => {
        await offlineReload.result.current.refresh()
      })
      expect(findItem(offlineReload.result.current.items, 'article', 20).is_read).toBe(true)
      expect(findItem(offlineReload.result.current.items, 'cluster', 100).is_dimmed).toBe(true)
      expect(offlineReload.result.current.pendingSyncCount).toBe(2)
      offlineReload.unmount()

      // Cold-reload back ONLINE -> auto-sync flushes queued mutations automatically without manual click.
      online = true
      const onlineReload = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => {
        expect(synced).toEqual(['read:20', 'mute:100'])
        expect(onlineReload.result.current.pendingSyncCount).toBe(0)
      })
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestLogoutWipesOfflineCacheAnd401PreservesOutbox', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi.spyOn(navigator, 'onLine', 'get').mockImplementation(() => online)

    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: true }),
        'POST /api/auth/logout': () => jsonResponse({ ok: true }),
        'POST /api/articles/20/read': () => jsonResponse({ error: 'unauthorized' }, 401),
      }),
    )

    try {
      // Queue an offline change, come online, hit 401 -> outbox stays intact & user prompted to sign in.
      const hook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(hook.result.current.authLoading).toBe(false))
      act(() => {
        hook.result.current.selectScope('all', null)
      })
      await act(async () => {
        await hook.result.current.refresh()
      })

      online = false
      await act(async () => {
        await hook.result.current.toggleArticleRead(20, true)
      })
      expect(hook.result.current.pendingSyncCount).toBe(1)

      online = true
      await act(async () => {
        await hook.result.current.syncNow()
      })
      expect(hook.result.current.pendingSyncCount).toBe(1)
      expect(hook.result.current.auth?.authenticated).toBe(false)
      expect(hook.result.current.toast?.message).toMatch(/Sign in to sync/i)

      // Logout clears all cached sidebar/stream/articles/outbox and marks cached auth signed out.
      await act(async () => {
        await hook.result.current.logout()
      })
      expect(await offlineStore.loadSidebar()).toBeNull()
      expect(await offlineStore.listMutations()).toHaveLength(0)
      expect(await offlineStore.loadAuth()).toEqual({
        auth_enabled: true,
        authenticated: false,
      })
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestOfflineLogoutStillClearsLocalSessionAndWarns', async () => {
    const offlineStore = createMemoryOfflineStore()
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: true }),
        'POST /api/auth/logout': () =>
          Promise.reject(new Error('Network offline')),
      }),
    )

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('all', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(result.current.items.length).toBeGreaterThan(0)
    expect(await offlineStore.loadSidebar()).not.toBeNull()

    await act(async () => {
      await result.current.logout()
    })

    expect(result.current.auth).toMatchObject({
      auth_enabled: true,
      authenticated: false,
    })
    expect(result.current.auth?.auth_method).toBeUndefined()
    expect(result.current.items).toEqual([])
    expect(result.current.articles).toEqual({})
    expect(result.current.sidebar).toBeNull()
    expect(result.current.offerPasskeyEnrollment).toBe(false)
    expect(result.current.error).toMatch(
      /Signed out on this device\. Could not reach server/i,
    )
    expect(await offlineStore.loadSidebar()).toBeNull()
    expect(await offlineStore.listMutations()).toHaveLength(0)
    expect(await offlineStore.loadAuth()).toMatchObject({
      authenticated: false,
    })
  })

  it('TestOfflineLogoutAllStillClearsLocalSessionAndWarns', async () => {
    const offlineStore = createMemoryOfflineStore()
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: true }),
        'POST /api/auth/logout-all': () =>
          Promise.reject(new Error('Network offline')),
      }),
    )

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('all', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(result.current.items.length).toBeGreaterThan(0)
    expect(await offlineStore.loadSidebar()).not.toBeNull()

    await act(async () => {
      await result.current.logoutAll()
    })

    expect(result.current.auth).toMatchObject({
      auth_enabled: true,
      authenticated: false,
    })
    expect(result.current.auth?.auth_method).toBeUndefined()
    expect(result.current.items).toEqual([])
    expect(result.current.sidebar).toBeNull()
    expect(result.current.error).toMatch(
      /Signed out on this device\. Could not reach server/i,
    )
    expect(await offlineStore.loadSidebar()).toBeNull()
    expect(await offlineStore.listMutations()).toHaveLength(0)
    expect(await offlineStore.loadAuth()).toMatchObject({
      authenticated: false,
    })
  })

  it('TestLateSyncAfterLogoutDoesNotRehydrateLocalState', async () => {
    const offlineStore = createMemoryOfflineStore()
    let resolveSync!: (response: Response) => void
    let markSyncStarted!: () => void
    const syncStarted = new Promise<void>((resolve) => {
      markSyncStarted = resolve
    })
    const laterSnapshot: SyncSnapshot = {
      server_time: '2026-11-28T16:00:00Z',
      full: true,
      sidebar: clone(sidebarFixture),
      clusters: [],
      articles: [
        {
          ...articleFixture(10, 1, 'Late Article'),
          content_html: '<p>Late body</p>',
          topics: [nixieBadge],
        },
      ],
      active_cluster_ids: [],
    }
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: true }),
        'POST /api/auth/logout': () => jsonResponse({ ok: true }),
        'GET /api/sync': () => {
          markSyncStarted()
          return new Promise<Response>((resolve) => {
            resolveSync = resolve
          })
        },
      }),
    )

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('all', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    await syncStarted

    await act(async () => {
      await result.current.logout()
    })
    expect(result.current.items).toEqual([])
    expect(result.current.sidebar).toBeNull()

    await act(async () => {
      resolveSync(jsonResponse(clone(laterSnapshot)))
      await new Promise((resolve) => setTimeout(resolve, 0))
    })

    expect(result.current.items).toEqual([])
    expect(result.current.articles).toEqual({})
    expect(result.current.sidebar).toBeNull()
    expect(await offlineStore.loadSyncMeta()).toBeNull()
    expect(await offlineStore.loadCorpus()).toMatchObject({
      sidebar: null,
      articles: [],
    })
  })

  it('TestLocalFirstBootQueriesAnyScopeSortFilterAndSearchOffline', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi.spyOn(navigator, 'onLine', 'get').mockImplementation(() => online)

    const syncSnapshot: SyncSnapshot = {
      server_time: '2026-11-28T16:00:00Z',
      full: true,
      sidebar: clone(sidebarFixture),
      clusters: [
        {
          id: 100,
          headline: 'Cluster One',
          overview_html: '<p>Cluster overview about nixie tubes</p>',
          published_at: '2026-11-28T15:00:00Z',
          updated_at: '2026-11-28T15:00:00Z',
          is_read: false,
          is_saved: false,
          is_dimmed: false,
          affinity_score: 0.5,
          feedback_value: 0,
          distinct_feed_count: 1,
          article_count: 2,
          topics: [nixieBadge],
          article_ids: [10, 11],
        },
      ],
      active_cluster_ids: [100],
      articles: [
        {
          ...articleFixture(10, 1, 'Nixie Tube Restoration'),
          content_html: '<p>Full local body for article 10</p>',
          content_text: 'Full local body for article 10',
          topics: [nixieBadge],
        },
        {
          ...articleFixture(11, 1, 'Vintage Cathode Clocks'),
          content_html: '<p>Full local body for article 11</p>',
          topics: [nixieBadge],
        },
        {
          ...articleFixture(20, 2, 'Quantum Keyboards Deep Dive'),
          content_html: '<p>Full local body for article 20</p>',
          content_text: 'Full local body for article 20',
          is_saved: true,
          topics: [otherBadge],
        },
      ],
    }

    installFetch(
      readerRoutes({
        'GET /api/sync': () => jsonResponse(clone(syncSnapshot)),
      }),
    )

    try {
      // 1. Boot online -> background sync populates local corpus automatically.
      const onlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() =>
        expect(onlineHook.result.current.syncMeta?.articleCount).toBe(3),
      )
      onlineHook.unmount()

      // 2. Cold-boot completely OFFLINE -> every scope, feed, saved, and search works locally!
      online = false
      const offlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(offlineHook.result.current.auth?.authenticated).toBe(true))

      // Switch to topic 7 (never visited while online)
      act(() => {
        offlineHook.result.current.selectScope('topic', 7)
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
      })
      expect(offlineHook.result.current.items.map((i) => `${i.kind}:${i.id}`)).toEqual([
        'cluster:100',
      ])

      // Switch to feed 2 (never visited while online)
      act(() => {
        offlineHook.result.current.selectScope('feed', 2)
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
      })
      expect(offlineHook.result.current.items.map((i) => `${i.kind}:${i.id}`)).toEqual([
        'article:20',
      ])

      // Switch to Saved (never visited while online)
      act(() => {
        offlineHook.result.current.selectScope('saved', null)
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
      })
      expect(offlineHook.result.current.items.map((i) => i.id)).toEqual([20])

      // Full-text offline search across all stories
      act(() => {
        offlineHook.result.current.selectScope('all', null)
        offlineHook.result.current.setQuery('quantum')
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
      })
      expect(offlineHook.result.current.items.map((i) => i.id)).toEqual([20])

      // Full article body is immediately available from local corpus with zero network calls
      expect(offlineHook.result.current.articles[10]?.content_html).toBe(
        '<p>Full local body for article 10</p>',
      )
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestOfflineMarkAllReadQueuesMutationSupportsUndoAndSyncsOnReconnect', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi.spyOn(navigator, 'onLine', 'get').mockImplementation(() => online)
    let markAllCalled = 0

    const syncSnapshot: SyncSnapshot = {
      server_time: '2026-11-28T16:00:00Z',
      full: true,
      sidebar: clone(sidebarFixture),
      clusters: [],
      active_cluster_ids: [],
      articles: [
        articleFixture(10, 1, 'Article Ten'),
        articleFixture(20, 2, 'Article Twenty'),
      ],
    }

    installFetch(
      readerRoutes({
        'GET /api/sync': () => jsonResponse(clone(syncSnapshot)),
        'POST /api/stream/mark-all-read': () => {
          markAllCalled += 1
          return jsonResponse({ affected_article_ids: [10, 20] })
        },
      }),
    )

    try {
      const onlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() =>
        expect(onlineHook.result.current.syncMeta?.articleCount).toBe(2),
      )
      onlineHook.unmount()

      online = false
      const offlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(offlineHook.result.current.auth?.authenticated).toBe(true))
      act(() => {
        offlineHook.result.current.selectScope('all', null)
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
      })
      expect(offlineHook.result.current.items).toHaveLength(2)

      // Mark all read offline -> queues mutation, no error, supports offline undo
      await act(async () => {
        await offlineHook.result.current.markAllRead()
      })
      expect(offlineHook.result.current.error).toBeNull()
      expect(offlineHook.result.current.items.every((i) => i.is_read)).toBe(true)
      expect(offlineHook.result.current.pendingSyncCount).toBe(1)
      expect(offlineHook.result.current.canUndoMarkAll).toBe(true)
      expect(markAllCalled).toBe(0)

      // Undo offline -> removes queued mutation and restores unread state
      await act(async () => {
        await offlineHook.result.current.undoMarkAllRead()
      })
      expect(offlineHook.result.current.items.every((i) => !i.is_read)).toBe(true)
      expect(offlineHook.result.current.pendingSyncCount).toBe(0)

      // Mark all read offline again and reconnect -> replays POST /api/stream/mark-all-read
      await act(async () => {
        await offlineHook.result.current.markAllRead()
      })
      expect(offlineHook.result.current.pendingSyncCount).toBe(1)

      online = true
      await act(async () => {
        window.dispatchEvent(new Event('online'))
      })
      await waitFor(() => expect(offlineHook.result.current.pendingSyncCount).toBe(0))
      expect(markAllCalled).toBe(1)
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestSetupOffersPasskeyEnrollmentOnSecureContext', async () => {
    vi.mocked(isPasskeySupported).mockReturnValue(true)
    const setupStatus: AuthStatus = {
      auth_enabled: true,
      setup_required: false,
      authenticated: true,
      auth_method: 'password',
      username: 'jesse',
      passkey_count: 0,
      passkeys_enabled: true,
    }
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            setup_required: true,
            authenticated: false,
          }),
        'POST /api/auth/setup': () => jsonResponse(setupStatus, 201),
      }),
    )
    const offlineStore = createMemoryOfflineStore()

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    expect(result.current.auth?.setup_required).toBe(true)

    await act(async () => {
      await result.current.setup('jesse', 'hunter2!')
    })

    expect(result.current.auth).toEqual(setupStatus)
    expect(result.current.authVerified).toBe(true)
    expect(result.current.offerPasskeyEnrollment).toBe(true)
    expect(await offlineStore.loadAuth()).toEqual(setupStatus)
    const setupCall = fetchMock.mock.calls.find(
      ([input]) => String(input) === '/api/auth/setup',
    )
    expect(JSON.parse(String(setupCall?.[1]?.body))).toEqual({
      username: 'jesse',
      password: 'hunter2!',
    })
  })

  it('TestSetupSkipsPasskeyEnrollmentOnInsecureContext', async () => {
    const setupStatus: AuthStatus = {
      auth_enabled: true,
      setup_required: false,
      authenticated: true,
      auth_method: 'password',
      username: 'jesse',
      passkey_count: 0,
      passkeys_enabled: true,
    }
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            setup_required: true,
            authenticated: false,
          }),
        'POST /api/auth/setup': () => jsonResponse(setupStatus, 201),
      }),
    )

    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    await act(async () => {
      await result.current.setup('jesse', 'hunter2!')
    })

    expect(result.current.offerPasskeyEnrollment).toBe(false)
  })

  it('TestPasswordLoginOffersPasskeyEvenWithExistingPasskeys', async () => {
    vi.mocked(isPasskeySupported).mockReturnValue(true)
    const loginStatus: AuthStatus = {
      auth_enabled: true,
      authenticated: true,
      auth_method: 'password',
      passkey_count: 2,
      passkeys_enabled: true,
    }
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/login': () => jsonResponse(loginStatus),
      }),
    )

    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    await act(async () => {
      await result.current.login('hunter2', 'jesse')
    })

    expect(result.current.auth).toEqual(loginStatus)
    expect(result.current.offerPasskeyEnrollment).toBe(true)
    const loginCall = fetchMock.mock.calls.find(
      ([input]) => String(input) === '/api/auth/login',
    )
    expect(JSON.parse(String(loginCall?.[1]?.body))).toEqual({
      username: 'jesse',
      password: 'hunter2',
    })
  })

  it('TestPasswordLoginSkipsPasskeyOfferOnInsecureContext', async () => {
    const loginStatus: AuthStatus = {
      auth_enabled: true,
      authenticated: true,
      auth_method: 'password',
      passkey_count: 2,
      passkeys_enabled: true,
    }
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/login': () => jsonResponse(loginStatus),
      }),
    )

    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    await act(async () => {
      await result.current.login('hunter2')
    })

    expect(result.current.offerPasskeyEnrollment).toBe(false)
  })

  it('TestPasskeyLoginNeverOffersPasskeyEnrollment', async () => {
    const loginStatus: AuthStatus = {
      auth_enabled: true,
      authenticated: true,
      auth_method: 'passkey',
      passkey_count: 1,
      passkeys_enabled: true,
    }
    const options = { publicKey: { challenge: 'AQID' } }
    vi.mocked(startPasskeyLogin).mockResolvedValue({
      id: 'credential-id',
      rawId: 'AQID',
      type: 'public-key',
    })
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/passkey/login/begin': () =>
          jsonResponse({ challenge_id: 'login-1', options }),
        'POST /api/auth/passkey/login/finish': () =>
          jsonResponse(loginStatus),
      }),
    )
    const offlineStore = createMemoryOfflineStore()

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    await act(async () => {
      await result.current.loginWithPasskey('jesse')
    })

    expect(startPasskeyLogin).toHaveBeenCalledWith(options)
    expect(result.current.auth).toEqual(loginStatus)
    expect(result.current.authVerified).toBe(true)
    expect(result.current.offerPasskeyEnrollment).toBe(false)
    expect(await offlineStore.loadAuth()).toEqual(loginStatus)
    const finishCall = fetchMock.mock.calls.find(
      ([input]) => String(input) === '/api/auth/passkey/login/finish',
    )
    expect(JSON.parse(String(finishCall?.[1]?.body))).toEqual({
      challenge_id: 'login-1',
      credential: {
        id: 'credential-id',
        rawId: 'AQID',
        type: 'public-key',
      },
    })
  })

  it('TestRegisterPasskeyClearsPromptAndUpdatesPasskeyCount', async () => {
    vi.mocked(isPasskeySupported).mockReturnValue(true)
    const passwordStatus: AuthStatus = {
      auth_enabled: true,
      authenticated: true,
      auth_method: 'password',
      passkey_count: 0,
      passkeys_enabled: true,
    }
    const passkey: PasskeyRecord = {
      id: 5,
      user_id: 1,
      name: 'MacBook',
      backup_eligible: true,
      backup_state: true,
      created_at: '2026-12-01T10:00:00Z',
      last_used_at: null,
    }
    const passkeyStatus: AuthStatus = {
      ...passwordStatus,
      auth_method: 'passkey',
      passkey_count: 1,
    }
    const options = { publicKey: { challenge: 'AQID' } }
    vi.mocked(startPasskeyRegistration).mockResolvedValue({
      id: 'credential-id',
      rawId: 'AQID',
      type: 'public-key',
    })
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/login': () => jsonResponse(passwordStatus),
        'POST /api/auth/passkey/register/begin': () =>
          jsonResponse({ challenge_id: 'register-1', options }),
        'POST /api/auth/passkey/register/finish': () =>
          jsonResponse({ passkey, auth: passkeyStatus }, 201),
      }),
    )
    const offlineStore = createMemoryOfflineStore()

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    await act(async () => {
      await result.current.login('hunter2')
    })
    expect(result.current.offerPasskeyEnrollment).toBe(true)

    let registered!: PasskeyRecord
    await act(async () => {
      registered = await result.current.registerPasskey('MacBook')
    })

    expect(registered).toEqual(passkey)
    expect(result.current.auth).toEqual(passkeyStatus)
    expect(result.current.auth?.passkey_count).toBe(1)
    expect(result.current.offerPasskeyEnrollment).toBe(false)
    expect(await offlineStore.loadAuth()).toEqual(passkeyStatus)
    expect(startPasskeyRegistration).toHaveBeenCalledWith(options)
    const finishCall = fetchMock.mock.calls.find(
      ([input]) => String(input) === '/api/auth/passkey/register/finish',
    )
    expect(JSON.parse(String(finishCall?.[1]?.body))).toEqual({
      challenge_id: 'register-1',
      name: 'MacBook',
      credential: {
        id: 'credential-id',
        rawId: 'AQID',
        type: 'public-key',
      },
    })
  })

  it('TestLogoutAllClearsLocalDataAndSession', async () => {
    const signedIn: AuthStatus = {
      auth_enabled: true,
      authenticated: true,
      passkeys_enabled: true,
    }
    const signedOut: AuthStatus = { ...signedIn, authenticated: false }
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () => jsonResponse(signedIn),
        'POST /api/auth/logout-all': () => jsonResponse(signedOut),
      }),
    )
    const offlineStore = createMemoryOfflineStore()

    const { result } = renderHook(() => useReaderStore(offlineStore))
    await waitFor(() => expect(result.current.authLoading).toBe(false))
    act(() => {
      result.current.selectScope('all', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(await offlineStore.loadSidebar()).not.toBeNull()

    await act(async () => {
      await result.current.logoutAll()
    })

    expect(result.current.auth).toEqual(signedOut)
    expect(result.current.offerPasskeyEnrollment).toBe(false)
    expect(result.current.items).toEqual([])
    expect(await offlineStore.loadSidebar()).toBeNull()
    expect(await offlineStore.listMutations()).toHaveLength(0)
    expect(await offlineStore.loadAuth()).toEqual(signedOut)
  })

  it('TestSetupRequiredNeverStartsSync', async () => {
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            setup_required: true,
            authenticated: false,
          }),
      }),
    )

    const { result } = renderHook(() => useReaderStore())
    await waitFor(() => expect(result.current.authLoading).toBe(false))

    expect(result.current.auth).toMatchObject({
      setup_required: true,
      authenticated: false,
    })
    expect(result.current.offerPasskeyEnrollment).toBe(false)
    expect(
      fetchMock.mock.calls.some(([input]) =>
        String(input).startsWith('/api/sync'),
      ),
    ).toBe(false)
  })

  it('TestCachedSetupRequiredNeverHydratesAsAuthenticated', async () => {
    const offlineStore = createMemoryOfflineStore()
    await offlineStore.saveAuth({
      auth_enabled: true,
      setup_required: true,
      authenticated: false,
    })
    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => false)
    installFetch(readerRoutes())

    try {
      const { result } = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(result.current.authLoading).toBe(false))
      expect(result.current.auth).toMatchObject({ setup_required: true })
      expect(result.current.offerPasskeyEnrollment).toBe(false)
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestLogoutStillSignsOutLocallyWhenClearAllRejects', async () => {
    const baseStore = createMemoryOfflineStore()
    await baseStore.saveAuth({
      auth_enabled: true,
      authenticated: true,
      auth_method: 'password',
      username: 'jesse',
    })
    const failingStore = {
      ...baseStore,
      clearAll: vi.fn().mockRejectedValue(new Error('idb locked')),
    }
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            auth_method: 'password',
            username: 'jesse',
          }),
        'POST /api/auth/logout': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
      }),
    )

    const { result } = renderHook(() => useReaderStore(failingStore))
    await waitFor(() => expect(result.current.auth?.authenticated).toBe(true))
    act(() => {
      result.current.selectScope('all', null)
    })
    await act(async () => {
      await result.current.refresh()
    })
    expect(result.current.items.length).toBeGreaterThan(0)
    expect(result.current.sidebar).not.toBeNull()

    await act(async () => {
      await expect(result.current.logout()).resolves.toBeUndefined()
    })

    expect(failingStore.clearAll).toHaveBeenCalledTimes(1)
    expect(result.current.auth?.authenticated).toBe(false)
    expect(result.current.items).toEqual([])
    expect(result.current.sidebar).toBeNull()
    expect(await baseStore.loadAuth()).toMatchObject({ authenticated: false })
  })

  it('TestSocialScopeFilterSortUnreadAndOfflineStreamCache', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => online)

    const socialItem: StreamItem = {
      ...standaloneItem(90, 50),
      feed_kind: 'social',
      feed_title: 'Bluesky',
      headline: 'Shared link from Bluesky',
    }
    const socialSidebar: SidebarData = {
      ...clone(sidebarFixture),
      social_unread: 3,
      social_connected: true,
      feeds: [
        ...clone(sidebarFixture.feeds),
        {
          id: 50,
          kind: 'social',
          title: 'Bluesky',
          url: 'https://bsky.app',
          unread_count: 3,
          error_count: 0,
          paused: false,
        },
      ],
    }

    let socialUnread = 3
    let settleMark!: (r: Response) => void
    installFetch(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(clone({ ...socialSidebar, social_unread: socialUnread })),
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'social'
            ? jsonResponse({
                items: [clone(socialItem)],
                next_cursor: null,
                has_more: false,
              })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/articles/90/read': () => {
          socialUnread = 2
          return jsonResponse({ is_read: true, article_id: 90 })
        },
        'POST /api/stream/mark-all-read': () =>
          new Promise<Response>((resolve) => {
            settleMark = resolve
          }),
        'GET /api/sync': () =>
          jsonResponse({
            server_time: '2026-12-07T01:00:00Z',
            full: true,
            sidebar: clone(socialSidebar),
            clusters: [],
            articles: [articleFixture(10, 1, 'Non-social corpus item')],
            active_cluster_ids: [],
          }),
      }),
    )

    try {
      const { result, unmount } = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() => expect(result.current.authLoading).toBe(false))
      await waitFor(() =>
        expect(result.current.syncMeta?.articleCount).toBe(1),
      )

      // Leaving saved -> social restores ranked sort and unread filter.
      act(() => {
        result.current.selectScope('saved', null)
      })
      expect(result.current.sort).toBe('chrono')
      act(() => {
        result.current.selectScope('social', null)
      })
      expect(result.current.scope).toBe('social')
      expect(result.current.filter).toBe('unread')
      expect(result.current.sort).toBe('ranked')

      await act(async () => {
        await result.current.refresh()
      })
      expect(result.current.items.map((i) => i.id)).toEqual([90])
      expect(result.current.sidebar?.social_unread).toBe(3)

      // Reading a social item decrements social_unread.
      await act(async () => {
        await result.current.toggleArticleRead(90, true)
      })
      expect(result.current.sidebar?.social_unread).toBe(2)

      // Mark all read in social scope zeroes social_unread.
      let markPromise!: Promise<void>
      act(() => {
        markPromise = result.current.markAllRead()
      })
      expect(result.current.sidebar?.social_unread).toBe(0)
      await act(async () => {
        socialUnread = 0
        settleMark(jsonResponse({ affected_article_ids: [90] }))
        await markPromise
      })
      expect(result.current.sidebar?.social_unread).toBe(0)
      unmount()

      // Offline cold boot with populated corpus still falls back to cached social stream.
      online = false
      const offlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() =>
        expect(offlineHook.result.current.auth?.authenticated).toBe(true),
      )
      act(() => {
        offlineHook.result.current.selectScope('social', null)
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
      })
      expect(offlineHook.result.current.items.map((i) => i.id)).toEqual([90])
      offlineHook.unmount()
    } finally {
      onLineSpy.mockRestore()
    }
  })

  it('TestLoadStoryVoicesUpdatesMatchingItem', async () => {
    const voices: StoryVoicesSummary = {
      total_voices: 2,
      followed_count: 1,
      inline_voices: [
        {
          post_id: 1,
          account_id: 501,
          platform: 'bluesky',
          remote_id: 'at://did:plc:501/app.bsky.feed.post/1',
          post_url: 'https://bsky.app/profile/alice.bsky.social/post/1',
          handle: 'alice.bsky.social',
          is_followed: true,
          text: 'Great read',
          match_kind: 'link',
          like_count: 5,
          repost_count: 1,
          reply_count: 0,
          quote_count: 0,
          posted_at: '2026-12-07T01:00:00Z',
        },
      ],
      also_voices: [
        {
          account_id: 502,
          platform: 'bluesky',
          handle: 'carol.bsky.social',
          post_url: 'https://bsky.app/profile/carol.bsky.social/post/2',
          is_followed: false,
        },
      ],
    }
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stories/cluster/100/voices': () => jsonResponse(clone(voices)),
      }),
    )

    const { result } = await renderLoadedStore()

    let loaded!: StoryVoicesSummary
    await act(async () => {
      loaded = await result.current.loadStoryVoices('cluster', 100, true)
    })

    expect(loaded).toEqual(voices)
    expect(findItem(result.current.items, 'cluster', 100).voices).toEqual(voices)
    expect(findItem(result.current.items, 'article', 20).voices).toBeUndefined()
    const call = fetchMock.mock.calls.find(([input]) =>
      String(input).startsWith('/api/stories/cluster/100/voices'),
    )
    expect(String(call?.[0])).toBe('/api/stories/cluster/100/voices?refresh=1')
  })

  it('TestMuteSocialAccountOptimisticallyRemovesVoicesAndRollsBackOnError', async () => {
    const initialVoices: StoryVoicesSummary = {
      total_voices: 3,
      followed_count: 2,
      inline_voices: [
        {
          post_id: 1,
          account_id: 501,
          platform: 'bluesky',
          remote_id: 'at://did:plc:501/app.bsky.feed.post/1',
          post_url: 'https://bsky.app/profile/alice.bsky.social/post/1',
          handle: 'alice.bsky.social',
          is_followed: true,
          match_kind: 'link',
          like_count: 5,
          repost_count: 1,
          reply_count: 0,
          quote_count: 0,
          posted_at: '2026-12-07T01:00:00Z',
        },
        {
          post_id: 2,
          account_id: 502,
          platform: 'bluesky',
          remote_id: 'at://did:plc:502/app.bsky.feed.post/2',
          post_url: 'https://bsky.app/profile/bob.bsky.social/post/2',
          handle: 'bob.bsky.social',
          is_followed: true,
          match_kind: 'quote_link',
          like_count: 2,
          repost_count: 0,
          reply_count: 0,
          quote_count: 0,
          posted_at: '2026-12-07T01:10:00Z',
        },
      ],
      also_voices: [
        {
          account_id: 503,
          platform: 'bluesky',
          handle: 'carol.bsky.social',
          post_url: 'https://bsky.app/profile/carol.bsky.social/post/3',
          is_followed: false,
        },
      ],
    }
    let settleMute!: {
      resolve: (r: Response) => void
      reject: (e: unknown) => void
    }
    const mutePage: StreamPage = {
      items: [{ ...clone(clusterItem), voices: clone(initialVoices) }, clone(articleItem)],
      has_more: false,
    }
    installFetch(
      readerRoutes({
        'GET /api/stream': () => jsonResponse(clone(mutePage)),
        'POST /api/social/accounts/501/mute': () =>
          new Promise<Response>((resolve, reject) => {
            settleMute = { resolve, reject }
          }),
      }),
    )

    const { result } = await renderLoadedStore()

    let mutePromise!: Promise<boolean>
    act(() => {
      mutePromise = result.current.muteSocialAccount(501)
    })

    const optimisticVoices = findItem(result.current.items, 'cluster', 100).voices!
    expect(optimisticVoices.total_voices).toBe(2)
    expect(optimisticVoices.followed_count).toBe(1)
    expect(optimisticVoices.inline_voices?.map((v) => v.account_id)).toEqual([502])
    expect(optimisticVoices.also_voices?.map((v) => v.account_id)).toEqual([503])

    await act(async () => {
      settleMute.reject(new Error('network error'))
      await mutePromise
    })

    const rolledBackVoices = findItem(result.current.items, 'cluster', 100).voices!
    expect(rolledBackVoices).toEqual(initialVoices)
    expect(result.current.error).toBe("Couldn't mute Bluesky account. Please try again.")
  })

  it('TestUnmuteSocialAccountRestoresMutedSnapshotAndCallsApi', async () => {
    const initialVoices: StoryVoicesSummary = {
      total_voices: 3,
      followed_count: 2,
      inline_voices: [
        {
          post_id: 1,
          account_id: 501,
          platform: 'bluesky',
          remote_id: 'at://did:plc:501/app.bsky.feed.post/1',
          post_url: 'https://bsky.app/profile/alice.bsky.social/post/1',
          handle: 'alice.bsky.social',
          is_followed: true,
          match_kind: 'link',
          like_count: 5,
          repost_count: 1,
          reply_count: 0,
          quote_count: 0,
          posted_at: '2026-12-07T01:00:00Z',
        },
        {
          post_id: 2,
          account_id: 502,
          platform: 'bluesky',
          remote_id: 'at://did:plc:502/app.bsky.feed.post/2',
          post_url: 'https://bsky.app/profile/bob.bsky.social/post/2',
          handle: 'bob.bsky.social',
          is_followed: true,
          match_kind: 'quote_link',
          like_count: 2,
          repost_count: 0,
          reply_count: 0,
          quote_count: 0,
          posted_at: '2026-12-07T01:10:00Z',
        },
      ],
      also_voices: [
        {
          account_id: 503,
          platform: 'bluesky',
          handle: 'carol.bsky.social',
          post_url: 'https://bsky.app/profile/carol.bsky.social/post/3',
          is_followed: false,
        },
      ],
    }
    const muteBodies: boolean[] = []
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': () =>
          jsonResponse({
            items: [{ ...clone(clusterItem), voices: clone(initialVoices) }, clone(articleItem)],
            has_more: false,
          }),
        'POST /api/social/accounts/501/mute': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as { muted: boolean }
          muteBodies.push(body.muted)
          return jsonResponse({ account: { id: 501, muted: body.muted } })
        },
        'POST /api/social/accounts/502/mute': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as { muted: boolean }
          return jsonResponse({ account: { id: 502, muted: body.muted } })
        },
      }),
    )

    const { result } = await renderLoadedStore()
    const streamCallsBefore = streamCalls(fetchMock).length

    await act(async () => {
      await result.current.muteSocialAccount(501)
      await result.current.muteSocialAccount(502)
    })
    expect(findItem(result.current.items, 'cluster', 100).voices?.inline_voices).toEqual([])
    expect(findItem(result.current.items, 'cluster', 100).voices?.total_voices).toBe(1)

    await act(async () => {
      await result.current.unmuteSocialAccount(501)
    })

    expect(muteBodies).toEqual([true, false])
    const restored = findItem(result.current.items, 'cluster', 100).voices!
    expect(restored.total_voices).toBe(2)
    expect(restored.followed_count).toBe(1)
    expect(restored.inline_voices?.map((v) => v.account_id)).toEqual([501])
    expect(restored.also_voices?.map((v) => v.account_id)).toEqual([503])
    expect(streamCalls(fetchMock).length).toBe(streamCallsBefore)
  })

  it('TestUnmuteSocialAccountRollsBackOnErrorAndRefreshesWhenNoSnapshotExists', async () => {
    const initialVoices: StoryVoicesSummary = {
      total_voices: 1,
      followed_count: 1,
      inline_voices: [
        {
          post_id: 1,
          account_id: 501,
          platform: 'bluesky',
          remote_id: 'at://did:plc:501/app.bsky.feed.post/1',
          post_url: 'https://bsky.app/profile/alice.bsky.social/post/1',
          handle: 'alice.bsky.social',
          is_followed: true,
          match_kind: 'link',
          like_count: 5,
          repost_count: 1,
          reply_count: 0,
          quote_count: 0,
          posted_at: '2026-12-07T01:00:00Z',
        },
      ],
      also_voices: [],
    }
    let shouldRejectUnmute = true
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': () =>
          jsonResponse({
            items: [{ ...clone(clusterItem), voices: clone(initialVoices) }],
            has_more: false,
          }),
        'POST /api/social/accounts/501/mute': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as { muted: boolean }
          if (!body.muted && shouldRejectUnmute) {
            return Promise.reject(new Error('network error'))
          }
          return jsonResponse({ account: { id: 501, muted: body.muted } })
        },
        'POST /api/social/accounts/999/mute': () =>
          jsonResponse({ account: { id: 999, muted: false } }),
      }),
    )

    const { result } = await renderLoadedStore()
    await act(async () => {
      await result.current.muteSocialAccount(501)
    })
    await act(async () => {
      await result.current.unmuteSocialAccount(501)
    })
    expect(findItem(result.current.items, 'cluster', 100).voices?.total_voices).toBe(0)
    expect(result.current.error).toBe("Couldn't unmute social account. Please try again.")

    shouldRejectUnmute = false
    const streamCallsBefore = streamCalls(fetchMock).length
    let unmute999Ok = false
    await act(async () => {
      unmute999Ok = await result.current.unmuteSocialAccount(999)
    })
    expect(unmute999Ok).toBe(true)
    expect(streamCalls(fetchMock).length).toBeGreaterThan(streamCallsBefore)
    expect(postBodies(fetchMock, '/api/social/accounts/999/mute')).toEqual([{ muted: false }])
  })

  it('TestMuteSocialAccountReturnsResultAndCountsUniqueFollowedAuthor', async () => {
    const multiPostVoices: StoryVoicesSummary = {
      total_voices: 2,
      followed_count: 1,
      inline_voices: [
        {
          post_id: 1,
          account_id: 501,
          platform: 'bluesky',
          remote_id: 'at://did:plc:501/app.bsky.feed.post/1',
          post_url: 'https://bsky.app/profile/alice.bsky.social/post/1',
          handle: 'alice.bsky.social',
          is_followed: true,
          match_kind: 'link',
          like_count: 5,
          repost_count: 1,
          reply_count: 0,
          quote_count: 0,
          posted_at: '2026-12-07T01:00:00Z',
        },
        {
          post_id: 2,
          account_id: 501,
          platform: 'bluesky',
          remote_id: 'at://did:plc:501/app.bsky.feed.post/2',
          post_url: 'https://bsky.app/profile/alice.bsky.social/post/2',
          handle: 'alice.bsky.social',
          is_followed: true,
          match_kind: 'quote_link',
          like_count: 2,
          repost_count: 0,
          reply_count: 0,
          quote_count: 0,
          posted_at: '2026-12-07T01:10:00Z',
        },
      ],
      also_voices: [
        {
          account_id: 502,
          platform: 'bluesky',
          handle: 'bob.bsky.social',
          post_url: 'https://bsky.app/profile/bob.bsky.social/post/502',
          is_followed: false,
        },
      ],
    }

    let failMute = true
    installFetch(
      readerRoutes({
        'GET /api/stream': () =>
          jsonResponse({
            items: [{ ...clone(clusterItem), voices: clone(multiPostVoices) }],
            has_more: false,
          }),
        'POST /api/social/accounts/501/mute': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as { muted: boolean }
          if (body.muted && failMute) return Promise.reject(new Error('offline'))
          return jsonResponse({ account: { id: 501, muted: body.muted } })
        },
      }),
    )

    const { result } = await renderLoadedStore()

    let muteFailedOk = true
    await act(async () => {
      muteFailedOk = await result.current.muteSocialAccount(501)
    })
    expect(muteFailedOk).toBe(false)
    expect(findItem(result.current.items, 'cluster', 100).voices?.followed_count).toBe(1)

    failMute = false
    let muteSucceededOk = false
    await act(async () => {
      muteSucceededOk = await result.current.muteSocialAccount(501)
    })
    expect(muteSucceededOk).toBe(true)
    expect(findItem(result.current.items, 'cluster', 100).voices?.total_voices).toBe(1)
    expect(findItem(result.current.items, 'cluster', 100).voices?.followed_count).toBe(0)

    let unmuteOk = false
    await act(async () => {
      unmuteOk = await result.current.unmuteSocialAccount(501)
    })
    expect(unmuteOk).toBe(true)
    const restored = findItem(result.current.items, 'cluster', 100).voices!
    expect(restored.total_voices).toBe(2)
    expect(restored.followed_count).toBe(1)
  })

  it('TestOfflineAndOptimisticPerPlatformSocialLinkFeeds', async () => {
    const offlineStore = createMemoryOfflineStore()
    let online = true
    const onLineSpy = vi
      .spyOn(navigator, 'onLine', 'get')
      .mockImplementation(() => online)

    const platformSidebar: SidebarData = {
      all_unread: 3,
      saved_count: 0,
      social_unread: 2,
      social_connected: true,
      topics: [],
      feeds: [
        {
          id: 1,
          kind: 'rss',
          title: 'Feed One',
          url: 'https://example.com/one',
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
      ],
      categories: [{ id: 9, name: 'Social Links' }],
    }

    const xPromoted: Article = {
      ...articleFixture(90, 50, 'Promoted X Article'),
      feed_kind: 'social',
      feed_title: 'Ars Technica',
      published_at: '2026-12-09T11:00:00Z',
      social_link_platforms: ['x'],
    }
    const rssShared: Article = {
      ...articleFixture(91, 1, 'RSS Story Shared On X'),
      feed_kind: 'rss',
      feed_title: 'Feed One',
      published_at: '2026-12-09T10:00:00Z',
      social_link_platforms: ['x'],
    }
    const rssPlain: Article = {
      ...articleFixture(92, 1, 'Plain RSS Story'),
      feed_kind: 'rss',
      feed_title: 'Feed One',
      published_at: '2026-12-09T09:00:00Z',
    }

    installFetch(
      readerRoutes({
        'GET /api/sidebar': () => jsonResponse(clone(platformSidebar)),
        'GET /api/sync': () =>
          jsonResponse({
            server_time: '2026-12-09T12:00:00Z',
            full: true,
            sidebar: clone(platformSidebar),
            clusters: [],
            active_cluster_ids: [],
            articles: [clone(xPromoted), clone(rssShared), clone(rssPlain)],
          }),
      }),
    )

    try {
      const onlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() =>
        expect(onlineHook.result.current.syncMeta?.articleCount).toBe(3),
      )
      onlineHook.unmount()

      // Offline cold boot: never visited X Links or Social Links online, yet local corpus serves both!
      online = false
      const offlineHook = renderHook(() => useReaderStore(offlineStore))
      await waitFor(() =>
        expect(offlineHook.result.current.auth?.authenticated).toBe(true),
      )

      act(() => {
        offlineHook.result.current.selectScope('feed', 50)
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
      })
      expect(offlineHook.result.current.items.map((i) => i.id)).toEqual([90, 91])

      // Switching to scope: 'social' offline uses local corpus when social articles are synced.
      act(() => {
        offlineHook.result.current.selectScope('social', null)
      })
      await act(async () => {
        await offlineHook.result.current.refresh()
      })
      expect(offlineHook.result.current.items.map((i) => i.id)).toEqual([90, 91])

      // Reading RSS article 91 offline decrements both RSS Feed One and X Links plus social_unread.
      await act(async () => {
        await offlineHook.result.current.toggleArticleRead(91, true)
      })
      expect(
        offlineHook.result.current.sidebar?.feeds.find((f) => f.id === 1)?.unread_count,
      ).toBe(1)
      expect(
        offlineHook.result.current.sidebar?.feeds.find((f) => f.id === 50)?.unread_count,
      ).toBe(1)
      expect(offlineHook.result.current.sidebar?.social_unread).toBe(1)
      offlineHook.unmount()
    } finally {
      onLineSpy.mockRestore()
    }
  })
})
