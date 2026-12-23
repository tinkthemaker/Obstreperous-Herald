import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { createElement, StrictMode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type {
  APIToken,
  Article,
  AuthStatus,
  Edition,
  EditionSummary,
  PromptSetting,
  SidebarData,
  SocialAccount,
  SocialSource,
  StreamItem,
  StreamPage,
  StoryVoicesSummary,
  TopicBadge,
} from './api/types'
import App from './App'
import { defaultOfflineStore } from './lib/offlineStore'

const passkeySupport = vi.hoisted(() => ({ supported: false }))

const streamListSpy = vi.hoisted(() => ({
  lastProps: null as Record<string, unknown> | null,
}))

vi.mock('./lib/webauthn', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./lib/webauthn')>()
  return { ...actual, isPasskeySupported: () => passkeySupport.supported }
})

vi.mock('./components/StreamList', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./components/StreamList')>()
  return {
    ...actual,
    StreamList: (props: Record<string, unknown>) => {
      streamListSpy.lastProps = props
      return createElement(actual.StreamList as unknown as React.ComponentType<Record<string, unknown>>, props)
    },
  }
})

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

class MockIntersectionObserver {
  static instances: MockIntersectionObserver[] = []

  readonly callback: IntersectionObserverCallback
  readonly options?: IntersectionObserverInit
  readonly targets: Element[] = []
  readonly disconnect = vi.fn()
  readonly unobserve = vi.fn()
  readonly takeRecords = vi.fn(() => [])

  constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
    this.callback = callback
    this.options = options
    MockIntersectionObserver.instances.push(this)
  }

  observe = (target: Element): void => {
    this.targets.push(target)
  }

  trigger(isIntersecting = true): void {
    const target = this.targets[0]
    if (!target) {
      return
    }
    this.callback(
      [{ isIntersecting, target } as IntersectionObserverEntry],
      this as unknown as IntersectionObserver,
    )
  }
}

function installIntersectionObserver(): void {
  MockIntersectionObserver.instances = []
  vi.stubGlobal('IntersectionObserver', MockIntersectionObserver)
}

function sentinelObserver(): MockIntersectionObserver | undefined {
  const sentinel = screen.getByTestId('stream-load-more-sentinel')
  return MockIntersectionObserver.instances.find((observer) =>
    observer.targets.includes(sentinel),
  )
}

