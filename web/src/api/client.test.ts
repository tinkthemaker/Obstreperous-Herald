import { afterEach, describe, expect, it, vi } from 'vitest'
import { apiClient, ApiError } from './client'
import type {
  APIToken,
  Article,
  PromptSetting,
  SidebarFeed,
  StreamItem,
} from './types'

function jsonResponse(body: unknown, status = 200): Response {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  } as unknown as Response
}

function installFetch(
  handler: (url: URL, init?: RequestInit) => Response | Promise<Response>,
) {
  const mock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const raw =
      typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    const url = new URL(raw, 'http://localhost')
    return Promise.resolve(handler(url, init))
  })
  vi.stubGlobal('fetch', mock)
  return mock
}

const feed: SidebarFeed = {
  id: 1,
  kind: 'rss',
  title: 'Feed One',
  url: 'https://example.com/feed',
  unread_count: 0,
  error_count: 0,
  paused: false,
}

const promptSetting: PromptSetting = {
  key: 'story_overview',
  title: 'Story cluster overview',
  description: 'Guides the overview for multi-source story clusters.',
  output_contract: 'Return JSON with "headline" and "overview_md".',
  default_prompt: 'Summarize the cluster.',
  prompt: 'Summarize the cluster.',
  is_custom: false,
}

const streamItem: StreamItem = {
  kind: 'cluster',
  id: 100,
  headline: 'Cluster',
  published_at: '2026-11-27T10:00:00Z',
  is_read: false,
  is_saved: false,
  is_dimmed: false,
  affinity_score: 0,
  rank_score: 0,
  feedback_value: 0,
  distinct_feed_count: 1,
  article_count: 0,
  topics: [],
  articles: [],
}

const savedArticle: Article = {
  id: 42,
  feed_id: 9,
  feed_title: 'Saved URLs',
  feed_kind: 'manual',
  guid: 'guid-42',
  url: 'https://example.com/saved',
  title: 'Saved story',
  published_at: '2026-11-28T09:00:00Z',
  fetched_at: '2026-11-28T09:05:00Z',
  is_read: false,
  is_saved: true,
  saved_at: '2026-11-28T10:00:00Z',
  note: 'Read later',
  is_dimmed: false,
  affinity_score: 0,
  feedback_value: 0,
  topics: [],
}

const apiToken: APIToken = {
  id: 7,
  name: 'iPhone Shortcut',
  token_prefix: 'ed_1234567',
  created_at: '2026-11-28T10:00:00Z',
  last_used_at: null,
}

