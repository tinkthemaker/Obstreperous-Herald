// @vitest-environment node
import { build } from 'vite'
import { beforeAll, describe, expect, it, vi } from 'vitest'

interface NodeFsLike {
  readFileSync(path: string, encoding: 'utf8'): string
}

interface NodeProcessLike {
  cwd(): string
  getBuiltinModule?(id: string): NodeFsLike | undefined
}

const nodeProcess = (globalThis as { process?: NodeProcessLike }).process
const fs = nodeProcess?.getBuiltinModule?.('node:fs')
let swSource = ''

beforeAll(async () => {
  if (!nodeProcess || !fs) {
    throw new Error('Node fs module is required to build and read dist/sw.js')
  }
  await build({
    configFile: `${nodeProcess.cwd()}/vite.sw.config.ts`,
    logLevel: 'silent',
  })
  swSource = fs.readFileSync(`${nodeProcess.cwd()}/dist/sw.js`, 'utf8')
})

function stripLineComments(source: string): string {
  return source.replace(/\/\/.*$/gm, '')
}

function workerNavigation(origin: string, network?: unknown, caches?: unknown) {
  type FetchEvent = {
    request: { method: string; mode: string; url: string; formData: () => Promise<FormData | undefined> }
    respondWith: (response: Promise<Response> | Response) => void
  }
  let onFetch!: (event: FetchEvent) => void
  new Function('self', 'fetch', 'caches', swSource)({
    location: { origin },
    addEventListener(name: string, fn: typeof onFetch) {
      if (name === 'fetch') onFetch = fn
    },
  }, network, caches)
  return async (path: string, method = 'GET', form?: FormData) => {
    let response!: Promise<Response> | Response
    onFetch({
      request: { method, mode: 'navigate', url: origin + path, formData: async () => form },
      respondWith(value) { response = value },
    })
    return await response
  }
}

interface FakeRecord {
  [key: string]: unknown
}

function createFakeIndexedDB(
  seed: Record<string, FakeRecord[]> = {},
): {
  indexedDB: IDBFactory
  dumpStore: (storeName: string) => FakeRecord[]
} {
  const stores = new Map<string, { keyPath: string; rows: Map<unknown, FakeRecord> }>()
  for (const [name, keyPath] of [
    ['meta', 'key'],
    ['streams', 'key'],
    ['clusters', 'id'],
    ['articles', 'id'],
    ['outbox', 'key'],
  ] as const) {
    const rows = new Map<unknown, FakeRecord>()
    for (const row of seed[name] ?? []) {
      rows.set(row[keyPath], structuredClone(row))
    }
    stores.set(name, { keyPath, rows })
  }

  function clone<T>(value: T): T {
    return value === undefined ? value : structuredClone(value)
  }

  const fakeDB = {
    objectStoreNames: {
      contains: (name: string) => stores.has(name),
    },
    createObjectStore(name: string, opts: { keyPath: string }) {
      const store = { keyPath: opts.keyPath, rows: new Map<unknown, FakeRecord>() }
      stores.set(name, store)
      return store
    },
    transaction(_names: string | string[]) {
      let pending = 0
      let completed = false
      let completeTimer: ReturnType<typeof setTimeout> | null = null

      const tx = {
        oncomplete: null as (() => void) | null,
        onerror: null as (() => void) | null,
        onabort: null as (() => void) | null,
        error: null as Error | null,
        objectStore(storeName: string) {
          const store = stores.get(storeName)
          if (!store) throw new Error(`Unknown store: ${storeName}`)
          const run = <T>(fn: () => T) => {
            if (completeTimer !== null) {
              clearTimeout(completeTimer)
              completeTimer = null
            }
            pending += 1
            const req = {
              result: undefined as unknown as T,
              error: null as Error | null,
              onsuccess: null as (() => void) | null,
              onerror: null as (() => void) | null,
            }
            queueMicrotask(() => {
              try {
                req.result = fn()
                req.onsuccess?.()
              } catch (err) {
                req.error = err as Error
                tx.error = err as Error
                req.onerror?.()
              } finally {
                pending -= 1
                if (pending === 0 && !completed) {
                  completeTimer = setTimeout(() => {
                    if (pending === 0 && !completed) {
                      completed = true
                      tx.oncomplete?.()
                    }
                  }, 0)
                }
              }
            })
            return req
          }
          return {
            get: (key: unknown) => run(() => clone(store.rows.get(key))),
            getAll: () => run(() => [...store.rows.values()].map((r) => clone(r))),
            put: (value: FakeRecord) =>
              run(() => {
                const key = value[store.keyPath]
                store.rows.set(key, clone(value))
                return key
              }),
            delete: (key: unknown) =>
              run(() => {
                store.rows.delete(key)
                return undefined
              }),
            clear: () =>
              run(() => {
                store.rows.clear()
                return undefined
              }),
          }
        },
      }
      return tx
    },
    close() {},
  }

  const fakeIndexedDB = {
    open() {
      const req = {
        result: fakeDB,
        error: null as Error | null,
        onupgradeneeded: null as (() => void) | null,
        onsuccess: null as (() => void) | null,
        onerror: null as (() => void) | null,
      }
      queueMicrotask(() => {
        req.onupgradeneeded?.()
        req.onsuccess?.()
      })
      return req
    },
  } as unknown as IDBFactory

  return {
    indexedDB: fakeIndexedDB,
    dumpStore(storeName: string) {
      return [...(stores.get(storeName)?.rows.values() ?? [])].map((r) => clone(r))
    },
  }
}