async function flushAsyncWork(): Promise<void> {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

function topicBadge(id: number, slug: string, name: string): TopicBadge {
  return { id, slug, name, confidence: 0.9 }
}

const authDisabled: AuthStatus = { auth_enabled: false, authenticated: true }

const sidebarFixture: SidebarData = {
  all_unread: 5,
  saved_count: 0,
  topics: [
    {
      id: 7,
      slug: 'nixie',
      name: 'Nixie',
      description: '',
      unread_count: 3,
      feedback_value: 0,
      is_dimmed: false,
      sort_score: 4,
    },
  ],
  feeds: [
    {
      id: 1,
      kind: 'rss',
      title: 'Techmeme',
      url: 'https://techmeme.example/feed',
      unread_count: 3,
      error_count: 0,
      paused: false,
    },
    {
      id: 4,
      kind: 'rss',
      title: 'The Verge',
      url: 'https://verge.example/feed',
      unread_count: 2,
      error_count: 0,
      paused: false,
    },
  ],
  categories: [],
}

function articleEntity(
  id: number,
  feedId: number,
  feedTitle: string,
  title: string,
  contentHtml: string,
): Article {
  return {
    id,
    feed_id: feedId,
    feed_title: feedTitle,
    guid: `guid-${id}`,
    url: `https://example.com/articles/${id}`,
    title,
    content_html: contentHtml,
    published_at: '2026-11-27T07:00:00Z',
    fetched_at: '2026-11-27T07:05:00Z',
    is_read: false,
    is_saved: false,
    is_dimmed: false,
    affinity_score: 0,
    feedback_value: 0,
    topics: [],
  }
}

const memberAlpha = {
  ...articleEntity(
    2,
    1,
    'Techmeme',
    'Member Alpha Title',
    '<p>Member article body alpha</p>',
  ),
  snippet: 'Alpha brief text',
}
const memberBeta = {
  ...articleEntity(
    3,
    4,
    'The Verge',
    'Member Beta Title',
    '<p>Member article body beta</p>',
  ),
  snippet: 'Beta brief text',
}

const standaloneItem: StreamItem = {
  kind: 'article',
  id: 1,
  headline: 'Standalone Lead Story',
  snippet: 'A lead story.',
  published_at: '2026-11-27T08:00:00Z',
  feed_id: 1,
  feed_title: 'Techmeme',
  url: 'https://example.com/articles/1',
  is_read: false,
  is_saved: false,
  is_dimmed: false,
  affinity_score: 0.5,
  rank_score: 1.2,
  feedback_value: 0,
  distinct_feed_count: 1,
  article_count: 1,
  topics: [topicBadge(7, 'nixie', 'Nixie')],
  articles: [],
}

const clusterItem: StreamItem = {
  kind: 'cluster',
  id: 100,
  headline: 'Cluster Fixture Headline',
  overview_html: '<p>Overview fixture paragraph.</p>',
  published_at: '2026-11-27T09:00:00Z',
  is_read: false,
  is_saved: false,
  is_dimmed: false,
  affinity_score: 0.8,
  rank_score: 0.9,
  feedback_value: 0,
  distinct_feed_count: 2,
  article_count: 2,
  topics: [topicBadge(7, 'nixie', 'Nixie')],
  articles: [memberAlpha, memberBeta],
}

const linkblogItem: StreamItem = {
  kind: 'article',
  id: 4,
  headline: 'Linkblog Roundup',
  preview_html:
    '<p>Visit <a href="https://example.com/roundup">Example</a> and <a href="javascript:alert(1)">unsafe link</a>.</p>',
  published_at: '2026-11-27T06:00:00Z',
  feed_id: 4,
  feed_title: 'The Verge',
  url: 'https://example.com/articles/4',
  is_read: false,
  is_saved: false,
  is_dimmed: false,
  affinity_score: 0.2,
  rank_score: 0.3,
  feedback_value: 0,
  distinct_feed_count: 1,
  article_count: 1,
  topics: [],
  articles: [],
}

const streamPageFixture: StreamPage = {
  items: [standaloneItem, clusterItem, linkblogItem],
  has_more: false,
}

const editionSummaryFixture: EditionSummary = {
  id: 50,
  cadence: 'edition',
  title: 'Sunday, Nov 29 · Morning Edition',
  period_start: '2026-11-29T04:00:00Z',
  period_end: '2026-11-29T08:00:00Z',
  source_article_count: 14,
  created_at: '2026-11-29T08:01:00Z',
}

const editionFixture: Edition = {
  ...editionSummaryFixture,
  summary_md: 'Top of the morning.',
  summary_html: '<p>Top of the morning across your feeds.</p>',
  topic_briefs: [
    {
      id: 1,
      edition_id: 50,
      topic_id: 7,
      topic_name: 'Nixie',
      topic_slug: 'nixie',
      topic_source: 'auto',
      sort_order: 0,
      summary_md: 'Nixie briefing.',
      summary_html: '<p>Nixie briefing paragraph.</p>',
      cited_article_ids: [],
      story_count: 2,
      unread_count: 3,
      is_dimmed: false,
      feedback_value: 0,
      created_at: '2026-11-29T08:00:00Z',
    },
  ],
}

const promptFixture: PromptSetting = {
  key: 'story_overview',
  title: 'Story cluster overview',
  description: 'Shapes the overview for multi-source story clusters.',
  output_contract: 'Return JSON with "headline" and "overview_md".',
  default_prompt: 'Summarize the cluster.',
  prompt: 'Summarize the cluster.',
  is_custom: false,
}

const savedArticleFixture: Article = {
  ...articleEntity(11, 1, 'example.com', 'Saved Later Story', '<p>Saved later body</p>'),
  url: 'https://example.com/later',
  snippet: 'Saved for later.',
  is_saved: true,
  saved_at: '2026-11-30T10:00:00Z',
  feed_kind: 'manual',
  extraction_status: 'ok',
}

const savedItemFixture: StreamItem = {
  kind: 'article',
  id: 11,
  headline: 'Saved Later Story',
  snippet: 'Saved for later.',
  published_at: '2026-11-30T10:00:00Z',
  feed_id: 1,
  feed_title: 'example.com',
  feed_kind: 'manual',
  url: 'https://example.com/later',
  is_read: false,
  is_saved: true,
  saved_at: '2026-11-30T10:00:00Z',
  extraction_status: 'ok',
  is_dimmed: false,
  affinity_score: 0,
  rank_score: 0,
  feedback_value: 0,
  distinct_feed_count: 1,
  article_count: 1,
  topics: [],
  articles: [],
}

const tokenFixture: APIToken = {
  id: 5,
  name: 'iPhone Shortcut',
  token_prefix: 'ed_abc',
  created_at: '2026-11-30T10:00:00Z',
  last_used_at: null,
}

function readerRoutes(overrides: Routes = {}): Routes {
  const feedbackRoute: FetchRoute = ({ init }) => {
    const body = JSON.parse(String(init?.body)) as {
      target_type: 'article' | 'cluster' | 'topic'
      target_id: number
      value: -1 | 0 | 1
    }
    return jsonResponse({ ...body, is_dimmed: body.value === -1 })
  }
  const readRoute: FetchRoute = ({ init }) => {
    const body = JSON.parse(String(init?.body)) as { is_read: boolean }
    return jsonResponse({ is_read: body.is_read })
  }
  const saveRoute =
    (articleId: number): FetchRoute =>
    ({ init }) => {
      const body = JSON.parse(String(init?.body)) as { is_saved: boolean }
      return jsonResponse({ article_id: articleId, is_saved: body.is_saved })
    }
  return {
    'GET /api/auth/status': () => jsonResponse(clone(authDisabled)),
    'GET /api/sidebar': () => jsonResponse(clone(sidebarFixture)),
    'GET /api/editions/latest': () =>
      jsonResponse({
        edition: clone(editionFixture),
        generating: false,
        ai_enabled: true,
      }),
    'GET /api/editions': () => jsonResponse(clone([editionSummaryFixture])),
    'POST /api/editions/refresh': () => jsonResponse({ status: 'queued' }, 202),
    'GET /api/stream': () => jsonResponse(clone(streamPageFixture)),
    'GET /api/articles/1': () =>
      jsonResponse(
        clone(
          articleEntity(
            1,
            1,
            'Techmeme',
            'Standalone Lead Story',
            '<p>Lead story body</p>',
          ),
        ),
      ),
    'GET /api/articles/2': () => jsonResponse(clone(memberAlpha)),
    'GET /api/articles/3': () => jsonResponse(clone(memberBeta)),
    'GET /api/articles/4': () =>
      jsonResponse(
        clone(
          articleEntity(
            4,
            4,
            'The Verge',
            'Linkblog Roundup',
            '<p>Linkblog hydrated body</p>',
          ),
        ),
      ),
    'POST /api/feedback': feedbackRoute,
    'POST /api/clusters/100/read': readRoute,
    'POST /api/articles/1/read': readRoute,
    'POST /api/articles/2/read': readRoute,
    'POST /api/articles/3/read': readRoute,
    'POST /api/articles/4/read': readRoute,
    'POST /api/articles/1/save': saveRoute(1),
    'POST /api/articles/2/save': saveRoute(2),
    'POST /api/articles/3/save': saveRoute(3),
    'POST /api/articles/4/save': saveRoute(4),
    'POST /api/stream/mark-all-read': () => jsonResponse({ affected_article_ids: [] }),
    'POST /api/articles/read-bulk': ({ init }) => {
      const body = JSON.parse(String(init?.body)) as { article_ids: number[] }
      return jsonResponse({ affected_article_ids: body.article_ids })
    },
    ...overrides,
  }
}

async function renderFrontPageApp(routes: Routes = readerRoutes()) {
  const fetchMock = installFetch(routes)
  render(<App />)
  await screen.findByTestId('front-page')
  await flushAsyncWork()
  return fetchMock
}

async function renderLoadedApp(routes: Routes = readerRoutes()) {
  const fetchMock = await renderFrontPageApp(routes)
  fireEvent.click(within(screen.getByTestId('sidebar')).getByTestId('scope-all'))
  await screen.findByText('Standalone Lead Story')
  await flushAsyncWork()
  return fetchMock
}

function streamCalls(fetchMock: ReturnType<typeof installFetch>) {
  return fetchMock.mock.calls.filter(([input]) =>
    String(input).startsWith('/api/stream'),
  )
}

function readMutationCalls(fetchMock: ReturnType<typeof installFetch>) {
  return fetchMock.mock.calls.filter(([input, init]) => {
    const path = new URL(String(input), 'http://localhost').pathname
    const method = (init?.method ?? 'GET').toUpperCase()
    return method === 'POST' && path.endsWith('/read')
  })
}

function focusedKey(): string | null {
  const selected = document.querySelector<HTMLElement>(
    '[data-focus-key][aria-selected="true"]',
  )
  return selected?.getAttribute('data-focus-key') ?? null
}

function postBody(
  fetchMock: ReturnType<typeof installFetch>,
  path: string,
): unknown {
  const call = fetchMock.mock.calls.find(
    ([input, init]) =>
      String(input) === path && (init?.method ?? 'GET').toUpperCase() === 'POST',
  )
  return call ? JSON.parse(String(call[1]?.body)) : undefined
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

function feedbackCalls(fetchMock: ReturnType<typeof installFetch>) {
  return fetchMock.mock.calls.filter(
    ([input]) =>
      new URL(String(input), 'http://localhost').pathname === '/api/feedback',
  )
}

function installMatchMedia(isMobile: boolean, isShortLandscape = false): void {
  vi.stubGlobal(
    'matchMedia',
    vi.fn((query: string) => ({
      matches:
        (isMobile && query === '(max-width: 767px)') ||
        (isShortLandscape && query === '(max-height: 460px)'),
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })),
  )
}

function installThemeMatchMedia(initialPrefersDark: boolean): {
  setSystemPrefersDark: (prefersDark: boolean) => void
} {
  let prefersDark = initialPrefersDark
  const listeners = new Set<(event: MediaQueryListEvent) => void>()
  vi.stubGlobal(
    'matchMedia',
    (query: string) => ({
      get matches() {
        return query === '(prefers-color-scheme: dark)' ? prefersDark : false
      },
      media: query,
      onchange: null,
      addEventListener: (
        type: string,
        listener: (event: MediaQueryListEvent) => void,
      ) => {
        if (type === 'change') listeners.add(listener)
      },
      removeEventListener: (
        type: string,
        listener: (event: MediaQueryListEvent) => void,
      ) => {
        if (type === 'change') listeners.delete(listener)
      },
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }),
  )
  return {
    setSystemPrefersDark(next: boolean) {
      prefersDark = next
      for (const listener of Array.from(listeners)) {
        listener({
          matches: next,
          media: '(prefers-color-scheme: dark)',
        } as MediaQueryListEvent)
      }
    },
  }
}

function themeColorContent(): string | null {
  return (
    document
      .querySelector<HTMLMetaElement>('meta[name="theme-color"]:not([media])')
      ?.getAttribute('content') ?? null
  )
}

function expectResolvedTheme(resolved: 'light' | 'dark'): void {
  const root = document.documentElement
  expect(root.dataset.theme).toBe(resolved)
  expect(root.classList.contains('dark')).toBe(resolved === 'dark')
  expect(themeColorContent()).toBe(
    resolved === 'dark' ? '#111419' : '#fcfdfd',
  )
}

function setScrollY(value: number): void {
  Object.defineProperty(window, 'scrollY', {
    configurable: true,
    writable: true,
    value,
  })
}

function setCardBottom(index: number, bottom: number): void {
  const card = document.querySelector<HTMLElement>(
    `[data-focus-key="item-${index}"]`,
  )
  if (!card) throw new Error(`card ${index} is not mounted`)
  card.getBoundingClientRect = () =>
    ({
      top: bottom - 200,
      bottom,
      height: 200,
      left: 0,
      right: 0,
      width: 0,
      x: 0,
      y: bottom - 200,
      toJSON: () => ({}),
    }) as DOMRect
}

beforeEach(() => {
  passkeySupport.supported = false
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  window.localStorage.clear()
  window.history.replaceState({}, '', '/')
  Reflect.deleteProperty(window, 'scrollY')
  Reflect.deleteProperty(window, 'requestAnimationFrame')
  Reflect.deleteProperty(window, 'cancelAnimationFrame')
})

describe('App', () => {
  it('TestOpensTopicClusterInUnreadModeAndShowsReadStoriesInAllMode', async () => {
    const readItem: StreamItem = {
      ...clone(standaloneItem),
      id: 9,
      headline: 'Already Read Story',
      is_read: true,
      articles: [],
    }
    const fetchMock = await renderFrontPageApp(
      readerRoutes({
        'GET /api/stream': ({ url }) => {
          const topicAll =
            url.searchParams.get('scope') === 'topic' &&
            url.searchParams.get('filter') === 'all'
          return jsonResponse({
            items: topicAll
              ? [clone(standaloneItem), readItem]
              : [clone(standaloneItem)],
            has_more: false,
          })
        },
      }),
    )

    expect(screen.getByTestId('front-page')).toBeInTheDocument()
    expect(screen.queryByTestId('topic-pills')).not.toBeInTheDocument()
    expect(
      document.querySelector('[data-testid="topic-pills-shell"]'),
    ).toBeNull()
    expect(
      screen.getByText('Top of the morning across your feeds.'),
    ).toBeInTheDocument()

    const frontPage = screen.getByTestId('front-page')
    fireEvent.click(within(frontPage).getByRole('button', { name: /^Nixie/ }))

    expect(await screen.findByText('Standalone Lead Story')).toBeInTheDocument()
    expect(screen.queryByText('Already Read Story')).not.toBeInTheDocument()

    const streamUrls = fetchMock.mock.calls
      .map(([input]) => new URL(String(input), 'http://localhost'))
      .filter((url) => url.pathname === '/api/stream')
    const topicCall = streamUrls.find(
      (url) => url.searchParams.get('scope') === 'topic',
    )
    expect(topicCall?.searchParams.get('id')).toBe('7')
    expect(topicCall?.searchParams.get('filter')).toBe('unread')

    const headerRow = screen.getByTestId('mobile-header-row')
    expect(headerRow).toHaveClass('min-h-[52px]')
    expect(screen.queryByTestId('mobile-stream-bar')).not.toBeInTheDocument()
    expect(
      within(headerRow).getByRole('button', { name: 'Unread' }),
    ).toHaveAttribute('aria-pressed', 'true')
    expect(
      within(headerRow).getByRole('button', { name: 'All' }),
    ).toHaveAttribute('aria-pressed', 'false')

    fireEvent.click(within(headerRow).getByRole('button', { name: 'All' }))
    expect(await screen.findByText('Already Read Story')).toBeInTheDocument()
    expect(
      screen.getByText('Already Read Story').closest('li'),
    ).toHaveAttribute('data-read', 'true')
    await waitFor(() =>
      expect(
        fetchMock.mock.calls
          .map(([input]) => new URL(String(input), 'http://localhost'))
          .some(
            (url) =>
              url.pathname === '/api/stream' &&
              url.searchParams.get('scope') === 'topic' &&
              url.searchParams.get('filter') === 'all',
          ),
      ).toBe(true),
    )

    const back = screen.getByTestId('mobile-back-to-edition')
    expect(back).toHaveAttribute('aria-label', 'Back to Edition')
    fireEvent.click(back)
    expect(await screen.findByTestId('front-page')).toBeInTheDocument()
    expect(screen.queryByTestId('topic-pills')).not.toBeInTheDocument()
  })

  it('TestLoadsStreamInRankedMode', async () => {
    const consoleError = vi.spyOn(console, 'error')
    const fetchMock = await renderLoadedApp()

    expect(screen.getByText('Standalone Lead Story')).toBeInTheDocument()
    expect(screen.getByText('Cluster Fixture Headline')).toBeInTheDocument()

    const rankedButtons = screen.getAllByRole('button', { name: 'Ranked' })
    expect(rankedButtons.length).toBeGreaterThan(0)
    for (const button of rankedButtons) {
      expect(button).toHaveAttribute('aria-pressed', 'true')
    }

    const calls = streamCalls(fetchMock)
    expect(calls.length).toBeGreaterThan(0)
    for (const call of calls) {
      const url = new URL(String(call[0]), 'http://localhost')
      expect(url.searchParams.get('sort')).toBe('ranked')
    }

    expect(consoleError).not.toHaveBeenCalled()
    consoleError.mockRestore()
  })

  it('TestRankedToChronoWithR', async () => {
    const fetchMock = await renderLoadedApp()

    fireEvent.keyDown(document, { key: 'r' })

    await waitFor(() => {
      const chronoCalls = streamCalls(fetchMock).filter(([input]) => {
        const url = new URL(String(input), 'http://localhost')
        return url.searchParams.get('sort') === 'chrono'
      })
      expect(chronoCalls.length).toBeGreaterThan(0)
    })

    const chronological = screen.getByRole('button', { name: 'Chronological' })
    await waitFor(() => expect(chronological).toHaveAttribute('aria-pressed', 'true'))
    fireEvent.click(screen.getByTestId('mobile-stream-options'))
    expect(
      within(screen.getByTestId('mobile-stream-options-popover')).getByRole(
        'button',
        { name: 'Chronological' },
      ),
    ).toHaveAttribute('aria-pressed', 'true')
  })

  it('TestClusterOverviewIsExpandedByDefaultWithThreeLineSourceBriefs', async () => {
    await renderLoadedApp()

    expect(screen.getByText('Overview fixture paragraph.')).toBeInTheDocument()
    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveTextContent('Articles')
    expect(toggle).toHaveTextContent('2 articles')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(screen.queryByRole('button', { name: /2 sources/ })).not.toBeInTheDocument()
    expect(screen.getByText('Member Alpha Title')).toBeInTheDocument()

    const brief = screen.getByText('Alpha brief text')
    expect(brief).toHaveClass('line-clamp-3')
    expect(screen.queryByText('Member article body alpha')).not.toBeInTheDocument()
  })

  it('TestJStepsLinearlyAndMarksThePassedStoryRead', async () => {
    const fetchMock = await renderLoadedApp()

    expect(focusedKey()).toBe('item-0')

    fireEvent.keyDown(document, { key: 'j' })
    await waitFor(() => expect(focusedKey()).toBe('item-1'))
    await waitFor(() =>
      expect(postBody(fetchMock, '/api/articles/1/read')).toEqual({ is_read: true }),
    )

    fireEvent.keyDown(document, { key: 'j' })
    await waitFor(() => expect(focusedKey()).toBe('sub-1-0'))
    expect(readMutationCalls(fetchMock)).toHaveLength(1)

    fireEvent.keyDown(document, { key: 'j' })
    await waitFor(() => expect(focusedKey()).toBe('sub-1-1'))

    fireEvent.keyDown(document, { key: 'k' })
    await waitFor(() => expect(focusedKey()).toBe('sub-1-0'))
    fireEvent.keyDown(document, { key: 'k' })
    await waitFor(() => expect(focusedKey()).toBe('item-1'))
    fireEvent.keyDown(document, { key: 'k' })
    await waitFor(() => expect(focusedKey()).toBe('item-0'))
    expect(readMutationCalls(fetchMock)).toHaveLength(1)
  })

  it('TestNJumpSkipsSourcesAndMarksTheSkippedClusterRead', async () => {
    const fetchMock = await renderLoadedApp()

    fireEvent.click(screen.getByText('Cluster Fixture Headline'))
    await waitFor(() => expect(focusedKey()).toBe('item-1'))
    fireEvent.keyDown(document, { key: 'j' })
    await waitFor(() => expect(focusedKey()).toBe('sub-1-0'))

    fireEvent.keyDown(document, { key: 'n' })
    await waitFor(() => expect(focusedKey()).toBe('item-2'))
    await waitFor(() =>
      expect(postBody(fetchMock, '/api/clusters/100/read')).toEqual({
        is_read: true,
      }),
    )

    fireEvent.keyDown(document, { key: 'p' })
    await waitFor(() => expect(focusedKey()).toBe('item-1'))
    expect(
      fetchMock.mock.calls.filter(([input]) => String(input) === '/api/clusters/100/read'),
    ).toHaveLength(1)
  })

  it('TestArrowRightOpensSourceThenArrowLeftWalksBackToSummaryAndFolds', async () => {
    await renderLoadedApp()

    fireEvent.click(screen.getByText('Cluster Fixture Headline'))
    await waitFor(() => expect(focusedKey()).toBe('item-1'))

    fireEvent.keyDown(document, { key: 'ArrowRight' })
    await waitFor(() => expect(focusedKey()).toBe('sub-1-0'))
    expect(await screen.findByText('Member article body alpha')).toBeInTheDocument()

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() =>
      expect(screen.queryByText('Member article body alpha')).not.toBeInTheDocument(),
    )
    expect(screen.getByText('Alpha brief text')).toBeInTheDocument()
    expect(focusedKey()).toBe('sub-1-0')

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() => expect(focusedKey()).toBe('item-1'))

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() =>
      expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'false'),
    )
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()
  })

  it('TestDesktopArrowKeysExpandCollapsedSourcesThenOpenAndCollapseArticle', async () => {
    installMatchMedia(false)
    window.localStorage.setItem(
      'edition.uxSettings.v1',
      JSON.stringify({ cardView: 'full', collapseSources: 'always' }),
    )
    await renderLoadedApp()

    fireEvent.click(screen.getByText('Cluster Fixture Headline'))
    await waitFor(() => expect(focusedKey()).toBe('item-1'))

    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(toggle).toHaveTextContent('Articles')
    expect(toggle).toHaveTextContent('2 articles')
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /2 sources/ })).not.toBeInTheDocument()

    fireEvent.keyDown(document, { key: 'ArrowRight' })
    await waitFor(() =>
      expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'true'),
    )
    expect(screen.getByTestId('story-context-tray')).toBeInTheDocument()
    expect(screen.getByText('Member Alpha Title')).toBeInTheDocument()
    expect(focusedKey()).toBe('item-1')

    fireEvent.keyDown(document, { key: 'ArrowRight' })
    expect(
      await screen.findByText('Member article body alpha'),
    ).toBeInTheDocument()
    await waitFor(() => expect(focusedKey()).toBe('sub-1-0'))

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() =>
      expect(
        screen.queryByText('Member article body alpha'),
      ).not.toBeInTheDocument(),
    )
    expect(screen.getByText('Alpha brief text')).toBeInTheDocument()
    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'true')
    expect(focusedKey()).toBe('sub-1-0')

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() => expect(focusedKey()).toBe('item-1'))

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() =>
      expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'false'),
    )
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()
  })

  it('TestArrowRightOnStandaloneOpensHydratedBodyAndLeftCollapsesIt', async () => {
    await renderLoadedApp()

    expect(focusedKey()).toBe('item-0')
    fireEvent.keyDown(document, { key: 'ArrowRight' })
    expect(await screen.findByText('Lead story body')).toBeInTheDocument()

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() =>
      expect(screen.queryByText('Lead story body')).not.toBeInTheDocument(),
    )
    expect(screen.getByText('A lead story.')).toBeInTheDocument()
  })

  it('TestMinusDimsToSingleLineStripInRankedAndChrono', async () => {
    const fetchMock = await renderLoadedApp()

    fetchMock.mockClear()
    const sidebar = screen.getByTestId('sidebar')
    expect(within(sidebar).getByTestId('scope-all')).toHaveTextContent('5')

    fireEvent.keyDown(document, { key: '-' })

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/feedback')).toEqual({
        target_type: 'article',
        target_id: 1,
        value: -1,
      }),
    )
    expect(readMutationCalls(fetchMock)).toHaveLength(0)
    expect(within(sidebar).getByTestId('scope-all')).toHaveTextContent('5')
    expect(screen.getByText('Muted')).toBeInTheDocument()
    expect(screen.getByText('Muted · Techmeme')).toBeInTheDocument()

    const strip = screen.getByText('Standalone Lead Story').closest('li')
    await waitFor(() => expect(strip).toHaveAttribute('data-dimmed', 'true'))

    fireEvent.keyDown(document, { key: 'r' })
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Chronological' })).toHaveAttribute(
        'aria-pressed',
        'true',
      ),
    )
    await waitFor(() =>
      expect(screen.queryByText('Muted · Techmeme')).not.toBeInTheDocument(),
    )

    fireEvent.keyDown(document, { key: '-' })
    await waitFor(() =>
      expect(screen.getByText('Muted · Techmeme')).toBeInTheDocument(),
    )
    await waitFor(() =>
      expect(screen.queryByText('Muted')).not.toBeInTheDocument(),
    )
    expect(screen.getByText('Standalone Lead Story').closest('li')).toHaveAttribute(
      'data-dimmed',
      'true',
    )
  })

  it('TestArrowRightPeeksDimmedStripAndArrowLeftFoldsItBack', async () => {
    await renderLoadedApp()

    fireEvent.keyDown(document, { key: '-' })
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Show' })).toBeInTheDocument(),
    )

    fireEvent.keyDown(document, { key: 'ArrowRight' })
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: 'Show' })).not.toBeInTheDocument(),
    )
    expect(screen.getByRole('button', { name: /Read full post/ })).toBeInTheDocument()

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Show' })).toBeInTheDocument(),
    )
  })

  it('TestLinkblogPreviewIsInlineAndUnsafeLinksAreStripped', async () => {
    const fetchMock = await renderLoadedApp()

    const link = screen.getByRole('link', { name: 'Example' })
    expect(link).toHaveAttribute('href', 'https://example.com/roundup')
    expect(document.querySelector('a[href^="javascript:"]')).toBeNull()
    expect(screen.getByText(/unsafe link/)).toBeInTheDocument()

    fireEvent.click(screen.getByText('Linkblog Roundup'))
    await waitFor(() => expect(focusedKey()).toBe('item-2'))
    fireEvent.keyDown(document, { key: 'ArrowRight' })
    expect(await screen.findByText('Linkblog hydrated body')).toBeInTheDocument()
    expect(
      fetchMock.mock.calls.some(([input]) => String(input) === '/api/articles/4'),
    ).toBe(true)
  })

  it('compares a focused story with c and opens a selected source', async () => {
    let comparisonCalls = 0
    await renderLoadedApp(
      readerRoutes({
        'GET /api/clusters/100/comparison': () => {
          comparisonCalls += 1
          return jsonResponse({
            cluster_id: 100,
            status: 'none',
            independent_source_count: 2,
            groups: [
              { article_id: 2, text: 'full' },
              { article_id: 3, text: 'partial' },
            ],
          })
        },
      }),
    )

    // A standalone article has nothing to compare.
    fireEvent.keyDown(document, { key: 'c' })
    expect(screen.queryByRole('region', { name: 'Compare coverage' })).toBeNull()

    fireEvent.click(screen.getByText('Cluster Fixture Headline'))
    await waitFor(() => expect(focusedKey()).toBe('item-1'))
    // Fold the source list so selecting a source has to open it.
    fireEvent.keyDown(document, { key: 'o' })
    expect(document.querySelector('[data-focus-key="sub-1-1"]')).toBeNull()

    fireEvent.keyDown(document, { key: 'c' })
    const panel = screen.getByRole('region', { name: 'Compare coverage' })
    await waitFor(() =>
      expect(within(panel).getByRole('status')).toHaveTextContent(
        'The Verge provided only a summary.',
      ),
    )
    expect(comparisonCalls).toBe(1)

    fireEvent.click(within(panel).getByRole('button', { name: /Member Beta Title/ }))
    await waitFor(() => expect(focusedKey()).toBe('sub-1-1'))
    const row = document.querySelector('[data-focus-key="sub-1-1"]') as HTMLElement
    const rowButton = within(row).getAllByRole('button')[0]
    await waitFor(() => expect(row).toHaveFocus())
    expect(rowButton).toHaveAttribute('aria-expanded', 'true')

    // Selecting it again keeps it open, and c works from the source too.
    fireEvent.click(within(panel).getByRole('button', { name: /Member Beta Title/ }))
    expect(rowButton).toHaveAttribute('aria-expanded', 'true')
    // Enter from where focus landed collapses it.
    fireEvent.keyDown(row, { key: 'Enter' })
    expect(rowButton).toHaveAttribute('aria-expanded', 'false')
    fireEvent.keyDown(document, { key: 'c' })
    expect(screen.queryByRole('region', { name: 'Compare coverage' })).toBeNull()
  })

  it('compares facts only when asked and shows the result', async () => {
    const groups = [
      { article_id: 2, text: 'full' },
      { article_id: 3, text: 'full' },
    ]
    let generated = 0
    await renderLoadedApp(
      readerRoutes({
        'GET /api/clusters/100/comparison': () =>
          jsonResponse({ cluster_id: 100, status: 'none', ai_available: true, groups }),
        'POST /api/clusters/100/comparison': () => {
          generated += 1
          return jsonResponse({
            cluster_id: 100,
            status: 'ready',
            ai_available: true,
            compared_source_count: 2,
            groups,
            comparison: {
              shared: [
                {
                  text: 'Both report the launch.',
                  evidence: [
                    { article_id: 2, quote: 'the launch happened on Monday' },
                    { article_id: 3, quote: 'it launched on Monday morning' },
                  ],
                },
              ],
              single_source: [],
              conflicts: [],
              sources: [],
            },
          })
        },
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Compare' }))
    const panel = screen.getByRole('region', { name: 'Compare coverage' })
    const button = await within(panel).findByRole('button', { name: 'Compare facts' })
    expect(generated).toBe(0)
    fireEvent.click(button)
    fireEvent.click(await within(panel).findByRole('button', { name: /Both report the launch/ }))
    expect(within(panel).getByText('it launched on Monday morning')).toBeInTheDocument()
    expect(generated).toBe(1)
  })

  it('applies a changed AI setting to an open comparison', async () => {
    let checked = true
    await renderLoadedApp(
      readerRoutes({
        'GET /api/clusters/100/comparison': () =>
          jsonResponse({
            cluster_id: 100,
            status: 'ready',
            ai_available: true,
            compared_source_count: 2,
            groups: [
              { article_id: 2, text: 'full' },
              { article_id: 3, text: 'full' },
            ],
            comparison: { shared: [], single_source: [], conflicts: [], sources: [] },
            ...(checked ? {} : { single_source_skipped: 'off' }),
          }),
        'GET /api/settings/ai': () =>
          jsonResponse({ check_single_source: true, comparison_text_limit: 32000 }),
        'PUT /api/settings/ai': () => {
          checked = false
          return jsonResponse({ check_single_source: false, comparison_text_limit: 32000 })
        },
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Compare' }))
    const panel = screen.getByRole('region', { name: 'Compare coverage' })
    expect(await within(panel).findByText(/No clear differences/)).toBeInTheDocument()
    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', { name: 'Settings' }),
    )
    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    fireEvent.click(within(dialog).getByRole('tab', { name: 'AI' }))
    fireEvent.click(await within(dialog).findByRole('button', { name: 'Off' }))
    expect(await within(panel).findByText(/turned off in Settings/)).toBeInTheDocument()
  })

  it('reloads an open comparison when the story gains a source', async () => {
    let calls = 0
    let grown = false
    await renderLoadedApp(
      readerRoutes({
        'GET /api/stream': () =>
          jsonResponse({
            ...streamPageFixture,
            items: [
              standaloneItem,
              grown
                ? {
                    ...clusterItem,
                    distinct_feed_count: 3,
                    article_count: 3,
                    articles: [memberAlpha, memberBeta, { ...memberBeta, id: 33, feed_id: 9 }],
                  }
                : clusterItem,
            ],
          }),
        'GET /api/clusters/100/comparison': () => {
          calls += 1
          return jsonResponse({ cluster_id: 100, status: 'none', groups: [] })
        },
        'DELETE /api/feeds/1': () => {
          grown = true
          return jsonResponse({})
        },
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Compare' }))
    const panel = screen.getByRole('region', { name: 'Compare coverage' })
    await waitFor(() => expect(calls).toBe(1))
    expect(within(panel).getAllByRole('listitem')).toHaveLength(2)

    // Unsubscribing refreshes the stream in place, so the panel stays open.
    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', { name: 'Settings' }),
    )
    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Feeds' }))
    const feedRow = within(dialog).getByTestId('manage-feed-1')
    fireEvent.click(within(feedRow).getByRole('button', { name: 'Unsubscribe Techmeme' }))
    fireEvent.click(
      within(feedRow).getByRole('button', { name: 'Confirm unsubscribe Techmeme' }),
    )
    await waitFor(() => expect(within(panel).getAllByRole('listitem')).toHaveLength(3))
    await waitFor(() => expect(calls).toBe(2))
  })

  it('Enter on Compare leaves the source list alone', async () => {
    await renderLoadedApp()
    fireEvent.click(screen.getByText('Cluster Fixture Headline'))
    await waitFor(() => expect(focusedKey()).toBe('item-1'))
    fireEvent.keyDown(screen.getByRole('button', { name: 'Compare' }), { key: 'Enter' })
    expect(document.querySelector('[data-focus-key="sub-1-1"]')).not.toBeNull()
  })

  it('fills in a comparison opened offline once the connection is back', async () => {
    let calls = 0
    await renderLoadedApp(
      readerRoutes({
        'GET /api/clusters/100/comparison': () => {
          calls += 1
          return jsonResponse({
            cluster_id: 100,
            status: 'none',
            groups: [
              { article_id: 2, text: 'full' },
              { article_id: 3, text: 'partial' },
            ],
          })
        },
      }),
    )
    const online = vi.spyOn(window.navigator, 'onLine', 'get').mockReturnValue(false)
    fireEvent(window, new Event('offline'))
    fireEvent.click(screen.getByRole('button', { name: 'Compare' }))
    const panel = screen.getByRole('region', { name: 'Compare coverage' })
    await waitFor(() =>
      expect(within(panel).getByRole('status')).toHaveTextContent("You're offline."),
    )
    expect(calls).toBe(0)

    online.mockReturnValue(true)
    fireEvent(window, new Event('online'))
    await waitFor(() =>
      expect(within(panel).getByRole('status')).toHaveTextContent(
        'The Verge provided only a summary.',
      ),
    )
    online.mockRestore()
  })

  it('TestMMarksClusterReadAndUpdatesSidebar', async () => {
    const fetchMock = await renderLoadedApp()

    fireEvent.click(screen.getByText('Cluster Fixture Headline'))
    await waitFor(() => expect(focusedKey()).toBe('item-1'))

    fetchMock.mockClear()
    const sidebar = screen.getByTestId('sidebar')
    expect(within(sidebar).getByTestId('scope-all')).toHaveTextContent('5')

    fireEvent.keyDown(document, { key: 'm' })

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/clusters/100/read')).toEqual({
        is_read: true,
      }),
    )

    await waitFor(() =>
      expect(within(sidebar).getByTestId('scope-all')).toHaveTextContent('4'),
    )
  })

  it('TestLoginScreenWhenAuthRequired', async () => {
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
      }),
    )

    render(<App />)

    expect(await screen.findByLabelText('Password')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Sign in' })).toBeInTheDocument()
    expect(screen.queryByText('Standalone Lead Story')).not.toBeInTheDocument()

    const calls = streamCalls(fetchMock)
    expect(calls).toHaveLength(0)
  })

  it('TestSystemThemeAppliesOnLoginScreenAndTracksLiveOsChanges', async () => {
    const media = installThemeMatchMedia(true)
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
      }),
    )

    render(<App />)

    expect(await screen.findByLabelText('Password')).toBeInTheDocument()
    expectResolvedTheme('dark')
    expect(document.documentElement.dataset.themePreference).toBe('system')

    act(() => media.setSystemPrefersDark(false))
    expectResolvedTheme('light')
  })

  it('TestSystemThemeAppliesOnSetupScreenBeforeSignIn', async () => {
    installThemeMatchMedia(true)
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: false,
            setup_required: true,
          }),
      }),
    )

    render(<App />)

    expect(await screen.findByText('Create your account')).toBeInTheDocument()
    expectResolvedTheme('dark')
  })

  it('TestArrowLeftCollapsePreservesScrollAnchorOnSubArticle', async () => {
    await renderLoadedApp()

    fireEvent.click(screen.getByText('Cluster Fixture Headline'))
    await waitFor(() => expect(focusedKey()).toBe('item-1'))

    fireEvent.keyDown(document, { key: 'ArrowRight' })
    await waitFor(() => expect(focusedKey()).toBe('sub-1-0'))
    expect(
      await screen.findByText('Member article body alpha'),
    ).toBeInTheDocument()

    const subNode = document.querySelector<HTMLElement>('[data-focus-key="sub-1-0"]')
    expect(subNode).not.toBeNull()
    const scrollIntoView = vi.fn()
    Object.defineProperty(subNode!, 'scrollIntoView', {
      configurable: true,
      value: scrollIntoView,
    })

    fireEvent.keyDown(document, { key: 'ArrowLeft' })
    await waitFor(() =>
      expect(
        screen.queryByText('Member article body alpha'),
      ).not.toBeInTheDocument(),
    )
    await waitFor(() =>
      expect(scrollIntoView).toHaveBeenCalledWith({ block: 'start' }),
    )
  })

  it('TestSingleFeedHeaderAllowsQuickEditAndUnsubscribe', async () => {
    let deletedFeedId: number | null = null
    let patchedBody: unknown = null
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'PATCH /api/feeds/1': ({ init }) => {
          patchedBody = init?.body ? JSON.parse(String(init.body)) : null
          return jsonResponse({
            id: 1,
            kind: 'rss',
            title: 'Techmeme',
            url: 'https://techmeme.example/new-feed',
            category_id: 9,
            category_name: 'News',
            unread_count: 3,
            error_count: 0,
            paused: false,
          })
        },
        'DELETE /api/feeds/1': () => {
          deletedFeedId = 1
          return { ok: true, status: 204, json: async () => undefined } as unknown as Response
        },
      }),
    )

    // On All Unread, single-feed Edit/Unsubscribe actions do not appear.
    expect(screen.queryByRole('button', { name: 'Edit feed' })).not.toBeInTheDocument()

    // Navigate to single feed Techmeme.
    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Feeds' }))
    fireEvent.click(within(sidebar).getByTestId('feed-row-1'))

    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'Techmeme' }).length).toBeGreaterThan(0),
    )

    // Quick Edit opens unified Settings directly to Feeds on Techmeme in edit mode.
    const editButtons = screen.getAllByRole('button', { name: 'Edit feed' })
    fireEvent.click(editButtons[0])

    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    expect(within(dialog).getByRole('tab', { name: 'Feeds' })).toHaveAttribute('aria-selected', 'true')
    const feedRow = within(dialog).getByTestId('manage-feed-1')
    const urlInput = within(feedRow).getByLabelText('Feed URL')
    expect(urlInput).toHaveValue('https://techmeme.example/feed')

    // Reader hotkeys must stay inert while Settings is open on Feeds.
    fetchMock.mockClear()
    fireEvent.keyDown(document, { key: 'm' })
    fireEvent.keyDown(document, { key: '?' })
    expect(screen.queryByRole('dialog', { name: /shortcuts/i })).not.toBeInTheDocument()
    expect(readMutationCalls(fetchMock)).toHaveLength(0)

    fireEvent.change(urlInput, { target: { value: 'https://techmeme.example/new-feed' } })
    fireEvent.click(within(feedRow).getByRole('button', { name: 'Save' }))

    await waitFor(() =>
      expect(patchedBody).toEqual({ url: 'https://techmeme.example/new-feed' }),
    )

    fireEvent.click(within(dialog).getByRole('button', { name: 'Close settings' }))
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: 'Settings' })).not.toBeInTheDocument(),
    )

    // Quick Unsubscribe in feed header requires confirmation, then returns to All Unread.
    fireEvent.click(screen.getByRole('button', { name: 'Unsubscribe from Techmeme' }))
    expect(deletedFeedId).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Confirm unsubscribe from Techmeme' }))

    await waitFor(() => expect(deletedFeedId).toBe(1))
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'All Unread' }).length).toBeGreaterThan(0),
    )
    expect(fetchMock).toHaveBeenCalled()
  })

  it('TestDesktopHeaderWrapsContextualActionsWithoutClippingAtTabletWidths', async () => {
    await renderLoadedApp()

    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Feeds' }))
    fireEvent.click(within(sidebar).getByTestId('feed-row-1'))
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'Techmeme' }).length).toBeGreaterThan(0),
    )

    const header = screen.getByTestId('desktop-header')
    expect(header).toHaveClass('flex-wrap', 'gap-y-1.5', 'min-h-[56px]')
    expect(header).not.toHaveClass('flex-nowrap')
    expect(header).not.toHaveClass('lg:flex-nowrap')

    const primary = screen.getByTestId('desktop-header-primary')
    expect(primary).toHaveClass('flex-1', 'min-w-[20rem]', 'items-center')
    expect(within(primary).getByRole('heading', { name: 'Techmeme' })).toBeInTheDocument()
    expect(within(primary).getByRole('group', { name: 'Sort order' })).toBeInTheDocument()
    expect(within(primary).getByRole('group', { name: 'Read filter' })).toBeInTheDocument()

    const actions = screen.getByTestId('desktop-header-actions')
    expect(actions).toHaveClass('ml-auto', 'min-w-0', 'flex-wrap', 'justify-end')
    for (const name of [
      'Edit feed',
      'Unsubscribe from Techmeme',
      'Mark all as read',
      'Settings',
    ]) {
      expect(within(actions).getByRole('button', { name })).toBeInTheDocument()
    }
    expect(within(actions).getByRole('searchbox', { name: 'Search' })).toBeInTheDocument()
  })

  it('TestManageFeedsUnsubscribeRefreshesAllUnreadStream', async () => {
    let unsubscribed = false
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse(
            clone(
              unsubscribed
                ? {
                    ...sidebarFixture,
                    feeds: sidebarFixture.feeds.filter((feed) => feed.id !== 1),
                  }
                : sidebarFixture,
            ),
          ),
        'GET /api/stream': () =>
          jsonResponse(
            clone(
              unsubscribed
                ? { items: [clusterItem, linkblogItem], has_more: false }
                : streamPageFixture,
            ),
          ),
        'DELETE /api/feeds/1': () => {
          unsubscribed = true
          return {
            ok: true,
            status: 204,
            json: async () => undefined,
          } as unknown as Response
        },
      }),
    )

    expect(screen.getByText('Standalone Lead Story')).toBeInTheDocument()
    const streamCallsBefore = streamCalls(fetchMock).length

    expect(within(screen.getByTestId('sidebar')).queryByRole('button', { name: 'Manage feeds' })).not.toBeInTheDocument()
    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', { name: 'Settings' }),
    )
    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Feeds' }))
    const feedRow = within(dialog).getByTestId('manage-feed-1')
    fireEvent.click(within(feedRow).getByRole('button', { name: 'Unsubscribe Techmeme' }))
    fireEvent.click(
      within(feedRow).getByRole('button', { name: 'Confirm unsubscribe Techmeme' }),
    )

    await waitFor(() => expect(unsubscribed).toBe(true))
    await waitFor(() =>
      expect(streamCalls(fetchMock).length).toBeGreaterThan(streamCallsBefore),
    )
    await waitFor(() =>
      expect(screen.queryByText('Standalone Lead Story')).not.toBeInTheDocument(),
    )
  })

  it('TestSingleFeedHeaderUnsubscribeFailureShowsToastAndResetsConfirm', async () => {
    await renderLoadedApp(
      readerRoutes({
        'DELETE /api/feeds/1': () => jsonResponse({ error: 'Server exploded' }, 500),
      }),
    )

    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Feeds' }))
    fireEvent.click(within(sidebar).getByTestId('feed-row-1'))
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'Techmeme' }).length).toBeGreaterThan(0),
    )

    fireEvent.click(screen.getByRole('button', { name: 'Unsubscribe from Techmeme' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm unsubscribe from Techmeme' }))

    expect(await screen.findByText('Server exploded')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Unsubscribe from Techmeme' })).toBeInTheDocument()
  })

  it('TestCustomTopicCreationAndHeaderEditDelete', async () => {
    let createdBody: unknown = null
    let deletedTopicId: number | null = null
    let topicsList = [
      ...clone(sidebarFixture.topics),
      {
        id: 22,
        slug: 'custom-keyboards',
        name: 'Keyboards',
        description: 'Split mechanical keyboards and custom firmware.',
        source: 'manual' as const,
        prompt: 'Split mechanical keyboards and custom firmware.',
        unread_count: 2,
        feedback_value: 0 as const,
        is_dimmed: false,
        sort_score: 2,
      },
    ]

    await renderLoadedApp(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse({ ...clone(sidebarFixture), topics: clone(topicsList) }),
        'POST /api/topics': ({ init }) => {
          createdBody = init?.body ? JSON.parse(String(init.body)) : null
          return jsonResponse(
            {
              id: 25,
              slug: 'custom-outages',
              name: 'Outages',
              description: 'Production outage postmortems.',
              source: 'manual',
              prompt: 'Production outage postmortems.',
              status: 'active',
            },
            201,
          )
        },
        'DELETE /api/topics/22': () => {
          deletedTopicId = 22
          topicsList = topicsList.filter((t) => t.id !== 22)
          return { ok: true, status: 204, json: async () => undefined } as unknown as Response
        },
      }),
    )

    // Open Manage topics from Sidebar Topics header.
    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Manage topics' }))
    const dialog = await screen.findByRole('dialog', { name: 'Manage topics' })

    fireEvent.change(within(dialog).getByLabelText('Topic name'), {
      target: { value: 'Outages' },
    })
    fireEvent.change(within(dialog).getByLabelText('Clustering prompt'), {
      target: { value: 'Production outage postmortems.' },
    })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create topic' }))

    await waitFor(() =>
      expect(createdBody).toEqual({
        name: 'Outages',
        prompt: 'Production outage postmortems.',
      }),
    )

    fireEvent.click(within(dialog).getByRole('button', { name: 'Close topic manager' }))
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: 'Manage topics' })).not.toBeInTheDocument(),
    )

    // Select custom topic Keyboards -> header shows Edit and Delete controls.
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Keyboards 2' }))
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'Keyboards' }).length).toBeGreaterThan(0),
    )

    fireEvent.click(screen.getByRole('button', { name: 'Delete topic Keyboards' }))
    expect(deletedTopicId).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete topic Keyboards' }))

    await waitFor(() => expect(deletedTopicId).toBe(22))
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'All Unread' }).length).toBeGreaterThan(0),
    )
  })

  it('TestMobileBottomTabBarNavigatesOpensSearchAndOpensLibrary', async () => {
    await renderFrontPageApp()

    const tabBar = screen.getByTestId('mobile-tab-bar')

    // The home tab is selected on the Front Page.
    expect(
      within(tabBar).getByRole('button', { name: 'Edition' }),
    ).toHaveAttribute('aria-current', 'page')

    // Unread tab opens the All Unread stream.
    fireEvent.click(within(tabBar).getByRole('button', { name: 'Unread' }))
    await screen.findByTestId('stream-list')
    expect(
      within(tabBar).getByRole('button', { name: 'Unread' }),
    ).toHaveAttribute('aria-current', 'page')

    // The mobile header Search button reveals the mobile search bar.
    fireEvent.click(screen.getByRole('button', { name: 'Search' }))
    const mobileSearch = screen.getByTestId('mobile-search-bar')
    expect(within(mobileSearch).getByLabelText('Search stories')).toBeInTheDocument()

    // The visible All | Unread switch in the single-row header shows read posts.
    fireEvent.click(
      within(screen.getByTestId('mobile-header-row')).getByRole('button', {
        name: 'All',
      }),
    )
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'All Stories' }).length).toBeGreaterThan(0),
    )

    // Saved tab switches scope cleanly.
    fireEvent.click(within(tabBar).getByRole('button', { name: /Saved/ }))
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'Saved' }).length).toBeGreaterThan(0),
    )

    // Library tab opens the mobile drawer.
    fireEvent.click(within(tabBar).getByRole('button', { name: 'Library' }))
    expect(screen.getByRole('button', { name: 'Close sidebar' })).toBeInTheDocument()
  })

  it('TestMobileSearchBarLabelsMarkResultsWhenQueryIsActive', async () => {
    await renderLoadedApp()

    fireEvent.click(
      within(screen.getByTestId('mobile-header-row')).getByTestId(
        'mobile-header-search',
      ),
    )
    const searchBar = await screen.findByTestId('mobile-search-bar')
    expect(
      within(searchBar).getByRole('button', { name: 'Mark all as read' }),
    ).toBeInTheDocument()

    fireEvent.change(within(searchBar).getByLabelText('Search stories'), {
      target: { value: 'nixie' },
    })

    await waitFor(() =>
      expect(
        within(screen.getByTestId('mobile-search-bar')).getByRole('button', {
          name: 'Mark results as read',
        }),
      ).toBeInTheDocument(),
    )
  })

  it('TestMobileSearchBarHidesMarkAllOnSavedScope', async () => {
    await renderLoadedApp()

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByTestId('scope-saved'),
    )
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'Saved' }).length).toBeGreaterThan(0),
    )

    fireEvent.click(
      within(screen.getByTestId('mobile-header-row')).getByTestId(
        'mobile-header-search',
      ),
    )
    const searchBar = await screen.findByTestId('mobile-search-bar')
    expect(
      within(searchBar).queryByRole('button', {
        name: /Mark (all|results) as read/,
      }),
    ).toBeNull()
  })

  it('TestFourEdgeSafeAreaLayoutClassesAreWiredAcrossMobileSurfaces', async () => {
    await renderFrontPageApp()

    expect(screen.getByTestId('mobile-header-row')).toHaveClass(
      'pl-2',
      'pr-[calc(0.5rem+var(--safe-right))]',
    )
    expect(screen.getByTestId('front-page')).toHaveClass('safe-px-stream')
    expect(screen.getByTestId('mobile-tab-bar')).toHaveClass('safe-px-2')
    expect(screen.getByTestId('sidebar')).toHaveClass('pl-[var(--safe-left)]')

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByTestId('scope-all'),
    )
    expect(await screen.findByTestId('stream-list')).toHaveClass(
      'safe-px-stream',
    )
    expect(
      within(screen.getByTestId('mobile-header-row')).getByRole('button', {
        name: 'All',
      }),
    ).toBeInTheDocument()
    expect(screen.queryByTestId('mobile-stream-bar')).not.toBeInTheDocument()
  })

  it('TestMobileStreamOptionsGlassPopoverSwitchesSortAndMarksAllRead', async () => {
    const fetchMock = await renderLoadedApp()

    const headerRow = screen.getByTestId('mobile-header-row')
    const optionsButton = within(headerRow).getByTestId('mobile-stream-options')
    expect(optionsButton).toHaveAttribute('aria-expanded', 'false')

    fireEvent.click(optionsButton)
    expect(optionsButton).toHaveAttribute('aria-expanded', 'true')
    const popover = screen.getByTestId('mobile-stream-options-popover')
    expect(popover).toHaveClass('edition-glass-popover')
    expect(popover).toHaveClass('w-64', 'max-w-[calc(100vw-2rem)]')
    expect(
      within(popover).getByRole('button', { name: 'Ranked' }),
    ).toHaveAttribute('aria-pressed', 'true')
    expect(
      within(popover).getByRole('button', { name: 'Chronological' }),
    ).toHaveAttribute('aria-pressed', 'false')
    expect(
      within(popover).getByRole('button', { name: 'Mark loaded as read (3)' }),
    ).toBeInTheDocument()
    expect(
      within(popover).getByRole('button', { name: 'Mark all stories as read (5)' }),
    ).toBeInTheDocument()
    expect(
      within(popover).queryByRole('button', { name: 'Read all' }),
    ).not.toBeInTheDocument()

    fireEvent.click(
      within(popover).getByRole('button', { name: 'Chronological' }),
    )
    await waitFor(() =>
      expect(
        screen.queryByTestId('mobile-stream-options-popover'),
      ).not.toBeInTheDocument(),
    )
    await waitFor(() =>
      expect(
        streamCalls(fetchMock).some(([input]) =>
          String(input).includes('sort=chrono'),
        ),
      ).toBe(true),
    )

    fireEvent.click(optionsButton)
    fireEvent.click(
      within(screen.getByTestId('mobile-stream-options-popover')).getByRole(
        'button',
        { name: 'Mark all stories as read (5)' },
      ),
    )
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(([input]) =>
          String(input).startsWith('/api/stream/mark-all-read'),
        ),
      ).toBe(true),
    )
    expect(
      screen.queryByTestId('mobile-stream-options-popover'),
    ).not.toBeInTheDocument()
  })

  it('TestInfiniteScrollSentinelLoadsNextPageAndDeduplicatesOverlappingItems', async () => {
    installIntersectionObserver()
    const secondPageStory: StreamItem = {
      ...clone(standaloneItem),
      id: 31,
      headline: 'Second Page Story',
      url: 'https://example.com/articles/31',
    }
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          jsonResponse(
            url.searchParams.get('cursor') === 'cursor-1'
              ? {
                  items: [clone(standaloneItem), clone(clusterItem), secondPageStory],
                  has_more: false,
                }
              : {
                  items: clone(streamPageFixture.items),
                  next_cursor: 'cursor-1',
                  has_more: true,
                },
          ),
      }),
    )

    expect(
      screen.queryByRole('button', { name: 'Load more' }),
    ).not.toBeInTheDocument()
    expect(screen.getByTestId('stream-load-more-sentinel')).toBeInTheDocument()
    await waitFor(() => expect(sentinelObserver()).toBeDefined())
    expect(sentinelObserver()?.options).toEqual({ rootMargin: '600px 0px' })

    act(() => {
      sentinelObserver()!.trigger(true)
    })

    await waitFor(() =>
      expect(
        streamCalls(fetchMock).some(([input]) =>
          String(input).includes('cursor=cursor-1'),
        ),
      ).toBe(true),
    )
    expect(await screen.findByText('Second Page Story')).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.getAllByText('Standalone Lead Story')).toHaveLength(1),
    )
    expect(screen.getAllByText('Cluster Fixture Headline')).toHaveLength(1)
  })

  it('TestMobileStreamOptionsOffersWholeFeedAndTopicMarkAllAsRead', async () => {
    await renderLoadedApp()
    const sidebar = screen.getByTestId('sidebar')
    const optionsButton = within(
      screen.getByTestId('mobile-header-row'),
    ).getByTestId('mobile-stream-options')

    fireEvent.click(within(sidebar).getByRole('button', { name: 'Feeds' }))
    fireEvent.click(within(sidebar).getByTestId('feed-row-1'))
    await waitFor(() =>
      expect(within(sidebar).getByTestId('feed-row-1')).toHaveAttribute(
        'aria-current',
        'page',
      ),
    )
    fireEvent.click(optionsButton)
    expect(
      await screen.findByRole('button', { name: 'Mark whole feed as read (3)' }),
    ).toBeInTheDocument()
    fireEvent.keyDown(document, { key: 'Escape' })

    const topicRow = within(sidebar)
      .getAllByTestId('topic-row')
      .find((row) => row.getAttribute('data-topic-id') === '7')
    expect(topicRow).toBeDefined()
    fireEvent.click(within(topicRow!).getByRole('button', { name: /^Nixie/ }))
    await waitFor(() =>
      expect(within(topicRow!).getByRole('button', { name: /^Nixie/ })).toHaveAttribute(
        'aria-current',
        'page',
      ),
    )
    fireEvent.click(optionsButton)
    expect(
      await screen.findByRole('button', { name: 'Mark whole topic as read (3)' }),
    ).toBeInTheDocument()
  })

  it('TestDesktopMarkAllReadMenuMarksLoadedItemsOrWholeStream', async () => {
    const fetchMock = await renderLoadedApp()
    const button = screen.getByTestId('desktop-mark-all-read')
    expect(button).toHaveTextContent('Mark all as read')
    expect(button).toHaveAttribute('aria-haspopup', 'menu')
    expect(button).toHaveAttribute('aria-expanded', 'false')

    fireEvent.click(button)
    expect(button).toHaveAttribute('aria-expanded', 'true')
    const menu = screen.getByRole('menu')
    expect(menu).toHaveClass('w-64')
    expect(
      within(menu).getByRole('menuitem', { name: 'Mark loaded as read (3)' }),
    ).toBeInTheDocument()
    expect(
      within(menu).getByRole('menuitem', {
        name: 'Mark all stories as read (5)',
      }),
    ).toBeInTheDocument()

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(screen.queryByRole('menu')).not.toBeInTheDocument()

    fireEvent.click(button)
    fireEvent.pointerDown(document.body)
    expect(screen.queryByRole('menu')).not.toBeInTheDocument()

    fireEvent.click(button)
    fireEvent.click(
      within(screen.getByRole('menu')).getByRole('menuitem', {
        name: 'Mark loaded as read (3)',
      }),
    )
    await waitFor(() =>
      expect(postBodies(fetchMock, '/api/articles/read-bulk')[0]).toEqual({
        article_ids: [1, 2, 3, 4],
        is_read: true,
      }),
    )
    expect(
      await screen.findByText('Marked 3 loaded items read'),
    ).toBeInTheDocument()

    fireEvent.click(button)
    fireEvent.click(
      within(screen.getByRole('menu')).getByRole('menuitem', {
        name: 'Mark all stories as read (5)',
      }),
    )
    await waitFor(() =>
      expect(
        postBodies(fetchMock, '/api/stream/mark-all-read')[0],
      ).toMatchObject({ scope: 'all', all: true }),
    )
  })

  it('TestShiftAInSavedScopeDoesNotMarkAnythingRead', async () => {
    const fetchMock = await renderLoadedApp()
    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByTestId('scope-saved'),
    )
    await waitFor(() =>
      expect(
        streamCalls(fetchMock).some(([input]) =>
          String(input).includes('scope=saved'),
        ),
      ).toBe(true),
    )

    fireEvent.keyDown(document, { key: 'A', shiftKey: true })
    await flushAsyncWork()

    expect(postBodies(fetchMock, '/api/articles/read-bulk')).toEqual([])
    expect(postBodies(fetchMock, '/api/stream/mark-all-read')).toEqual([])
  })

  it('TestMobileStreamOptionsClosesOnEscapeOutsideClickAndScopeChange', async () => {
    await renderLoadedApp()

    const headerRow = screen.getByTestId('mobile-header-row')
    const optionsButton = within(headerRow).getByTestId('mobile-stream-options')

    fireEvent.click(optionsButton)
    expect(screen.getByTestId('mobile-stream-options-popover')).toBeInTheDocument()
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(
      screen.queryByTestId('mobile-stream-options-popover'),
    ).not.toBeInTheDocument()

    fireEvent.click(optionsButton)
    expect(screen.getByTestId('mobile-stream-options-popover')).toBeInTheDocument()
    fireEvent.pointerDown(document.body)
    expect(
      screen.queryByTestId('mobile-stream-options-popover'),
    ).not.toBeInTheDocument()

    fireEvent.click(optionsButton)
    expect(screen.getByTestId('mobile-stream-options-popover')).toBeInTheDocument()
    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByTestId('scope-saved'),
    )
    expect(
      screen.queryByTestId('mobile-stream-options-popover'),
    ).not.toBeInTheDocument()
  })

  it('TestSwipeLeftSavesThePostWithoutMutingIt', async () => {
    const fetchMock = await renderLoadedApp()
    fetchMock.mockClear()

    const card = screen.getByText('Standalone Lead Story').closest('li')
    expect(card).not.toBeNull()

    fireEvent.pointerDown(card!, {
      pointerType: 'touch',
      clientX: 260,
      clientY: 100,
      button: 0,
    })
    fireEvent.pointerMove(card!, {
      pointerType: 'touch',
      clientX: 80,
      clientY: 102,
      button: 0,
    })
    fireEvent.pointerUp(card!, {
      pointerType: 'touch',
      clientX: 80,
      clientY: 102,
      button: 0,
    })

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/articles/1/save')).toEqual({
        is_saved: true,
      }),
    )
    const toast = await screen.findByRole('status')
    expect(toast).toHaveTextContent('Saved')
    expect(
      within(toast).getByRole('button', { name: 'Undo' }),
    ).toBeInTheDocument()
    expect(feedbackCalls(fetchMock)).toHaveLength(0)
  })

  it('TestClusterSwipeLeftUnsavesSavedMembersAndUndoResavesThem', async () => {
    const savedCluster: StreamItem = {
      ...clone(clusterItem),
      is_saved: true,
      articles: [
        { ...clone(memberAlpha), is_saved: false },
        { ...clone(memberBeta), is_saved: true },
      ],
    }
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/stream': () =>
          jsonResponse({
            items: [clone(standaloneItem), savedCluster, clone(linkblogItem)],
            has_more: false,
          }),
        'GET /api/articles/3': () =>
          jsonResponse({ ...clone(memberBeta), is_saved: true }),
      }),
    )
    fetchMock.mockClear()

    const card = screen.getByText('Cluster Fixture Headline').closest('li')
    expect(card).not.toBeNull()

    fireEvent.pointerDown(card!, {
      pointerType: 'touch',
      clientX: 260,
      clientY: 100,
      button: 0,
    })
    fireEvent.pointerMove(card!, {
      pointerType: 'touch',
      clientX: 80,
      clientY: 102,
      button: 0,
    })
    fireEvent.pointerUp(card!, {
      pointerType: 'touch',
      clientX: 80,
      clientY: 102,
      button: 0,
    })

    await waitFor(() =>
      expect(postBodies(fetchMock, '/api/articles/3/save')).toEqual([
        { is_saved: false },
      ]),
    )
    expect(postBodies(fetchMock, '/api/articles/2/save')).toEqual([])

    const toast = await screen.findByRole('status')
    expect(toast).toHaveTextContent('Removed from saved')

    fireEvent.click(within(toast).getByRole('button', { name: 'Undo' }))
    await waitFor(() =>
      expect(postBodies(fetchMock, '/api/articles/3/save')).toEqual([
        { is_saved: false },
        { is_saved: true },
      ]),
    )
    expect(postBodies(fetchMock, '/api/articles/2/save')).toEqual([])
  })

  it('TestScrollMarksPassedCardsReadUntilMarkReadOnScrollIsTurnedOff', async () => {
    Object.defineProperty(window, 'requestAnimationFrame', {
      configurable: true,
      writable: true,
      value: undefined,
    })
    const fetchMock = await renderLoadedApp()

    setScrollY(0)
    setCardBottom(0, 50)
    setCardBottom(1, 800)
    setCardBottom(2, 1200)

    await act(async () => {
      setScrollY(200)
      window.dispatchEvent(new Event('scroll'))
    })
    await flushAsyncWork()

    expect(postBody(fetchMock, '/api/articles/1/read')).toEqual({
      is_read: true,
    })
    await waitFor(() =>
      expect(
        screen.getByText('Standalone Lead Story').closest('li'),
      ).toHaveAttribute('data-read', 'true'),
    )

    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Settings' }))
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    fireEvent.click(
      within(dialog).getByRole('switch', { name: 'Mark read on scroll' }),
    )
    fireEvent.click(within(dialog).getByRole('button', { name: 'Done' }))
    await waitFor(() =>
      expect(
        screen.queryByRole('dialog', { name: 'Settings' }),
      ).not.toBeInTheDocument(),
    )

    fetchMock.mockClear()
    setCardBottom(1, 50)
    await act(async () => {
      setScrollY(400)
      window.dispatchEvent(new Event('scroll'))
    })
    await flushAsyncWork()

    expect(readMutationCalls(fetchMock)).toHaveLength(0)
  })

  it('TestMobileClustersStartCollapsedAndExpandOnTap', async () => {
    installMatchMedia(true)
    await renderLoadedApp()

    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(toggle).toHaveTextContent('Articles')
    expect(toggle).toHaveTextContent('2 articles')
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()
    expect(screen.queryByText('Member Alpha Title')).not.toBeInTheDocument()
    expect(screen.queryByText('Member Beta Title')).not.toBeInTheDocument()

    fireEvent.click(toggle)

    expect(await screen.findByText('Member Alpha Title')).toBeInTheDocument()
    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'true')
  })

  it('TestSettingsMovesMobileTabBarIntoTheRightGutter', async () => {
    installMatchMedia(true)
    await renderFrontPageApp()

    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Settings' }))
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    const gutterGroup = within(dialog).getByRole('group', {
      name: 'Navigation buttons',
    })
    fireEvent.click(
      within(gutterGroup).getByRole('button', { name: 'Right gutter' }),
    )
    fireEvent.click(within(dialog).getByRole('button', { name: 'Done' }))

    await waitFor(() =>
      expect(screen.getByTestId('mobile-tab-bar')).toHaveAttribute(
        'data-duo-gutter',
        'right',
      ),
    )
    const tabBar = screen.getByTestId('mobile-tab-bar')
    expect(
      within(tabBar).getByRole('button', { name: 'Search' }),
    ).toBeInTheDocument()
    expect(
      document.querySelector('.edition-reader-shell'),
    ).toHaveAttribute('data-duo-gutter', 'right')
  })

  it('TestShortLandscapeDoesNotForceASideGutter', async () => {
    installMatchMedia(true, true)
    window.localStorage.setItem(
      'edition.uxSettings.v1',
      JSON.stringify({ duoGutterMode: 'right' }),
    )
    await renderFrontPageApp()

    expect(screen.getByTestId('mobile-tab-bar')).not.toHaveAttribute(
      'data-duo-gutter',
    )
    expect(
      document.querySelector('.edition-reader-shell'),
    ).not.toHaveAttribute('data-duo-gutter')
  })

  it('TestSettingsPromptEditsAreSavedThroughTheAPI', async () => {
    const fetchMock = await renderFrontPageApp(
      readerRoutes({
        'GET /api/settings/prompts': () =>
          jsonResponse({ prompts: [clone(promptFixture)] }),
        'PUT /api/settings/prompts/story_overview': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as { prompt: string }
          return jsonResponse({
            ...clone(promptFixture),
            prompt: body.prompt,
            is_custom: true,
            updated_at: '2026-11-29T22:00:00Z',
          })
        },
      }),
    )

    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Settings' }))
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })

    fireEvent.click(within(dialog).getByRole('tab', { name: 'Prompts' }))
    const field = await within(dialog).findByRole('textbox', {
      name: 'Story cluster overview',
    })
    expect(field).toHaveValue(promptFixture.prompt)

    fireEvent.change(field, {
      target: { value: 'Give every cluster a calm, factual overview.' },
    })
    fireEvent.click(
      within(dialog).getByRole('button', { name: 'Save prompt' }),
    )

    await waitFor(() => {
      const call = fetchMock.mock.calls.find(
        ([input, init]) =>
          String(input) === '/api/settings/prompts/story_overview' &&
          (init?.method ?? 'GET').toUpperCase() === 'PUT',
      )
      expect(call).toBeDefined()
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({
        prompt: 'Give every cluster a calm, factual overview.',
      })
    })

    expect(await within(dialog).findByText('Customized')).toBeInTheDocument()
    expect(
      within(dialog).getByRole('textbox', { name: 'Story cluster overview' }),
    ).toHaveValue('Give every cluster a calm, factual overview.')
  })

  it('TestDesktopCompactCardViewAndCollapseSourcesSettingsApplyImmediately', async () => {
    installMatchMedia(false)
    await renderLoadedApp()

    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Settings' }))
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })

    fireEvent.click(within(dialog).getByRole('button', { name: 'Compact' }))
    fireEvent.click(
      within(within(dialog).getByRole('group', { name: 'Collapse articles & social' }))
        .getByRole('button', { name: 'Always' }),
    )
    fireEvent.click(within(dialog).getByRole('button', { name: 'Done' }))
    await waitFor(() =>
      expect(
        screen.queryByRole('dialog', { name: 'Settings' }),
      ).not.toBeInTheDocument(),
    )

    expect(
      screen.getByText('Cluster Fixture Headline').closest('li'),
    ).toHaveAttribute('data-compact', 'true')
    expect(document.querySelector('[data-card-mobile-preview]')).not.toBeNull()
    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByText('Member Alpha Title')).not.toBeInTheDocument()
    expect(screen.queryByText('Member Beta Title')).not.toBeInTheDocument()

    fireEvent.click(toggle)
    expect(await screen.findByText('Member Alpha Title')).toBeInTheDocument()
    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'true')

    fireEvent.click(within(sidebar).getByRole('button', { name: 'Settings' }))
    const reopened = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    fireEvent.click(
      within(within(reopened).getByRole('group', { name: 'Collapse articles & social' }))
        .getByRole('button', { name: 'Never' }),
    )
    fireEvent.click(within(reopened).getByRole('button', { name: 'Done' }))
    await waitFor(() =>
      expect(
        screen.queryByRole('dialog', { name: 'Settings' }),
      ).not.toBeInTheDocument(),
    )

    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('Member Alpha Title')).toBeInTheDocument()
    expect(screen.getByText('Member Beta Title')).toBeInTheDocument()
  })

  it('TestSettingsThemeOverridesAndReturnsToLiveSystemPreference', async () => {
    const media = installThemeMatchMedia(true)
    await renderLoadedApp()

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', {
        name: 'Settings',
      }),
    )
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    const themeGroup = within(dialog).getByRole('group', { name: 'Theme' })

    fireEvent.click(within(themeGroup).getByRole('button', { name: 'Dark' }))
    expectResolvedTheme('dark')
    expect(document.documentElement.dataset.themePreference).toBe('dark')
    expect(
      JSON.parse(window.localStorage.getItem('edition.uxSettings.v1') ?? '{}'),
    ).toMatchObject({ theme: 'dark' })

    fireEvent.click(within(themeGroup).getByRole('button', { name: 'Light' }))
    expectResolvedTheme('light')
    expect(document.documentElement.dataset.themePreference).toBe('light')

    fireEvent.click(
      within(themeGroup).getByRole('button', { name: 'Match device' }),
    )
    expectResolvedTheme('dark')
    expect(document.documentElement.dataset.themePreference).toBe('system')

    act(() => media.setSystemPrefersDark(false))
    expectResolvedTheme('light')
    expect(document.documentElement.dataset.themePreference).toBe('system')
  })

  it('TestStorageEventFromAnotherTabReappliesStoredTheme', async () => {
    installThemeMatchMedia(false)
    await renderLoadedApp()

    expectResolvedTheme('light')
    expect(document.documentElement.dataset.themePreference).toBe('system')

    const stored = JSON.stringify({ theme: 'dark' })
    act(() => {
      window.localStorage.setItem('edition.uxSettings.v1', stored)
      window.dispatchEvent(
        new StorageEvent('storage', {
          key: 'edition.uxSettings.v1',
          newValue: stored,
        }),
      )
    })

    expectResolvedTheme('dark')
    expect(document.documentElement.dataset.themePreference).toBe('dark')
  })

  it('TestResetToDefaultsRestoresSystemThemeWhenOsPrefersDark', async () => {
    installThemeMatchMedia(true)
    await renderLoadedApp()

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', {
        name: 'Settings',
      }),
    )
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    const themeGroup = within(dialog).getByRole('group', { name: 'Theme' })

    fireEvent.click(within(themeGroup).getByRole('button', { name: 'Light' }))
    expectResolvedTheme('light')
    expect(document.documentElement.dataset.themePreference).toBe('light')

    fireEvent.click(
      within(dialog).getByRole('button', { name: 'Reset to defaults' }),
    )

    expectResolvedTheme('dark')
    expect(document.documentElement.dataset.themePreference).toBe('system')
    expect(
      JSON.parse(window.localStorage.getItem('edition.uxSettings.v1') ?? '{}'),
    ).toMatchObject({ theme: 'system' })
  })

  it('TestMobileCollapseSourcesNeverKeepsClusterSourcesExpanded', async () => {
    installMatchMedia(true)
    window.localStorage.setItem(
      'edition.uxSettings.v1',
      JSON.stringify({ collapseSources: 'never' }),
    )
    await renderLoadedApp()

    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(toggle).toHaveTextContent('2 articles')
    expect(screen.getByText('Member Alpha Title')).toBeInTheDocument()
    expect(screen.getByText('Member Beta Title')).toBeInTheDocument()
  })

  it('TestSavedScopeDefaultsToAllChronoShowsSaveBarAndSavesUrl', async () => {
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({ items: [], has_more: false })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as { url: string }
          return jsonResponse(
            {
              article: {
                ...clone(savedArticleFixture),
                id: 12,
                url: body.url,
                title: 'Saved Via Bar',
              },
              created: true,
              deduplicated: false,
            },
            201,
          )
        },
      }),
    )

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByTestId('scope-saved'),
    )

    const saveBar = await screen.findByLabelText('Save a URL')
    expect(saveBar).toBeInTheDocument()

    const headerRow = screen.getByTestId('mobile-header-row')
    expect(
      within(headerRow).getByRole('button', { name: 'Unread' }),
    ).toHaveAttribute('aria-pressed', 'false')
    expect(
      within(headerRow).getByRole('button', { name: 'All' }),
    ).toHaveAttribute('aria-pressed', 'true')
    const desktopFilter = screen.getByRole('group', { name: 'Read filter' })
    expect(
      within(desktopFilter).getByRole('button', { name: 'Unread' }),
    ).toHaveAttribute('aria-pressed', 'false')
    expect(
      within(desktopFilter).getByRole('button', { name: 'All' }),
    ).toHaveAttribute('aria-pressed', 'true')

    await waitFor(() => {
      const savedCall = fetchMock.mock.calls
        .map(([input]) => new URL(String(input), 'http://localhost'))
        .find(
          (url) =>
            url.pathname === '/api/stream' &&
            url.searchParams.get('scope') === 'saved',
        )
      expect(savedCall?.searchParams.get('filter')).toBe('all')
      expect(savedCall?.searchParams.get('sort')).toBe('chrono')
    })

    fireEvent.click(
      within(desktopFilter).getByRole('button', { name: 'Unread' }),
    )
    await waitFor(() => {
      const savedCalls = fetchMock.mock.calls
        .map(([input]) => new URL(String(input), 'http://localhost'))
        .filter(
          (url) =>
            url.pathname === '/api/stream' &&
            url.searchParams.get('scope') === 'saved',
        )
      expect(savedCalls.at(-1)?.searchParams.get('filter')).toBe('unread')
    })
    expect(
      within(desktopFilter).getByRole('button', { name: 'Unread' }),
    ).toHaveAttribute('aria-pressed', 'true')
    expect(
      within(desktopFilter).getByRole('button', { name: 'All' }),
    ).toHaveAttribute('aria-pressed', 'false')

    fireEvent.change(
      within(saveBar).getByLabelText('Save URL'),
      { target: { value: 'https://example.com/later' } },
    )
    fireEvent.click(within(saveBar).getByRole('button', { name: 'Save' }))

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/saved')).toEqual({
        url: 'https://example.com/later',
        saved_via: 'web',
      }),
    )
    expect(await screen.findByText('Saved Via Bar')).toBeInTheDocument()
    expect(within(saveBar).getByRole('status')).toHaveTextContent('Saved')
  })

  it('TestSettingsCaptureTabLoadsAndCreatesApiTokens', async () => {
    const fetchMock = await renderFrontPageApp(
      readerRoutes({
        'GET /api/settings/tokens': () =>
          jsonResponse({ tokens: [clone(tokenFixture)] }),
        'POST /api/settings/tokens': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as { name: string }
          return jsonResponse(
            {
              token: {
                ...clone(tokenFixture),
                id: 6,
                name: body.name,
                token_prefix: 'ed_new',
              },
              plaintext: 'ed_plaintext_once',
            },
            201,
          )
        },
      }),
    )

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', {
        name: 'Settings',
      }),
    )
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    expect(
      within(dialog).getByRole('tab', { name: 'Reading' }),
    ).toBeInTheDocument()
    expect(
      within(dialog).getByRole('tab', { name: 'Prompts' }),
    ).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Capture' }))

    expect(
      await within(dialog).findByText('iPhone Shortcut'),
    ).toBeInTheDocument()
    expect(
      fetchMock.mock.calls.some(
        ([input, init]) =>
          String(input) === '/api/settings/tokens' &&
          (init?.method ?? 'GET').toUpperCase() === 'GET',
      ),
    ).toBe(true)

    fireEvent.change(
      within(dialog).getByRole('textbox', { name: 'Token name' }),
      { target: { value: 'Desktop CLI' } },
    )
    fireEvent.click(
      within(dialog).getByRole('button', { name: 'Create token' }),
    )

    await waitFor(() =>
      expect(postBodies(fetchMock, '/api/settings/tokens')).toEqual([
        { name: 'Desktop CLI' },
      ]),
    )
    expect(
      await within(dialog).findByText(
        'Copy this token now. It will not be shown again.',
      ),
    ).toBeInTheDocument()
    expect(within(dialog).getByTestId('created-token-plaintext')).toHaveTextContent(
      'ed_plaintext_once',
    )
  })

  it('TestQuickSwitcherSavesPastedUrlAndOpensSaved', async () => {
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({
                items: [clone(savedItemFixture)],
                has_more: false,
              })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () =>
          jsonResponse(
            {
              article: clone(savedArticleFixture),
              created: true,
              deduplicated: false,
            },
            201,
          ),
      }),
    )

    fireEvent.keyDown(document, { key: 'g' })
    fireEvent.keyDown(document, { key: 't' })
    const input = await screen.findByRole('searchbox', {
      name: 'Search topics and feeds',
    })
    fireEvent.change(input, {
      target: { value: 'https://example.com/quick' },
    })
    fireEvent.keyDown(input, { key: 'Enter' })

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/saved')).toEqual({
        url: 'https://example.com/quick',
        saved_via: 'web',
      }),
    )
    expect(await screen.findByLabelText('Save a URL')).toBeInTheDocument()
    expect(await screen.findByText('Saved to Read Later')).toBeInTheDocument()
  })

  it('TestQuickSwitcherSaveStartedWithScopeSwitchPrependsSavedArticle', async () => {
    const freshArticle: Article = {
      ...articleEntity(
        42,
        1,
        'example.com',
        'Fresh Quick Story',
        '<p>Fresh quick body</p>',
      ),
      url: 'https://example.com/quick',
      feed_kind: 'manual',
      is_saved: true,
      saved_at: '2026-11-30T11:00:00Z',
      extraction_status: 'ok',
    }
    let resolveSave!: (response: Response) => void
    const saveResponse = new Promise<Response>((resolve) => {
      resolveSave = resolve
    })
    await renderLoadedApp(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({
                items: [clone(savedItemFixture)],
                has_more: false,
              })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () => saveResponse,
      }),
    )

    fireEvent.keyDown(document, { key: 'g' })
    fireEvent.keyDown(document, { key: 't' })
    const input = await screen.findByRole('searchbox', {
      name: 'Search topics and feeds',
    })
    fireEvent.change(input, {
      target: { value: 'https://example.com/quick' },
    })
    fireEvent.keyDown(input, { key: 'Enter' })

    // The Saved stream resolves before the POST does, exactly like a slow
    // bookmark fetch racing App.tsx's selectScope('saved') call.
    expect(await screen.findByText('Saved Later Story')).toBeInTheDocument()
    expect(screen.queryByText('Fresh Quick Story')).not.toBeInTheDocument()

    resolveSave(
      jsonResponse(
        { article: clone(freshArticle), created: true, deduplicated: false },
        201,
      ),
    )
    const list = await screen.findByTestId('stream-list')
    await waitFor(() =>
      expect(within(list).getByText('Fresh Quick Story')).toBeInTheDocument(),
    )
    expect(await screen.findByText('Saved to Read Later')).toBeInTheDocument()
  })

  it('TestLegacyShareTargetUrlParamSavesStripsQueryAndOpensSaved', async () => {
    window.history.replaceState(
      {},
      '',
      '/?share=1&url=https%3A%2F%2Fexample.com%2Fshared&title=Shared+Post',
    )
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({
                items: [clone(savedItemFixture)],
                has_more: false,
              })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () =>
          jsonResponse(
            {
              article: clone(savedArticleFixture),
              created: true,
              deduplicated: false,
            },
            201,
          ),
      }),
    )
    render(<App />)

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/saved')).toEqual({
        url: 'https://example.com/shared',
        title: 'Shared Post',
        saved_via: 'share',
      }),
    )
    expect(await screen.findByLabelText('Save a URL')).toBeInTheDocument()
    expect(await screen.findByText('Saved to Read Later')).toBeInTheDocument()
    expect(window.location.search).toBe('')
  })

  it('TestShareTargetTextParamExtractsUrlAndSaves', async () => {
    window.history.replaceState(
      {},
      '',
      '/#share=1&text=Check+this+out+https://example.com/from-text.',
    )
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({
                items: [clone(savedItemFixture)],
                has_more: false,
              })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () =>
          jsonResponse(
            {
              article: clone(savedArticleFixture),
              created: true,
              deduplicated: false,
            },
            201,
          ),
      }),
    )
    render(<App />)

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/saved')).toEqual({
        url: 'https://example.com/from-text',
        saved_via: 'share',
      }),
    )
    expect(await screen.findByLabelText('Save a URL')).toBeInTheDocument()
    expect(window.location.search).toBe('')
  })

  it('TestShareTargetRetainsPrivateTabStateWhenSaveRejectsSoReloadCanRetry', async () => {
    window.history.replaceState(
      {},
      '',
      '/#share=1&url=https%3A%2F%2Fexample.com%2Fretry&title=Retry+Later',
    )
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({ items: [], has_more: false })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () => jsonResponse({ error: 'save failed' }, 500),
      }),
    )
    render(<App />)

    expect(await screen.findByText('Could not save URL')).toBeInTheDocument()
    expect(postBodies(fetchMock, '/api/saved')).toHaveLength(1)
    expect(window.location.href).toBe(window.location.origin + '/')
    expect(window.history.state.editionShare).toEqual({
      url: 'https://example.com/retry',
      title: 'Retry Later',
    })
  })

  it('preserves unrelated browser history state across share extraction, failure, and clearing', async () => {
    window.history.replaceState(
      { unrelated: 'keep-me' },
      '',
      '/#share=1&url=https%3A%2F%2Fexample.com%2Fstate&title=Keep+State',
    )
    installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({ items: [], has_more: false })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () => jsonResponse({ error: 'save failed' }, 500),
      }),
    )
    const first = render(<App />)
    expect(await screen.findByText('Could not save URL')).toBeInTheDocument()
    expect(window.history.state).toEqual({
      unrelated: 'keep-me',
      editionShare: {
        url: 'https://example.com/state',
        title: 'Keep State',
      },
    })

    first.unmount()
    installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({ items: [], has_more: false })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () =>
          jsonResponse(
            {
              article: clone(savedArticleFixture),
              created: true,
              deduplicated: false,
            },
            201,
          ),
      }),
    )
    render(<App />)
    expect(await screen.findByText('Saved to Read Later')).toBeInTheDocument()
    expect(window.history.state).toEqual({ unrelated: 'keep-me' })
  })

  it('shows an offline share as pending until reconnecting and saving', async () => {
    const online = vi.spyOn(window.navigator, 'onLine', 'get').mockReturnValue(false)
    vi.spyOn(defaultOfflineStore, 'loadAuth').mockResolvedValue({
      auth_enabled: true, authenticated: true,
    })
    window.history.replaceState({}, '', '/#share=1&url=https://example.test/offline')
    const fetchMock = installFetch(readerRoutes({
      'POST /api/saved': () => jsonResponse({
        article: clone(savedArticleFixture), created: true, deduplicated: false,
      }, 201),
    }))
    render(<App />)
    const notice = await screen.findByTestId('offline-status-bar')
    expect(notice).toHaveTextContent('Keep this tab open until your shared link is saved')
    expect(postBodies(fetchMock, '/api/saved')).toEqual([])

    online.mockReturnValue(true)
    fireEvent(window, new Event('online'))
    expect(await screen.findByText('Saved to Read Later')).toBeInTheDocument()
    expect(postBodies(fetchMock, '/api/saved')).toHaveLength(1)
    expect(window.history.state.editionShare).toBeUndefined()
  })

  it('TestShareTargetWithoutUrlWarnsAndDoesNotPost', async () => {
    window.history.replaceState({}, '', '/#share=1&text=No+link+here')
    const fetchMock = installFetch(readerRoutes())
    render(<App />)

    expect(
      await screen.findByText('Could not find a URL in that share'),
    ).toBeInTheDocument()
    expect(window.location.search).toBe('')
    expect(postBodies(fetchMock, '/api/saved')).toEqual([])
  })

  it('TestShareTargetSubmitsOnlyOnceUnderStrictMode', async () => {
    window.history.replaceState(
      {},
      '',
      '/#share=1&url=https%3A%2F%2Fexample.com%2Fonce',
    )
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({ items: [], has_more: false })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () =>
          jsonResponse(
            {
              article: clone(savedArticleFixture),
              created: true,
              deduplicated: false,
            },
            201,
          ),
      }),
    )
    render(
      <StrictMode>
        <App />
      </StrictMode>,
    )

    expect(await screen.findByLabelText('Save a URL')).toBeInTheDocument()
    await flushAsyncWork()
    expect(postBodies(fetchMock, '/api/saved')).toHaveLength(1)
  })

  it('TestShareTargetWaitsForServerAuthVerificationAndSurvivesLogin', async () => {
    vi.spyOn(defaultOfflineStore, 'loadAuth').mockResolvedValue({
      auth_enabled: true,
      authenticated: true,
    })
    window.history.replaceState(
      {},
      '',
      '/#share=1&url=https%3A%2F%2Fexample.com%2Fstale&title=Stale+Session',
    )
    let settleAuth!: (response: Response) => void
    const authResponse = new Promise<Response>((resolve) => {
      settleAuth = resolve
    })
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () => authResponse,
        'POST /api/auth/login': () =>
          jsonResponse({ auth_enabled: true, authenticated: true }),
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'saved'
            ? jsonResponse({ items: [], has_more: false })
            : jsonResponse(clone(streamPageFixture)),
        'POST /api/saved': () =>
          jsonResponse(
            {
              article: clone(savedArticleFixture),
              created: true,
              deduplicated: false,
            },
            201,
          ),
      }),
    )
    render(<App />)

    // The cached authenticated session renders the reader immediately, but
    // the share target must wait for the server to verify the session.
    expect(await screen.findByTestId('front-page')).toBeInTheDocument()
    expect(window.location.href).toBe(window.location.origin + '/')
    expect(window.history.state.editionShare.title).toBe('Stale Session')
    expect(postBodies(fetchMock, '/api/saved')).toEqual([])

    await act(async () => {
      settleAuth(jsonResponse({ auth_enabled: true, authenticated: false }))
      await authResponse
    })
    expect(await screen.findByLabelText('Password')).toBeInTheDocument()
    expect(window.location.href).toBe(window.location.origin + '/')
    expect(window.history.state.editionShare.title).toBe('Stale Session')
    expect(postBodies(fetchMock, '/api/saved')).toEqual([])

    fireEvent.change(screen.getByLabelText('Password'), {
      target: { value: 'secret' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/saved')).toEqual({
        url: 'https://example.com/stale',
        title: 'Stale Session',
        saved_via: 'share',
      }),
    )
    expect(await screen.findByText('Saved to Read Later')).toBeInTheDocument()
    expect(window.history.state.editionShare).toBeUndefined()
    for (const [target] of fetchMock.mock.calls) {
      expect(String(target)).not.toMatch(/Stale|stale|example\.com/i)
    }
  })

  it('TestSetupCreatesAccountAndOpensPasskeyPrompt', async () => {
    passkeySupport.supported = true
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: false,
            setup_required: true,
            passkeys_enabled: true,
            passkey_count: 0,
          }),
        'POST /api/auth/setup': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as {
            username: string
            password: string
          }
          return jsonResponse({
            auth_enabled: true,
            authenticated: true,
            setup_required: false,
            username: body.username,
            auth_method: 'password',
            passkeys_enabled: true,
            passkey_count: 0,
          })
        },
      }),
    )

    render(<App />)

    expect(await screen.findByText('Create your account')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Username'), {
      target: { value: 'jesse' },
    })
    fireEvent.change(screen.getByLabelText('Password'), {
      target: { value: 'correct-horse-battery' },
    })
    fireEvent.change(screen.getByLabelText('Confirm password'), {
      target: { value: 'correct-horse-battery' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Create account' }))

    await waitFor(() =>
      expect(postBody(fetchMock, '/api/auth/setup')).toEqual({
        username: 'jesse',
        password: 'correct-horse-battery',
      }),
    )
    expect(
      await screen.findByRole('dialog', { name: 'Set up a passkey' }),
    ).toBeInTheDocument()
    expect(await screen.findByTestId('front-page')).toBeInTheDocument()
  })

  it('TestPasskeyPromptSuppressesReaderShortcutsUntilDismissed', async () => {
    passkeySupport.supported = true
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: false,
            passkeys_enabled: true,
            passkey_count: 0,
          }),
        'POST /api/auth/login': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            username: 'jesse',
            auth_method: 'password',
            passkeys_enabled: true,
            passkey_count: 0,
          }),
      }),
    )

    render(<App />)

    fireEvent.change(await screen.findByLabelText('Password'), {
      target: { value: 'secret-passphrase' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(
      await screen.findByRole('dialog', { name: 'Set up a passkey' }),
    ).toBeInTheDocument()
    await screen.findByTestId('front-page')
    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByTestId('scope-all'),
    )
    await screen.findByText('Standalone Lead Story')
    await flushAsyncWork()
    expect(focusedKey()).toBe('item-0')

    fireEvent.keyDown(document, { key: 'j' })
    fireEvent.keyDown(document, { key: '?' })
    expect(focusedKey()).toBe('item-0')
    expect(
      screen.queryByRole('dialog', { name: 'Keyboard shortcuts' }),
    ).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Not now' }))
    expect(
      screen.queryByRole('dialog', { name: 'Set up a passkey' }),
    ).toBeNull()
    fireEvent.keyDown(document, { key: '?' })
    expect(
      await screen.findByRole('dialog', { name: 'Keyboard shortcuts' }),
    ).toBeInTheDocument()
  })

  it('TestPasskeyLoginEntersReaderWithoutEnrollmentPrompt', async () => {
    passkeySupport.supported = true
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: false,
            passkeys_enabled: true,
            passkey_count: 1,
          }),
        'POST /api/auth/login': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            username: 'jesse',
            auth_method: 'passkey',
            passkeys_enabled: true,
            passkey_count: 1,
          }),
      }),
    )

    render(<App />)

    fireEvent.change(await screen.findByLabelText('Password'), {
      target: { value: 'unused' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(await screen.findByTestId('front-page')).toBeInTheDocument()
    expect(
      screen.queryByRole('dialog', { name: 'Set up a passkey' }),
    ).toBeNull()
  })

  it('TestPasswordLoginWithEnrolledPasskeysStillPromptsEnrollment', async () => {
    passkeySupport.supported = true
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: false,
            passkeys_enabled: true,
            passkey_count: 2,
          }),
        'POST /api/auth/login': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            username: 'jesse',
            auth_method: 'password',
            passkeys_enabled: true,
            passkey_count: 2,
          }),
      }),
    )

    render(<App />)

    fireEvent.change(await screen.findByLabelText('Password'), {
      target: { value: 'secret-passphrase' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(
      await screen.findByRole('dialog', { name: 'Set up a passkey' }),
    ).toBeInTheDocument()
    expect(screen.getByTestId('front-page')).toBeInTheDocument()
  })

  it('TestPasswordLoginWithoutPasskeySupportSkipsEnrollmentPrompt', async () => {
    passkeySupport.supported = false
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: false,
            passkeys_enabled: true,
            passkey_count: 2,
          }),
        'POST /api/auth/login': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            username: 'jesse',
            auth_method: 'password',
            passkeys_enabled: true,
            passkey_count: 2,
          }),
      }),
    )

    render(<App />)

    fireEvent.change(await screen.findByLabelText('Password'), {
      target: { value: 'secret-passphrase' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(await screen.findByTestId('front-page')).toBeInTheDocument()
    expect(
      screen.queryByRole('dialog', { name: 'Set up a passkey' }),
    ).toBeNull()
  })

  it('TestLoginRateLimitShowsServerMessageNotIncorrectPassword', async () => {
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/login': () =>
          jsonResponse(
            { error: 'Too many sign-in attempts. Try again in 60 seconds.' },
            429,
          ),
      }),
    )

    render(<App />)

    fireEvent.change(await screen.findByLabelText('Password'), {
      target: { value: 'wrong-password' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Too many sign-in attempts. Try again in 60 seconds.',
    )
    expect(screen.queryByText('Incorrect password.')).toBeNull()
  })

  it('TestDeviceRouteSurvivesLoginAndReturnsToTheReader', async () => {
    window.history.replaceState({}, '', '/device?code=ABCD-EFGH')
    const fetchMock = installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/login': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            username: 'jesse',
            auth_method: 'password',
          }),
        'GET /api/auth/device/lookup': ({ url }) => {
          expect(url.searchParams.get('code')).toBe('ABCD-EFGH')
          return jsonResponse({
            user_code: 'ABCD-EFGH',
            client_name: 'edition-cli (macbook)',
            status: 'pending',
            expires_at: '2026-12-01T22:00:00Z',
          })
        },
      }),
    )

    render(<App />)

    expect(await screen.findByLabelText('Password')).toBeInTheDocument()
    expect(window.location.pathname).toBe('/device')
    expect(window.location.search).toBe('?code=ABCD-EFGH')

    fireEvent.change(screen.getByLabelText('Password'), {
      target: { value: 'secret-passphrase' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(await screen.findByText('edition-cli (macbook)')).toBeInTheDocument()
    expect(window.location.pathname).toBe('/device')
    expect(window.location.search).toBe('?code=ABCD-EFGH')
    expect(
      fetchMock.mock.calls.some(([input]) =>
        String(input).startsWith('/api/auth/device/lookup'),
      ),
    ).toBe(true)

    fireEvent.click(screen.getByRole('button', { name: 'Back to Edition' }))

    expect(window.location.pathname).toBe('/')
    expect(window.location.search).toBe('')
    expect(await screen.findByTestId('front-page')).toBeInTheDocument()
  })

  it('TestDeviceRouteDefersPasskeyPromptUntilBackToReader', async () => {
    passkeySupport.supported = true
    window.history.replaceState({}, '', '/device?code=ABCD-EFGH')
    installFetch(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
        'POST /api/auth/login': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            username: 'jesse',
            auth_method: 'password',
            passkeys_enabled: true,
            passkey_count: 1,
          }),
        'GET /api/auth/device/lookup': () =>
          jsonResponse({
            user_code: 'ABCD-EFGH',
            client_name: 'edition-cli (macbook)',
            status: 'pending',
            expires_at: '2026-12-01T22:00:00Z',
          }),
      }),
    )

    render(<App />)

    fireEvent.change(await screen.findByLabelText('Password'), {
      target: { value: 'secret-passphrase' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(await screen.findByText('edition-cli (macbook)')).toBeInTheDocument()
    expect(
      screen.queryByRole('dialog', { name: 'Set up a passkey' }),
    ).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Back to Edition' }))

    expect(await screen.findByTestId('front-page')).toBeInTheDocument()
    expect(
      await screen.findByRole('dialog', { name: 'Set up a passkey' }),
    ).toBeInTheDocument()
  })

  it('TestSettingsAccountTabWiresSignOutPasskeysAndPasswordChange', async () => {
    const fetchMock = await renderFrontPageApp(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            username: 'jesse',
            auth_method: 'password',
            passkeys_enabled: true,
            passkey_count: 0,
          }),
        'GET /api/settings/passkeys': () => jsonResponse({ passkeys: [] }),
        'POST /api/auth/password': () => jsonResponse({ status: 'ok' }),
        'POST /api/auth/logout': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
      }),
    )

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', {
        name: 'Settings',
      }),
    )
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Account' }))

    expect(
      await within(dialog).findByText('No passkeys registered yet.'),
    ).toBeInTheDocument()
    expect(
      fetchMock.mock.calls.some(
        ([input, init]) =>
          String(input) === '/api/settings/passkeys' &&
          (init?.method ?? 'GET').toUpperCase() === 'GET',
      ),
    ).toBe(true)

    fireEvent.change(within(dialog).getByLabelText('Current password'), {
      target: { value: 'old-password' },
    })
    fireEvent.change(within(dialog).getByLabelText('New password'), {
      target: { value: 'new-password' },
    })
    fireEvent.change(within(dialog).getByLabelText('Confirm new password'), {
      target: { value: 'new-password' },
    })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Update password' }))
    await waitFor(() =>
      expect(postBody(fetchMock, '/api/auth/password')).toEqual({
        current_password: 'old-password',
        new_password: 'new-password',
      }),
    )

    fireEvent.click(within(dialog).getByRole('button', { name: 'Sign out' }))
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(
          ([input, init]) =>
            String(input) === '/api/auth/logout' &&
            (init?.method ?? 'GET').toUpperCase() === 'POST',
        ),
      ).toBe(true),
    )
    expect(await screen.findByLabelText('Password')).toBeInTheDocument()
  })

  it('TestSettingsSignOutWipesOfflineDataAndReturnsToLogin', async () => {
    const clearAll = vi.spyOn(defaultOfflineStore, 'clearAll')
    const fetchMock = await renderFrontPageApp(
      readerRoutes({
        'GET /api/auth/status': () =>
          jsonResponse({
            auth_enabled: true,
            authenticated: true,
            username: 'jesse',
            auth_method: 'password',
            passkeys_enabled: true,
            passkey_count: 0,
          }),
        'GET /api/settings/passkeys': () => jsonResponse({ passkeys: [] }),
        'POST /api/auth/logout': () =>
          jsonResponse({ auth_enabled: true, authenticated: false }),
      }),
    )

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', {
        name: 'Settings',
      }),
    )
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Account' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Sign out' }))

    await waitFor(() => expect(clearAll).toHaveBeenCalled())
    expect(await screen.findByLabelText('Password')).toBeInTheDocument()
    expect(screen.queryByTestId('front-page')).toBeNull()
    expect(
      fetchMock.mock.calls.some(
        ([input, init]) =>
          String(input) === '/api/auth/logout' &&
          (init?.method ?? 'GET').toUpperCase() === 'POST',
      ),
    ).toBe(true)
  })

  it('TestSettingsHidesAccountTabWhenAuthIsDisabled', async () => {
    await renderFrontPageApp()

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', {
        name: 'Settings',
      }),
    )
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })

    expect(
      within(dialog).getByRole('tab', { name: 'Reading' }),
    ).toBeInTheDocument()
    expect(within(dialog).queryByRole('tab', { name: 'Account' })).toBeNull()
  })

  it('TestSettingsReleasesTabShowsTheBundledChangelog', async () => {
    await renderFrontPageApp()

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', {
        name: 'Settings',
      }),
    )
    const dialog = await screen.findByRole('dialog', {
      name: 'Settings',
    })
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Releases' }))

    expect(
      within(dialog).getByRole('heading', { name: 'Release notes' }),
    ).toBeInTheDocument()
    expect(within(dialog).getByText('2026-12-05')).toBeInTheDocument()
    expect(
      within(dialog).getByText(
        'Release notes, Dark mode, and Passkey sign-in',
      ),
    ).toBeInTheDocument()
  })

  it('TestSocialLinksScopeNavigationTitleAndStreamQuery', async () => {
    const socialItem: StreamItem = {
      ...clone(standaloneItem),
      id: 77,
      headline: 'Bluesky Shared Story',
      feed_kind: 'social',
      articles: [],
    }
    const fetchMock = await renderFrontPageApp(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse({
            ...clone(sidebarFixture),
            social_connected: true,
            social_unread: 4,
          }),
        'GET /api/stream': ({ url }) =>
          url.searchParams.get('scope') === 'social'
            ? jsonResponse({ items: [socialItem], has_more: false })
            : jsonResponse(clone(streamPageFixture)),
      }),
    )

    const socialNav = within(screen.getByTestId('sidebar')).getByTestId('scope-social')
    expect(socialNav).toHaveTextContent('Social Links')
    expect(socialNav).toHaveTextContent('4')

    fireEvent.click(socialNav)
    expect(await screen.findByText('Bluesky Shared Story')).toBeInTheDocument()
    expect(
      screen.getAllByRole('heading', { name: 'Social Links' }).length,
    ).toBeGreaterThan(0)

    const socialStreamCall = fetchMock.mock.calls.find(([input]) => {
      const url = new URL(String(input), 'http://localhost')
      return url.pathname === '/api/stream' && url.searchParams.get('scope') === 'social'
    })
    expect(socialStreamCall).toBeDefined()

    expect(screen.getByTestId('mobile-back-to-edition')).toBeInTheDocument()
    expect(
      within(screen.getByTestId('mobile-header-row')).getByRole('group', {
        name: 'Mobile read filter',
      }),
    ).toBeInTheDocument()

    fireEvent.click(screen.getByTestId('mobile-stream-options'))
    expect(
      within(screen.getByTestId('mobile-stream-options-popover')).getByRole('button', {
        name: /Mark all social links as read \(4\)/,
      }),
    ).toBeInTheDocument()
  })

  it('TestManageFeedsSocialTabConnectUpdateSyncUnmuteAndDisconnect', async () => {
    let connected = false
    const sourceFixture: SocialSource = {
      id: 9,
      platform: 'bluesky',
      account_id: 'did:plc:jesse',
      handle: 'jesse.bsky.social',
      auth_mode: 'app_password',
      config: {
        voice_scope: 'follows_and_network',
        include_reposts: true,
        include_replies: false,
        show_inline_desktop: true,
      },
      follows_count: 88,
      error_count: 0,
      enabled: true,
      created_at: '2026-12-06T12:00:00Z',
      updated_at: '2026-12-07T01:00:00Z',
    }
    let mutedAccounts: SocialAccount[] = [
      {
        id: 42,
        platform: 'bluesky',
        remote_id: 'did:plc:muted42',
        handle: 'muted.bsky.social',
        is_followed: true,
        muted: true,
      },
    ]
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse({
            ...clone(sidebarFixture),
            social_connected: connected,
            social_unread: connected ? 2 : 0,
          }),
        'GET /api/social/sources': () =>
          jsonResponse({
            sources: connected ? [clone(sourceFixture)] : [],
            muted_accounts: clone(mutedAccounts),
          }),
        'POST /api/social/sources/bluesky': () => {
          connected = true
          return jsonResponse({ source: clone(sourceFixture) }, 201)
        },
        'PATCH /api/social/sources/9': ({ init }) => {
          const body = JSON.parse(String(init?.body)) as { config?: Partial<SocialSource['config']> }
          return jsonResponse({
            source: {
              ...clone(sourceFixture),
              config: { ...sourceFixture.config, ...body.config },
            },
          })
        },
        'POST /api/social/sources/9/sync': () => jsonResponse({ status: 'ok' }),
        'POST /api/social/accounts/42/mute': () => {
          mutedAccounts = []
          return jsonResponse({
            account: {
              id: 42,
              platform: 'bluesky',
              remote_id: 'did:plc:muted42',
              handle: 'muted.bsky.social',
              is_followed: true,
              muted: false,
            },
          })
        },
        'DELETE /api/social/sources/9': () => {
          connected = false
          return jsonResponse({ status: 'disconnected' })
        },
      }),
    )

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', { name: 'Settings' }),
    )
    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Social' }))

    fireEvent.change(await within(dialog).findByLabelText('Bluesky handle'), {
      target: { value: 'jesse.bsky.social' },
    })
    fireEvent.change(within(dialog).getByLabelText('App Password'), {
      target: { value: 'abcd-efgh-ijkl-mnop' },
    })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Connect Bluesky' }))

    expect(await within(dialog).findByText('@jesse.bsky.social')).toBeInTheDocument()
    await waitFor(() =>
      expect(within(screen.getByTestId('sidebar')).getByTestId('scope-social')).toBeInTheDocument(),
    )

    const card = within(dialog).getByTestId('social-source-9')
    fireEvent.change(within(card).getByLabelText('Social scope'), {
      target: { value: 'follows_only' },
    })
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(
          ([input, init]) =>
            String(input) === '/api/social/sources/9' &&
            (init?.method ?? 'GET').toUpperCase() === 'PATCH',
        ),
      ).toBe(true),
    )

    fireEvent.click(within(card).getByRole('button', { name: 'Sync now' }))
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(
          ([input, init]) =>
            String(input) === '/api/social/sources/9/sync' &&
            (init?.method ?? 'GET').toUpperCase() === 'POST',
        ),
      ).toBe(true),
    )

    fireEvent.click(within(dialog).getByRole('button', { name: /Unmute @muted\.bsky\.social/i }))
    await waitFor(() =>
      expect(within(dialog).queryByText('@muted.bsky.social')).not.toBeInTheDocument(),
    )

    fireEvent.click(within(card).getByRole('button', { name: 'Disconnect' }))
    fireEvent.click(within(card).getByRole('button', { name: 'Confirm disconnect' }))
    await waitFor(() =>
      expect(within(dialog).queryByTestId('social-source-9')).not.toBeInTheDocument(),
    )
  })

  it('TestManageFeedsSocialTabConnectsJSONFeedAndRefreshes', async () => {
    let connected = false
    const jsonFeedSource: SocialSource = {
      id: 15,
      platform: 'jsonfeed',
      account_id: 'sha256:linkedin15',
      handle: 'LinkedIn Following',
      service_url: 'https://feedback.example/feeds/***/linkedin/following.json',
      auth_mode: 'feed_url',
      config: {
        voice_scope: 'follows_and_network',
        include_reposts: true,
        include_replies: false,
        show_inline_desktop: true,
      },
      follows_count: 0,
      error_count: 0,
      enabled: true,
      created_at: '2026-12-09T05:00:00Z',
      updated_at: '2026-12-09T05:00:00Z',
    }
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse({
            ...clone(sidebarFixture),
            social_connected: connected,
            social_unread: connected ? 3 : 0,
          }),
        'GET /api/social/sources': () =>
          jsonResponse({
            sources: connected ? [clone(jsonFeedSource)] : [],
            muted_accounts: [],
          }),
        'POST /api/social/sources/jsonfeed': () => {
          connected = true
          return jsonResponse({ source: clone(jsonFeedSource) }, 201)
        },
      }),
    )

    fireEvent.click(within(screen.getByTestId('sidebar')).getByRole('button', { name: 'Settings' }))
    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    fireEvent.click(within(dialog).getByRole('tab', { name: 'Social' }))

    const section = await within(dialog).findByRole('region', { name: 'Connect JSON Feed' })
    fireEvent.click(within(section).getByText('Connect another JSON Feed 1.1 URL'))
    fireEvent.change(within(section).getByLabelText('JSON Feed URL'), {
      target: { value: 'https://feedback.example/feeds/secret99/linkedin/following.json' },
    })
    fireEvent.change(within(section).getByLabelText('Feed label'), {
      target: { value: 'LinkedIn Following' },
    })
    fireEvent.click(within(section).getByRole('button', { name: 'Connect JSON Feed' }))

    expect(await within(dialog).findByText('LinkedIn Following')).toBeInTheDocument()
    expect(within(dialog).getByText('JSON Feed connected. Syncing posts...')).toBeInTheDocument()
    expect(within(dialog).getByText('https://feedback.example/feeds/***/linkedin/following.json')).toBeInTheDocument()
    expect(postBody(fetchMock, '/api/social/sources/jsonfeed')).toEqual({
      feed_url: 'https://feedback.example/feeds/secret99/linkedin/following.json',
      label: 'LinkedIn Following',
      treat_as_followed: true,
      include_reposts: true,
      include_replies: false,
    })
    await waitFor(() =>
      expect(within(screen.getByTestId('sidebar')).getByTestId('scope-social')).toBeInTheDocument(),
    )
  })

  it('TestStreamListReceivesVoicesCollapseSettingAndVoiceCallbacks', async () => {
    installMatchMedia(false)
    const voicesSummary: StoryVoicesSummary = {
      total_voices: 1,
      followed_count: 1,
      inline_voices: [],
      also_voices: [],
    }
    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/stories/cluster/100/voices': () => jsonResponse(voicesSummary),
        'POST /api/social/accounts/42/mute': () =>
          jsonResponse({
            account: {
              id: 42,
              platform: 'bluesky',
              remote_id: 'did:plc:muted42',
              handle: 'muted.bsky.social',
              is_followed: true,
              muted: true,
            },
          }),
      }),
    )

    expect(streamListSpy.lastProps?.defaultSourcesCollapsed).toBe(false)
    expect('defaultVoicesCollapsed' in (streamListSpy.lastProps ?? {})).toBe(false)
    const onLoadAllVoices = streamListSpy.lastProps?.onLoadAllVoices as
      | ((kind: 'cluster' | 'article', id: number, refresh?: boolean) => Promise<StoryVoicesSummary>)
      | undefined
    const onMuteSocialAccount = streamListSpy.lastProps?.onMuteSocialAccount as
      | ((accountId: number) => Promise<void> | void)
      | undefined
    const onUnmuteSocialAccount = streamListSpy.lastProps?.onUnmuteSocialAccount as
      | ((accountId: number) => Promise<void> | void)
      | undefined
    expect(typeof onLoadAllVoices).toBe('function')
    expect(typeof onMuteSocialAccount).toBe('function')
    expect(typeof onUnmuteSocialAccount).toBe('function')

    await act(async () => {
      await onLoadAllVoices?.('cluster', 100, true)
      await onMuteSocialAccount?.(42)
      await onUnmuteSocialAccount?.(42)
    })
    expect(
      fetchMock.mock.calls.some(([input]) => String(input) === '/api/stories/cluster/100/voices?refresh=1'),
    ).toBe(true)
    expect(postBodies(fetchMock, '/api/social/accounts/42/mute')).toEqual([{ muted: true }, { muted: false }])

    fireEvent.click(
      within(screen.getByTestId('sidebar')).getByRole('button', { name: 'Settings' }),
    )
    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    const voicesGroup = within(dialog).getByRole('group', { name: 'Collapse articles & social' })
    fireEvent.click(within(voicesGroup).getByRole('button', { name: 'Always' }))
    expect(streamListSpy.lastProps?.defaultSourcesCollapsed).toBe(true)
    expect('defaultVoicesCollapsed' in (streamListSpy.lastProps ?? {})).toBe(false)
  })

  it('TestSidebarAddFeedButtonOpensSettingsToFeedsWithAddPanelOpen', async () => {
    await renderLoadedApp()

    const sidebar = screen.getByTestId('sidebar')
    expect(within(sidebar).queryByRole('button', { name: 'Manage feeds' })).not.toBeInTheDocument()
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Add feed' }))

    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    expect(within(dialog).getByRole('tab', { name: 'Feeds' })).toHaveAttribute('aria-selected', 'true')
    expect(within(dialog).getByLabelText('Feed or site URL')).toBeInTheDocument()
  })

  it('TestSocialLinkFeedHeaderShowsSocialSettingsAndConnectsFeedback', async () => {
    let feedbackConnected = false
    const feedbackSource: SocialSource = {
      id: 30,
      platform: 'feedback',
      account_id: 'https://feedback.example:8444',
      handle: 'Feedback (feedback.example)',
      service_url: 'https://feedback.example:8444',
      auth_mode: 'token',
      config: {
        voice_scope: 'follows_and_network',
        include_reposts: true,
        include_replies: false,
        show_inline_desktop: true,
        discovered_sources: [
          {
            platform: 'x',
            kind: 'following',
            title: 'X Following',
            slug: 'following',
            stored_item_count: 10,
          },
        ],
      },
      follows_count: 0,
      error_count: 0,
      enabled: true,
      created_at: '2026-12-09T09:00:00Z',
      updated_at: '2026-12-09T09:00:00Z',
    }
    const xFeed = {
      id: 50,
      kind: 'social',
      title: 'X Links',
      url: 'edition://social-links/x',
      category_id: 9,
      category_name: 'Social Links',
      unread_count: 3,
      error_count: 0,
      paused: false,
    }

    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse({
            ...clone(sidebarFixture),
            social_connected: true,
            social_unread: 3,
            categories: [...sidebarFixture.categories, { id: 9, name: 'Social Links' }],
            feeds: [...clone(sidebarFixture.feeds), xFeed],
          }),
        'GET /api/social/sources': () =>
          jsonResponse({
            sources: feedbackConnected ? [clone(feedbackSource)] : [],
            muted_accounts: [],
          }),
        'POST /api/social/sources/feedback': () => {
          feedbackConnected = true
          return jsonResponse({ source: clone(feedbackSource) }, 201)
        },
      }),
    )

    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Feeds' }))
    fireEvent.click(within(sidebar).getByTestId('feed-row-50'))

    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'X Links' }).length).toBeGreaterThan(0),
    )

    // Viewing a kind === 'social' feed hides RSS Edit/Unsubscribe and offers Social settings.
    expect(screen.queryByRole('button', { name: 'Edit feed' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Unsubscribe/i })).not.toBeInTheDocument()

    // Mobile stream options popover also offers Social settings instead of Edit feed.
    fireEvent.click(screen.getByTestId('mobile-stream-options'))
    const popover = screen.getByTestId('mobile-stream-options-popover')
    expect(within(popover).queryByRole('button', { name: 'Edit feed' })).not.toBeInTheDocument()
    fireEvent.click(within(popover).getByRole('button', { name: 'Social settings' }))

    const mobileOpenedDialog = await screen.findByRole('dialog', { name: 'Settings' })
    expect(within(mobileOpenedDialog).getByRole('tab', { name: 'Social' })).toHaveAttribute('aria-selected', 'true')
    fireEvent.click(within(mobileOpenedDialog).getByRole('button', { name: 'Close settings' }))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Settings' })).not.toBeInTheDocument())

    const socialSettingsButton = screen.getByRole('button', { name: 'Social settings' })
    fireEvent.click(socialSettingsButton)

    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    expect(within(dialog).getByRole('tab', { name: 'Social' })).toHaveAttribute('aria-selected', 'true')

    // Reader hotkeys stay inert while Settings is open on Social.
    fetchMock.mockClear()
    fireEvent.keyDown(document, { key: 'm' })
    fireEvent.keyDown(document, { key: '?' })
    expect(screen.queryByRole('dialog', { name: /shortcuts/i })).not.toBeInTheDocument()
    expect(readMutationCalls(fetchMock)).toHaveLength(0)

    const section = await within(dialog).findByRole('region', { name: 'Connect Feedback' })
    fireEvent.change(within(section).getByLabelText('Feedback URL'), {
      target: { value: 'https://feedback.example:8444/feeds/secret99/all.opml' },
    })
    fireEvent.click(within(section).getByRole('button', { name: 'Connect Feedback' }))

    expect(await within(dialog).findByText('Feedback (feedback.example)')).toBeInTheDocument()
    expect(postBody(fetchMock, '/api/social/sources/feedback')).toEqual({
      url: 'https://feedback.example:8444/feeds/secret99/all.opml',
      include_reposts: true,
      include_replies: false,
    })
  })

  it('TestDisconnectingSocialSourceWhileViewingSocialLinkFeedResetsScopeToAllUnread', async () => {
    let feedbackConnected = true
    const feedbackSource: SocialSource = {
      id: 30,
      platform: 'feedback',
      account_id: 'https://feedback.example:8444',
      handle: 'Feedback (feedback.example)',
      service_url: 'https://feedback.example:8444',
      auth_mode: 'token',
      config: {
        voice_scope: 'follows_and_network',
        include_reposts: true,
        include_replies: false,
        show_inline_desktop: true,
        discovered_sources: [
          {
            platform: 'x',
            kind: 'following',
            title: 'X Following',
            slug: 'following',
            stored_item_count: 10,
          },
        ],
      },
      follows_count: 0,
      error_count: 0,
      enabled: true,
      created_at: '2026-12-09T09:00:00Z',
      updated_at: '2026-12-09T09:00:00Z',
    }
    const xFeed = {
      id: 50,
      kind: 'social',
      title: 'X Links',
      url: 'edition://social-links/x',
      category_id: 9,
      category_name: 'Social Links',
      unread_count: 3,
      error_count: 0,
      paused: false,
    }

    const fetchMock = await renderLoadedApp(
      readerRoutes({
        'GET /api/sidebar': () =>
          jsonResponse({
            ...clone(sidebarFixture),
            social_connected: feedbackConnected,
            social_unread: feedbackConnected ? 3 : 0,
            categories: feedbackConnected
              ? [...sidebarFixture.categories, { id: 9, name: 'Social Links' }]
              : clone(sidebarFixture.categories),
            feeds: feedbackConnected
              ? [...clone(sidebarFixture.feeds), xFeed]
              : clone(sidebarFixture.feeds),
          }),
        'GET /api/social/sources': () =>
          jsonResponse({
            sources: feedbackConnected ? [clone(feedbackSource)] : [],
            muted_accounts: [],
          }),
        'DELETE /api/social/sources/30': () => {
          feedbackConnected = false
          return jsonResponse({ status: 'disconnected' })
        },
      }),
    )

    const sidebar = screen.getByTestId('sidebar')
    fireEvent.click(within(sidebar).getByRole('button', { name: 'Feeds' }))
    fireEvent.click(within(sidebar).getByTestId('feed-row-50'))

    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'X Links' }).length).toBeGreaterThan(0),
    )

    fireEvent.click(screen.getByRole('button', { name: 'Social settings' }))
    const dialog = await screen.findByRole('dialog', { name: 'Settings' })
    const card = await within(dialog).findByTestId('social-source-30')
    fetchMock.mockClear()

    fireEvent.click(within(card).getByRole('button', { name: 'Disconnect' }))
    fireEvent.click(within(card).getByRole('button', { name: 'Confirm disconnect' }))

    await waitFor(() =>
      expect(within(dialog).queryByTestId('social-source-30')).not.toBeInTheDocument(),
    )
    await waitFor(() =>
      expect(screen.getAllByRole('heading', { name: 'All Unread' }).length).toBeGreaterThan(0),
    )
    expect(screen.queryByRole('heading', { name: 'X Links' })).not.toBeInTheDocument()
    expect(
      fetchMock.mock.calls.some(([input]) => {
        const url = new URL(String(input), 'http://localhost')
        return url.pathname === '/api/stream' && url.searchParams.get('scope') === 'all'
      }),
    ).toBe(true)
  })
})