describe('apiClient', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('throws ApiError with the server message or an HTTP status fallback', async () => {
    installFetch(() => jsonResponse({ error: 'bad password' }, 401))
    const error: unknown = await apiClient.getAuthStatus().catch((reason: unknown) => reason)
    expect(error).toBeInstanceOf(ApiError)
    expect(error).toMatchObject({ status: 401, message: 'bad password' })

    installFetch(() => jsonResponse({}, 500))
    await expect(apiClient.getAuthStatus()).rejects.toMatchObject({
      status: 500,
      message: 'HTTP 500',
    })
  })

  it('returns undefined for a 204 response', async () => {
    installFetch(
      () =>
        ({
          ok: true,
          status: 204,
          json: async () => {
            throw new Error('204 has no body')
          },
        }) as unknown as Response,
    )

    await expect(apiClient.deleteFeed(3)).resolves.toBeUndefined()
  })

  it('sends JSON bodies with same-origin credentials on mutation routes', async () => {
    const fetchMock = installFetch(() => jsonResponse({}))

    await apiClient.login('hunter2')
    await apiClient.setArticleRead(5, true)
    await apiClient.setClusterRead(6, false)
    await apiClient.setArticlesRead([1, 2], false)
    await apiClient.setArticleSaved(9, true)
    await apiClient.setFeedback('topic', 3, -1)
    await apiClient.markAllRead({
      scope: 'all',
      id: null,
      before_timestamp: '2026-11-28T00:00:00.000Z',
    })

    const calls = fetchMock.mock.calls
    expect(calls.map(([input]) => String(input))).toEqual([
      '/api/auth/login',
      '/api/articles/5/read',
      '/api/clusters/6/read',
      '/api/articles/read-bulk',
      '/api/articles/9/save',
      '/api/feedback',
      '/api/stream/mark-all-read',
    ])
    for (const [, init] of calls) {
      expect(init?.credentials).toBe('same-origin')
      expect(new Headers(init?.headers).get('content-type')).toBe('application/json')
    }
    expect(JSON.parse(String(calls[0][1]?.body))).toEqual({ password: 'hunter2' })
    expect(JSON.parse(String(calls[1][1]?.body))).toEqual({ is_read: true })
    expect(JSON.parse(String(calls[2][1]?.body))).toEqual({ is_read: false })
    expect(JSON.parse(String(calls[3][1]?.body))).toEqual({
      article_ids: [1, 2],
      is_read: false,
    })
    expect(JSON.parse(String(calls[5][1]?.body))).toEqual({
      target_type: 'topic',
      target_id: 3,
      value: -1,
    })
  })

  it('normalizes sidebar and stream arrays and omits a null scope id', async () => {
    const fetchMock = installFetch((url) => {
      if (url.pathname === '/api/sidebar') {
        return jsonResponse({
          all_unread: 4,
          saved_count: 1,
          topics: null,
          categories: undefined,
        })
      }
      return jsonResponse({
        items: [{ ...streamItem, articles: null, topics: null }],
        next_cursor: null,
        has_more: null,
      })
    })

    await expect(apiClient.getSidebar()).resolves.toEqual({
      all_unread: 4,
      saved_count: 1,
      topics: [],
      feeds: [],
      categories: [],
    })

    const page = await apiClient.getStream({
      scope: 'all',
      id: null,
      sort: 'ranked',
      filter: 'unread',
      limit: 20,
    })
    expect(page.items).toHaveLength(1)
    expect(page.items[0].articles).toEqual([])
    expect(page.items[0].topics).toEqual([])
    expect(page.next_cursor).toBeUndefined()
    expect(page.has_more).toBe(false)

    const streamCall = fetchMock.mock.calls.find(([input]) =>
      String(input).startsWith('/api/stream'),
    )
    const streamUrl = new URL(String(streamCall![0]), 'http://localhost')
    expect(streamUrl.searchParams.get('scope')).toBe('all')
    expect(streamUrl.searchParams.has('id')).toBe(false)
    expect(streamUrl.searchParams.get('limit')).toBe('20')
  })

  it('tolerates bare arrays and envelope objects on feed routes', async () => {
    installFetch((url) => {
      if (url.pathname === '/api/feeds') {
        return jsonResponse([feed])
      }
      if (url.pathname === '/api/feeds/discover') {
        return jsonResponse({ feeds: [{ url: 'https://example.com/rss', title: 'RSS', type: 'rss' }] })
      }
      return jsonResponse({ feed })
    })

    await expect(apiClient.getFeeds()).resolves.toEqual({ feeds: [feed], categories: [] })
    await expect(apiClient.discoverFeeds('https://example.com')).resolves.toEqual([
      { url: 'https://example.com/rss', title: 'RSS', type: 'rss' },
    ])
    await expect(
      apiClient.createFeed({ url: 'https://example.com/feed' }),
    ).resolves.toEqual(feed)
    await expect(apiClient.updateFeed(1, { paused: true })).resolves.toEqual(feed)

    installFetch(() => jsonResponse({ feeds: [feed], categories: [{ id: 2, name: 'Tech' }] }))
    await expect(apiClient.getFeeds()).resolves.toEqual({
      feeds: [feed],
      categories: [{ id: 2, name: 'Tech' }],
    })
  })

  it('uploads OPML as multipart form data without a manual content type', async () => {
    const fetchMock = installFetch(() => jsonResponse({ imported: 2 }))
    const file = new File(['<opml/>'], 'feeds.opml', { type: 'text/xml' })

    await expect(apiClient.importOPML(file)).resolves.toEqual({ imported: 2 })

    const [input, init] = fetchMock.mock.calls[0]
    expect(String(input)).toBe('/api/feeds/opml')
    expect(init?.method).toBe('POST')
    expect(init?.headers).toBeUndefined()
    expect(init?.body).toBeInstanceOf(FormData)
    expect((init?.body as FormData).get('file')).toBe(file)
  })

  it('loads a comparison and tolerates null lists', async () => {
    installFetch((url) => {
      expect(url.pathname).toBe('/api/clusters/7/comparison')
      return jsonResponse({
        cluster_id: 7,
        status: 'none',
        groups: [{ article_id: 1, reprint_ids: null, text: 'full' }],
      })
    })
    expect(await apiClient.getClusterComparison(7)).toEqual({
      cluster_id: 7,
      status: 'none',
      independent_source_count: null,
      groups: [
        { article_id: 1, reprint_ids: [], link_post_ids: [], same_feed_ids: [], text: 'full' },
      ],
    })
  })

  it('generates a comparison with POST', async () => {
    installFetch((url, init) => {
      expect(url.pathname).toBe('/api/clusters/7/comparison')
      expect(init?.method).toBe('POST')
      return jsonResponse({ cluster_id: 7, status: 'ready', groups: null })
    })
    expect(await apiClient.generateClusterComparison(7)).toEqual({
      cluster_id: 7,
      status: 'ready',
      independent_source_count: null,
      groups: [],
    })
  })

  it('loads and updates AI settings', async () => {
    installFetch((url, init) => {
      expect(url.pathname).toBe('/api/settings/ai')
      const patch = init?.method === 'PUT' ? JSON.parse(String(init.body)) : {}
      return jsonResponse({ check_single_source: true, comparison_text_limit: 32000, ...patch })
    })
    expect((await apiClient.getAISettings()).comparison_text_limit).toBe(32000)
    expect(await apiClient.updateAISettings({ check_single_source: false })).toEqual({
      check_single_source: false,
      comparison_text_limit: 32000,
    })
  })

  it('loads editions and previous coverage with refresh flags', async () => {
    const topicBrief = {
      id: 3,
      edition_id: 7,
      topic_name: 'Nixie',
      topic_slug: 'nixie',
      topic_source: 'auto',
      sort_order: 0,
      summary_md: 'Nixie summary',
      summary_html: '<p>Nixie summary</p>',
      cited_article_ids: [10, 11],
      story_count: 2,
      unread_count: 1,
      is_dimmed: false,
      feedback_value: 0,
      created_at: '2026-11-29T00:05:00Z',
    }
    const edition = {
      id: 7,
      cadence: 'edition',
      title: 'Morning Edition',
      period_start: '2026-11-28T00:00:00Z',
      period_end: '2026-11-29T00:00:00Z',
      source_article_count: 12,
      created_at: '2026-11-29T00:05:00Z',
      summary_md: 'Summary',
      summary_html: '<p>Summary</p>',
      topic_briefs: [topicBrief],
    }
    const coverageItem = {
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
    }

    const fetchMock = installFetch((url) => {
      switch (url.pathname) {
        case '/api/editions/latest':
          return jsonResponse({ edition, generating: true, ai_enabled: true })
        case '/api/editions':
          return jsonResponse([edition])
        case '/api/editions/7':
          return jsonResponse(edition)
        case '/api/editions/refresh':
          return jsonResponse({ status: 'queued' }, 202)
        case '/api/clusters/100/previous-coverage':
          return jsonResponse({
            items: [coverageItem],
            cached: true,
            embedded_coverage_pct: 42,
          })
        case '/api/articles/20/previous-coverage':
          return jsonResponse({
            items: [{ ...coverageItem, kind: 'article', id: 20 }],
            cached: false,
            embedded_coverage_pct: 78,
          })
        default:
          throw new Error(`No mock route for ${url.pathname}`)
      }
    })

    const latest = await apiClient.getLatestEdition()
    expect(latest.generating).toBe(true)
    expect(latest.ai_enabled).toBe(true)
    expect(latest.edition?.topic_briefs[0].cited_article_ids).toEqual([10, 11])

    await expect(apiClient.listEditions()).resolves.toHaveLength(1)
    expect((await apiClient.getEdition(7)).title).toBe('Morning Edition')
    await expect(apiClient.refreshEdition()).resolves.toEqual({ status: 'queued' })

    const clusterCoverage = await apiClient.getClusterPreviousCoverage(100, true)
    expect(clusterCoverage.items[0].headline).toBe('Earlier Coverage')
    expect(clusterCoverage.embedded_coverage_pct).toBe(42)
    expect((await apiClient.getArticlePreviousCoverage(20)).items[0].kind).toBe(
      'article',
    )

    const coverageCalls = fetchMock.mock.calls.filter(([input]) =>
      String(input).includes('previous-coverage'),
    )
    expect(String(coverageCalls[0][0])).toContain('refresh=1')
    expect(String(coverageCalls[1][0])).not.toContain('refresh=1')
  })

  it('loads prompt settings from the settings endpoint', async () => {
    const fetchMock = installFetch(() => jsonResponse({ prompts: [promptSetting] }))

    await expect(apiClient.getPrompts()).resolves.toEqual([promptSetting])

    expect(String(fetchMock.mock.calls[0][0])).toBe('/api/settings/prompts')
    expect(fetchMock.mock.calls[0][1]?.method).toBeUndefined()
    expect(fetchMock.mock.calls[0][1]?.credentials).toBe('same-origin')
  })

  it('treats a missing prompts array as empty', async () => {
    installFetch(() => jsonResponse({ prompts: null }))

    await expect(apiClient.getPrompts()).resolves.toEqual([])
  })

  it('updates and resets prompts by URL-encoded key', async () => {
    const fetchMock = installFetch((_url, init) => {
      if ((init?.method ?? 'GET').toUpperCase() === 'PUT') {
        const body = JSON.parse(String(init?.body)) as { prompt: string }
        return jsonResponse({ ...promptSetting, prompt: body.prompt, is_custom: true })
      }
      return jsonResponse({ ...promptSetting, is_custom: false })
    })
    const key = 'freshrss/topic brief'

    await expect(apiClient.updatePrompt(key, 'New prompt')).resolves.toMatchObject({
      prompt: 'New prompt',
      is_custom: true,
    })
    await expect(apiClient.resetPrompt(key)).resolves.toMatchObject({
      prompt: promptSetting.default_prompt,
      is_custom: false,
    })

    const encodedPath = `/api/settings/prompts/${encodeURIComponent(key)}`
    expect(encodedPath).toBe('/api/settings/prompts/freshrss%2Ftopic%20brief')

    const [putCall, deleteCall] = fetchMock.mock.calls
    expect(String(putCall[0])).toBe(encodedPath)
    expect(putCall[1]?.method).toBe('PUT')
    expect(putCall[1]?.credentials).toBe('same-origin')
    expect(new Headers(putCall[1]?.headers).get('content-type')).toBe('application/json')
    expect(JSON.parse(String(putCall[1]?.body))).toEqual({ prompt: 'New prompt' })

    expect(String(deleteCall[0])).toBe(encodedPath)
    expect(deleteCall[1]?.method).toBe('DELETE')
    expect(deleteCall[1]?.body).toBeUndefined()
  })

  it('saves, updates, refetches, and deletes read-it-later items', async () => {
    const fetchMock = installFetch((url, init) => {
      const method = (init?.method ?? 'GET').toUpperCase()
      switch (url.pathname) {
        case '/api/saved':
          return jsonResponse(
            { article: savedArticle, created: true, deduplicated: false },
            201,
          )
        case '/api/saved/42':
          if (method === 'DELETE') {
            return jsonResponse(null, 204)
          }
          return jsonResponse({
            article: { ...savedArticle, title: 'Renamed', note: 'Updated note' },
          })
        case '/api/saved/42/refetch':
          return jsonResponse({
            article: { ...savedArticle, extraction_status: 'ok' },
          })
        default:
          return jsonResponse(null, 204)
      }
    })

    await expect(
      apiClient.saveUrl({
        url: 'https://example.com/saved',
        title: 'Saved story',
        note: 'Read later',
        saved_via: 'web',
      }),
    ).resolves.toMatchObject({
      article: { id: 42 },
      created: true,
      deduplicated: false,
    })
    await expect(
      apiClient.updateSaved(42, { title: 'Renamed', note: 'Updated note' }),
    ).resolves.toMatchObject({ title: 'Renamed', note: 'Updated note' })
    await expect(apiClient.refetchSaved(42)).resolves.toMatchObject({
      extraction_status: 'ok',
    })
    await expect(apiClient.deleteSaved(42)).resolves.toBeUndefined()

    const calls = fetchMock.mock.calls.map(([input, init]) => ({
      url: String(input),
      method: (init?.method ?? 'GET').toUpperCase(),
      body: init?.body === undefined ? undefined : JSON.parse(String(init.body)),
    }))
    expect(calls).toEqual([
      {
        url: '/api/saved',
        method: 'POST',
        body: {
          url: 'https://example.com/saved',
          title: 'Saved story',
          note: 'Read later',
          saved_via: 'web',
        },
      },
      {
        url: '/api/saved/42',
        method: 'PATCH',
        body: { title: 'Renamed', note: 'Updated note' },
      },
      { url: '/api/saved/42/refetch', method: 'POST', body: undefined },
      { url: '/api/saved/42', method: 'DELETE', body: undefined },
    ])
  })

  it('lists, creates, and deletes API tokens', async () => {
    const fetchMock = installFetch((url, init) => {
      const method = (init?.method ?? 'GET').toUpperCase()
      if (url.pathname === '/api/settings/tokens' && method === 'GET') {
        return jsonResponse({ tokens: [apiToken] })
      }
      if (url.pathname === '/api/settings/tokens' && method === 'POST') {
        return jsonResponse({ token: apiToken, plaintext: 'ed_secret' }, 201)
      }
      return jsonResponse(null, 204)
    })

    await expect(apiClient.listTokens()).resolves.toEqual([apiToken])
    await expect(apiClient.createToken('iPhone Shortcut')).resolves.toEqual({
      token: apiToken,
      plaintext: 'ed_secret',
    })
    await expect(apiClient.deleteToken(7)).resolves.toBeUndefined()

    const calls = fetchMock.mock.calls.map(([input, init]) => ({
      url: String(input),
      method: (init?.method ?? 'GET').toUpperCase(),
      body: init?.body === undefined ? undefined : JSON.parse(String(init.body)),
    }))
    expect(calls).toEqual([
      { url: '/api/settings/tokens', method: 'GET', body: undefined },
      {
        url: '/api/settings/tokens',
        method: 'POST',
        body: { name: 'iPhone Shortcut' },
      },
      { url: '/api/settings/tokens/7', method: 'DELETE', body: undefined },
    ])
  })

  it('returns full auth status and sends a username only when provided', async () => {
    const status = {
      auth_enabled: true,
      setup_required: false,
      authenticated: true,
      auth_method: 'password',
      username: 'jesse',
      passkey_count: 1,
      passkeys_enabled: true,
    }
    const fetchMock = installFetch(() => jsonResponse(status))

    await expect(apiClient.getAuthStatus()).resolves.toEqual(status)
    await expect(apiClient.login('hunter2')).resolves.toEqual(status)
    await expect(apiClient.login('hunter2', 'jesse')).resolves.toEqual(status)
    await expect(apiClient.login('hunter2', '')).resolves.toEqual(status)
    await expect(apiClient.logout()).resolves.toEqual(status)

    expect(fetchMock.mock.calls.map(([input]) => String(input))).toEqual([
      '/api/auth/status',
      '/api/auth/login',
      '/api/auth/login',
      '/api/auth/login',
      '/api/auth/logout',
    ])
    expect(JSON.parse(String(fetchMock.mock.calls[1][1]?.body))).toEqual({
      password: 'hunter2',
    })
    expect(JSON.parse(String(fetchMock.mock.calls[2][1]?.body))).toEqual({
      username: 'jesse',
      password: 'hunter2',
    })
    expect(JSON.parse(String(fetchMock.mock.calls[3][1]?.body))).toEqual({
      password: 'hunter2',
    })
  })

  it('runs first-run setup, logout-all, and password changes', async () => {
    const status = {
      auth_enabled: true,
      setup_required: false,
      authenticated: true,
      auth_method: 'password',
    }
    const fetchMock = installFetch((url) => {
      if (url.pathname === '/api/auth/setup') {
        return jsonResponse(status, 201)
      }
      if (url.pathname === '/api/auth/logout-all') {
        return jsonResponse({ ...status, authenticated: false })
      }
      return jsonResponse({ status: 'ok' })
    })

    await expect(apiClient.setupOwner('jesse', 'hunter2!')).resolves.toEqual(
      status,
    )
    await expect(apiClient.logoutAll()).resolves.toEqual({
      ...status,
      authenticated: false,
    })
    await expect(
      apiClient.changePassword('old-password', 'new-password'),
    ).resolves.toBeUndefined()

    const calls = fetchMock.mock.calls.map(([input, init]) => ({
      url: String(input),
      method: (init?.method ?? 'GET').toUpperCase(),
      body: init?.body === undefined ? undefined : JSON.parse(String(init.body)),
    }))
    expect(calls).toEqual([
      {
        url: '/api/auth/setup',
        method: 'POST',
        body: { username: 'jesse', password: 'hunter2!' },
      },
      { url: '/api/auth/logout-all', method: 'POST', body: undefined },
      {
        url: '/api/auth/password',
        method: 'POST',
        body: {
          current_password: 'old-password',
          new_password: 'new-password',
        },
      },
    ])
  })

  it('runs passkey registration and login ceremonies', async () => {
    const passkey = {
      id: 1,
      user_id: 1,
      name: 'MacBook',
      backup_eligible: true,
      backup_state: true,
      created_at: '2026-12-01T10:00:00Z',
      last_used_at: null,
    }
    const auth = {
      auth_enabled: true,
      authenticated: true,
      auth_method: 'passkey',
      passkey_count: 1,
      passkeys_enabled: true,
    }
    const challenge = {
      challenge_id: 'challenge-1',
      options: { publicKey: { challenge: 'AQID' } },
    }
    const fetchMock = installFetch((url, init) => {
      const method = (init?.method ?? 'GET').toUpperCase()
      if (url.pathname.endsWith('/begin')) {
        return jsonResponse(challenge)
      }
      if (url.pathname === '/api/auth/passkey/register/finish') {
        return jsonResponse({ passkey, auth }, 201)
      }
      if (url.pathname === '/api/auth/passkey/login/finish') {
        return jsonResponse(auth)
      }
      if (url.pathname === '/api/settings/passkeys' && method === 'GET') {
        return jsonResponse({ passkeys: [passkey] })
      }
      return jsonResponse(null, 204)
    })

    await expect(apiClient.beginPasskeyRegistration()).resolves.toEqual(challenge)
    await expect(
      apiClient.finishPasskeyRegistration('challenge-1', 'MacBook', {
        id: 'credential-id',
      }),
    ).resolves.toEqual({ passkey, auth })
    await expect(apiClient.beginPasskeyLogin()).resolves.toEqual(challenge)
    await expect(apiClient.beginPasskeyLogin('jesse')).resolves.toEqual(
      challenge,
    )
    await expect(
      apiClient.finishPasskeyLogin('challenge-1', { id: 'credential-id' }),
    ).resolves.toEqual(auth)
    await expect(apiClient.listPasskeys()).resolves.toEqual([passkey])
    await expect(apiClient.deletePasskey(1)).resolves.toBeUndefined()

    const calls = fetchMock.mock.calls.map(([input, init]) => ({
      url: String(input),
      method: (init?.method ?? 'GET').toUpperCase(),
      body: init?.body === undefined ? undefined : JSON.parse(String(init.body)),
    }))
    expect(calls).toEqual([
      {
        url: '/api/auth/passkey/register/begin',
        method: 'POST',
        body: undefined,
      },
      {
        url: '/api/auth/passkey/register/finish',
        method: 'POST',
        body: {
          challenge_id: 'challenge-1',
          name: 'MacBook',
          credential: { id: 'credential-id' },
        },
      },
      {
        url: '/api/auth/passkey/login/begin',
        method: 'POST',
        body: undefined,
      },
      {
        url: '/api/auth/passkey/login/begin',
        method: 'POST',
        body: { username: 'jesse' },
      },
      {
        url: '/api/auth/passkey/login/finish',
        method: 'POST',
        body: { challenge_id: 'challenge-1', credential: { id: 'credential-id' } },
      },
      { url: '/api/settings/passkeys', method: 'GET', body: undefined },
      { url: '/api/settings/passkeys/1', method: 'DELETE', body: undefined },
    ])
  })

  it('treats a missing passkeys array as empty', async () => {
    installFetch(() => jsonResponse({ passkeys: null }))

    await expect(apiClient.listPasskeys()).resolves.toEqual([])
  })

  it('looks up and approves device codes', async () => {
    const lookup = {
      user_code: 'K7PM-4W9X',
      client_name: 'edition-cli (macbook)',
      status: 'pending',
      expires_at: '2026-12-01T10:10:00Z',
    }
    const decision = {
      status: 'approved',
      client_name: 'edition-cli (macbook)',
    }
    const fetchMock = installFetch((url, init) => {
      if (url.pathname === '/api/auth/device/lookup') {
        return jsonResponse(lookup)
      }
      if (url.pathname === '/api/auth/device/approve') {
        return jsonResponse(decision)
      }
      throw new Error(`No mock route for ${(init?.method ?? 'GET')} ${url.pathname}`)
    })

    await expect(apiClient.lookupDeviceCode('K7PM 4W9X&x')).resolves.toEqual(
      lookup,
    )
    await expect(
      apiClient.approveDeviceCode('K7PM-4W9X', true),
    ).resolves.toEqual(decision)

    const lookupUrl = new URL(
      String(fetchMock.mock.calls[0][0]),
      'http://localhost',
    )
    expect(lookupUrl.pathname).toBe('/api/auth/device/lookup')
    expect(lookupUrl.searchParams.get('code')).toBe('K7PM 4W9X&x')
    expect(JSON.parse(String(fetchMock.mock.calls[1][1]?.body))).toEqual({
      user_code: 'K7PM-4W9X',
      approve: true,
    })
  })

  it('normalizes stream item voices only when present', async () => {
    installFetch(() =>
      jsonResponse({
        items: [
          { ...streamItem, id: 100 },
          {
            ...streamItem,
            id: 101,
            voices: {
              total_voices: 2,
              followed_count: 1,
              inline_voices: [
                {
                  post_id: 1,
                  account_id: 10,
                  platform: 'bluesky',
                  remote_id: 'at://did:plc:abc/app.bsky.feed.post/1',
                  post_url: 'https://bsky.app/profile/alice.bsky.social/post/1',
                  handle: 'alice.bsky.social',
                  is_followed: true,
                  reposted_by: null,
                  match_kind: 'link',
                  like_count: 3,
                  repost_count: 1,
                  reply_count: 0,
                  quote_count: 0,
                  posted_at: '2026-12-07T01:00:00Z',
                },
              ],
              also_voices: null,
            },
          },
        ],
        has_more: false,
      }),
    )

    const page = await apiClient.getStream({ scope: 'social' })
    expect('voices' in page.items[0]).toBe(false)
    expect(page.items[0].voices).toBeUndefined()
    expect(page.items[1].voices).toEqual({
      total_voices: 2,
      followed_count: 1,
      inline_voices: [
        expect.objectContaining({
          post_id: 1,
          reposted_by: [],
        }),
      ],
      also_voices: [],
    })
  })

  it('manages Bluesky social sources, account muting, and story voices', async () => {
    const source = {
      id: 3,
      platform: 'bluesky',
      account_id: 'did:plc:owner',
      handle: 'owner.bsky.social',
      auth_mode: 'app_password',
      config: {
        voice_scope: 'follows_and_network',
        include_reposts: true,
        include_replies: false,
        show_inline_desktop: true,
      },
      follows_count: 42,
      error_count: 0,
      enabled: true,
      created_at: '2026-12-07T00:00:00Z',
      updated_at: '2026-12-07T00:00:00Z',
    }
    const account = {
      id: 19,
      platform: 'bluesky',
      remote_id: 'did:plc:bob',
      handle: 'bob.bsky.social',
      is_followed: true,
      muted: true,
    }
    const fetchMock = installFetch((url, init) => {
      const method = (init?.method ?? 'GET').toUpperCase()
      if (url.pathname === '/api/social/sources' && method === 'GET') {
        return jsonResponse({ sources: null, muted_accounts: null })
      }
      if (url.pathname === '/api/social/sources/bluesky' && method === 'POST') {
        return jsonResponse({ source }, 201)
      }
      if (url.pathname === '/api/social/sources/3' && method === 'PATCH') {
        return jsonResponse({
          source: { ...source, enabled: false },
        })
      }
      if (url.pathname === '/api/social/sources/3' && method === 'DELETE') {
        return jsonResponse({ status: 'deleted' })
      }
      if (url.pathname === '/api/social/sources/3/sync' && method === 'POST') {
        return jsonResponse({ status: 'queued' }, 202)
      }
      if (url.pathname === '/api/social/accounts/19/mute' && method === 'POST') {
        return jsonResponse({ account })
      }
      if (url.pathname === '/api/stories/cluster/100/voices') {
        return jsonResponse({
          total_voices: 1,
          followed_count: 1,
          inline_voices: null,
          also_voices: null,
        })
      }
      if (url.pathname === '/api/stories/article/20/voices') {
        return jsonResponse({
          total_voices: 0,
          followed_count: 0,
          inline_voices: [],
          also_voices: [],
          fetched_at: '2026-12-07T02:00:00Z',
        })
      }
      throw new Error(`No mock route for ${method} ${url.pathname}`)
    })

    await expect(apiClient.listSocialSources()).resolves.toEqual({
      sources: [],
      muted_accounts: [],
    })
    await expect(
      apiClient.connectBluesky({
        handle: 'owner.bsky.social',
        app_password: 'xxxx-xxxx-xxxx-xxxx',
        voice_scope: 'follows_and_network',
        include_reposts: true,
        include_replies: false,
      }),
    ).resolves.toEqual(source)
    await expect(
      apiClient.updateSocialSource(3, { enabled: false }),
    ).resolves.toMatchObject({ id: 3, enabled: false })
    await expect(apiClient.disconnectSocialSource(3)).resolves.toEqual({
      status: 'deleted',
    })
    await expect(apiClient.syncSocialSource(3)).resolves.toEqual({
      status: 'queued',
    })
    await expect(apiClient.setSocialAccountMuted(19, true)).resolves.toEqual(
      account,
    )
    await expect(apiClient.getStoryVoices('cluster', 100)).resolves.toEqual({
      total_voices: 1,
      followed_count: 1,
      inline_voices: [],
      also_voices: [],
    })
    await expect(apiClient.getStoryVoices('article', 20, true)).resolves.toEqual({
      total_voices: 0,
      followed_count: 0,
      inline_voices: [],
      also_voices: [],
      fetched_at: '2026-12-07T02:00:00Z',
    })

    const voiceUrls = fetchMock.mock.calls
      .map(([input]) => String(input))
      .filter((u) => u.includes('/voices'))
    expect(voiceUrls).toEqual([
      '/api/stories/cluster/100/voices?refresh=0',
      '/api/stories/article/20/voices?refresh=1',
    ])
  })

  it('connects Feedback and sends flat PATCH payloads for disabled_sources and config fields', async () => {
    const feedbackSource = {
      id: 14,
      platform: 'feedback',
      account_id: 'https://feedback.example:8444',
      handle: 'My Feedback',
      service_url: 'https://feedback.example:8444',
      auth_mode: 'token',
      config: {
        voice_scope: 'follows_and_network',
        include_reposts: true,
        include_replies: false,
        show_inline_desktop: true,
        disabled_sources: [],
        discovered_sources: [
          {
            platform: 'x',
            kind: 'following',
            title: 'X Following',
            slug: 'following',
            stored_item_count: 120,
          },
          {
            platform: 'x',
            kind: 'bookmarks',
            title: 'X Bookmarks',
            slug: 'bookmarks',
            stored_item_count: 18,
          },
        ],
      },
      follows_count: 0,
      error_count: 0,
      enabled: true,
      created_at: '2026-12-09T10:00:00Z',
      updated_at: '2026-12-09T10:00:00Z',
    }
    const fetchMock = installFetch((url, init) => {
      const method = (init?.method ?? 'GET').toUpperCase()
      if (url.pathname === '/api/social/sources/feedback' && method === 'POST') {
        return jsonResponse({ source: feedbackSource }, 201)
      }
      if (url.pathname === '/api/social/sources/14' && method === 'PATCH') {
        return jsonResponse({
          source: {
            ...feedbackSource,
            config: {
              ...feedbackSource.config,
              disabled_sources: ['x/bookmarks'],
            },
          },
        })
      }
      throw new Error(`No mock route for ${method} ${url.pathname}`)
    })

    await expect(
      apiClient.connectFeedback({
        url: 'https://feedback.example:8444/feeds/tok123/all.opml',
        token: 'tok123',
        label: 'My Feedback',
        include_reposts: true,
        include_replies: false,
      }),
    ).resolves.toEqual(feedbackSource)

    await expect(
      apiClient.updateSocialSource(14, {
        disabled_sources: ['x/bookmarks'],
      }),
    ).resolves.toMatchObject({
      id: 14,
      config: {
        disabled_sources: ['x/bookmarks'],
      },
    })

    await expect(
      apiClient.updateSocialSource(14, {
        config: { voice_scope: 'follows_only', include_replies: true },
      }),
    ).resolves.toMatchObject({ id: 14 })

    const calls = fetchMock.mock.calls.map(([input, init]) => ({
      url: String(input),
      method: (init?.method ?? 'GET').toUpperCase(),
      body: JSON.parse(String(init?.body)),
    }))
    expect(calls).toEqual([
      {
        url: '/api/social/sources/feedback',
        method: 'POST',
        body: {
          url: 'https://feedback.example:8444/feeds/tok123/all.opml',
          token: 'tok123',
          label: 'My Feedback',
          include_reposts: true,
          include_replies: false,
        },
      },
      {
        url: '/api/social/sources/14',
        method: 'PATCH',
        body: {
          disabled_sources: ['x/bookmarks'],
        },
      },
      {
        url: '/api/social/sources/14',
        method: 'PATCH',
        body: {
          voice_scope: 'follows_only',
          include_replies: true,
        },
      },
    ])
  })
})