function workerSync(
  origin: string,
  network: unknown,
  indexedDB: IDBFactory,
  postMessage: (msg: unknown) => void,
) {
  type SyncEvent = {
    tag: string
    waitUntil: (promise: Promise<unknown>) => void
  }
  let onSync!: (event: SyncEvent) => void
  new Function('self', 'fetch', 'caches', 'indexedDB', swSource)(
    {
      location: { origin },
      clients: {
        matchAll: async () => [{ postMessage }],
      },
      addEventListener(name: string, fn: typeof onSync) {
        if (name === 'sync') onSync = fn
      },
    },
    network,
    undefined,
    indexedDB,
  )
  return async (tag = 'edition-sync-outbox') => {
    let task!: Promise<unknown>
    onSync({
      tag,
      waitUntil(promise) {
        task = promise
      },
    })
    await task
  }
}

describe('service worker security hygiene', () => {
  it('bumps the API cache to v4 so stale social source responses are pruned', () => {
    expect(swSource).toMatch(/const API_CACHE = ['"]edition-api-v4['"]/)
  })

  it('bumps the shell cache to v5 so pre-CSP cached shell HTML is evicted on activate', () => {
    expect(swSource).toMatch(/const SHELL_CACHE = ['"]edition-shell-v5['"]/)
  })

  it('never caches /api/settings/ responses in CacheStorage', () => {
    expect(swSource).toMatch(/!url\.pathname\.startsWith\(['"]\/api\/settings\/['"]\)/)
  })

  it('never caches /api/social/sources responses in CacheStorage', () => {
    expect(swSource).toMatch(/!url\.pathname\.startsWith\(['"]\/api\/social\/sources['"]\)/)
    const match = swSource.match(/url\.pathname\.startsWith\(['"]\/api\/['"]\)/)
    expect(match?.index).toBeGreaterThan(-1)
    const start = match!.index!
    const end = swSource.indexOf(') {', start)
    expect(end).toBeGreaterThan(start)
    const predicate = new Function(
      'url',
      `return ${swSource.slice(start, end)}`,
    ) as unknown as (url: { pathname: string }) => boolean
    expect(predicate({ pathname: '/api/social/sources' })).toBe(false)
    expect(predicate({ pathname: '/api/social/sources/1' })).toBe(false)
    expect(predicate({ pathname: '/api/stream' })).toBe(true)
    expect(predicate({ pathname: '/api/stories/cluster/1/voices' })).toBe(true)
    expect(predicate({ pathname: '/api/clusters/1/comparison' })).toBe(false)
    expect(predicate({ pathname: '/api/clusters/1/previous-coverage' })).toBe(true)
  })

  it.each(['/device', '/device/', '/device//', '/#share=1&title=Synthetic'])(
    'does not retain private navigation %s and can still open its shell offline',
    async (path) => {
      const origin = 'https://edition.test'
      const shell = new Response('shell')
      const cache = { match: vi.fn().mockResolvedValue(shell), put: vi.fn() }
      const network = vi.fn().mockResolvedValueOnce(shell).mockRejectedValueOnce(new Error('offline'))
      const navigate = workerNavigation(origin, network, { open: async () => cache })
      expect(await navigate(path)).toBe(shell)
      expect(await navigate(path)).toBe(shell)
      expect(cache.match.mock.calls).toEqual([['/index.html']])
      expect(cache.put).not.toHaveBeenCalled()
    },
  )

  it.each(['/', '/devices'])('still caches an ordinary shell navigation to %s', async (path) => {
    const origin = 'https://edition.test'
    const cache = { put: vi.fn().mockResolvedValue(undefined) }
    const navigate = workerNavigation(origin, async () => new Response('shell'), { open: async () => cache })
    await navigate(path)
    expect(cache.put).toHaveBeenCalledWith(
      expect.objectContaining({ url: origin + path }), expect.any(Response),
    )
  })

  it.each([
    '/api/auth/oidc/login',
    '/api/auth/oidc/callback?code=one-time&state=synthetic',
  ])('never intercepts server-handled navigation %s', async (path) => {
    const origin = 'https://edition.test'
    const network = vi.fn().mockResolvedValue(new Response('login'))
    const cache = { match: vi.fn(), put: vi.fn().mockResolvedValue(undefined) }
    const caches = { open: vi.fn().mockResolvedValue(cache) }
    const navigate = workerNavigation(origin, network, caches)
    expect(await navigate(path)).toBeUndefined()
    expect(network).not.toHaveBeenCalled()
    expect(caches.open).not.toHaveBeenCalled()
    expect(cache.put).not.toHaveBeenCalled()
  })

  it('accepts the manifest POST offline and redirects with only a fragment carrying the fields', async () => {
    const { share_target: target } = JSON.parse(
      fs!.readFileSync(`${nodeProcess!.cwd()}/public/manifest.webmanifest`, 'utf8'),
    )
    expect(target).toMatchObject({
      action: '/share', method: 'POST', enctype: 'application/x-www-form-urlencoded',
      params: { url: 'url', title: 'title', text: 'text' },
    })
    const origin = 'https://edition.test'
    // Network and Cache Storage are deliberately unavailable in this worker.
    const navigate = workerNavigation(origin)
    const form = new FormData()
    form.set('url', 'https://article.test/path?private=synthetic')
    form.set('title', 'Synthetic & title')
    form.set('text', 'Synthetic shared text')
    const redirect = await navigate(target.action, target.method, form)
    expect(redirect.status).toBe(303)
    const location = new URL(redirect.headers.get('Location')!)
    expect(location.origin + location.pathname + location.search).toBe(origin + '/')
    expect(Object.fromEntries(new URLSearchParams(location.hash.slice(1)))).toEqual({
      share: '1', ...Object.fromEntries(form),
    })
  })

  it('uses no Notification or push APIs', () => {
    const code = stripLineComments(swSource)
    expect(code).not.toMatch(/\bNotification\b/)
    expect(code).not.toMatch(/\bpushManager\b/)
    expect(code).not.toMatch(/\bshowNotification\b/)
    expect(code).not.toMatch(/\bPushManager\b/)
  })

  it('removes a deleted saved article from IndexedDB offline storage on full snapshot sync', async () => {
    const fake = createFakeIndexedDB({
      articles: [
        {
          id: 40,
          article: {
            id: 40,
            feed_id: 9,
            feed_title: 'Saved URLs',
            feed_kind: 'manual',
            guid: 'guid-40',
            url: 'https://example.com/40',
            title: 'Deleted saved article',
            published_at: '2026-12-20T09:00:00Z',
            fetched_at: '2026-12-20T09:05:00Z',
            is_read: false,
            is_saved: true,
            is_dimmed: false,
            affinity_score: 0,
            feedback_value: 0,
            topics: [],
          },
          cachedAt: Date.now() - 10_000,
        },
        {
          id: 41,
          article: {
            id: 41,
            feed_id: 9,
            feed_title: 'Saved URLs',
            feed_kind: 'manual',
            guid: 'guid-41',
            url: 'https://example.com/41',
            title: 'Kept saved article',
            published_at: '2026-12-20T10:00:00Z',
            fetched_at: '2026-12-20T10:05:00Z',
            is_read: false,
            is_saved: true,
            is_dimmed: false,
            affinity_score: 0,
            feedback_value: 0,
            topics: [],
          },
          cachedAt: Date.now() - 5_000,
        },
      ],
    })
    const postMessage = vi.fn()
    const network = vi.fn(async (input: string) => {
      expect(input).toBe('/api/sync')
      return new Response(
        JSON.stringify({
          server_time: '2026-12-21T10:00:00Z',
          full: true,
          sidebar: {
            all_unread: 0,
            saved_count: 1,
            saved_total: 1,
            topics: [],
            feeds: [],
            categories: [],
          },
          active_cluster_ids: [],
          clusters: [],
          articles: [
            {
              id: 41,
              feed_id: 9,
              feed_title: 'Saved URLs',
              feed_kind: 'manual',
              guid: 'guid-41',
              url: 'https://example.com/41',
              title: 'Kept saved article',
              published_at: '2026-12-20T10:00:00Z',
              fetched_at: '2026-12-20T10:05:00Z',
              is_read: false,
              is_saved: true,
              is_dimmed: false,
              affinity_score: 0,
              feedback_value: 0,
              topics: [],
            },
          ],
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    })

    const runSync = workerSync('https://edition.test', network, fake.indexedDB, postMessage)
    await runSync('edition-sync-outbox')

    expect(fake.dumpStore('articles').map((row) => row.id)).toEqual([41])
    expect(postMessage).toHaveBeenCalledWith({ type: 'SYNC_COMPLETE' })
  })

  it('stores sidebar updates and notifies clients on a sidebar-only delta sync', async () => {
    const now = Date.now()
    const prevCursor = new Date(now - 60_000).toISOString()
    const nextCursor = new Date(now).toISOString()
    const updatedSidebar = {
      all_unread: 0,
      saved_count: 0,
      saved_total: 0,
      topics: [],
      feeds: [],
      categories: [],
    }
    const fake = createFakeIndexedDB({
      meta: [
        {
          key: 'sync_meta',
          value: {
            cursor: prevCursor,
            lastSyncedAt: prevCursor,
            articleCount: 1,
            clusterCount: 0,
            schemaVersion: 2,
          },
          updatedAt: now - 60_000,
        },
        {
          key: 'sidebar',
          value: {
            all_unread: 0,
            saved_count: 0,
            saved_total: 0,
            topics: [],
            feeds: [
              {
                id: 12,
                title: 'Empty Feed',
                url: 'https://example.com/empty.xml',
                site_url: 'https://example.com',
                kind: 'rss',
                unread_count: 0,
              },
            ],
            categories: [],
          },
          updatedAt: now - 60_000,
        },
      ],
      articles: [
        {
          id: 1,
          article: {
            id: 1,
            feed_id: 1,
            feed_title: 'Kept Feed',
            guid: 'guid-1',
            url: 'https://example.com/1',
            title: 'Kept article',
            published_at: prevCursor,
            fetched_at: prevCursor,
            is_read: true,
            is_saved: false,
            is_dimmed: false,
            affinity_score: 0,
            feedback_value: 0,
            topics: [],
          },
          cachedAt: now - 60_000,
        },
      ],
    })
    const postMessage = vi.fn()
    const network = vi.fn(async (input: string) => {
      expect(input).toBe(`/api/sync?since=${encodeURIComponent(prevCursor)}`)
      return new Response(
        JSON.stringify({
          server_time: nextCursor,
          full: false,
          sidebar: updatedSidebar,
          active_cluster_ids: [],
          clusters: [],
          articles: [],
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    })

    const runSync = workerSync('https://edition.test', network, fake.indexedDB, postMessage)
    await runSync('edition-sync-outbox')

    expect(network).toHaveBeenCalledTimes(1)
    expect(fake.dumpStore('meta').find((row) => row.key === 'sidebar')?.value).toEqual(updatedSidebar)
    expect(fake.dumpStore('meta').find((row) => row.key === 'sync_meta')?.value).toMatchObject({
      cursor: nextCursor,
      articleCount: 1,
      clusterCount: 0,
      schemaVersion: 2,
    })
    expect(postMessage).toHaveBeenCalledWith({ type: 'SYNC_COMPLETE' })
  })
})
