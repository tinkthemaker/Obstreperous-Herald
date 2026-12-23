// Edition local-first PWA Service Worker:
// - Precaches the app shell and exact build-hashed JS/CSS/worker assets on install
// - Serves cached fonts and external story thumbnails offline
// - Flushes the offline outbox on Background Sync and pulls /api/sync deltas on Periodic Sync
//   using the shared offlineStore + syncEngine modules
// Intentionally implements zero Push or Notification APIs.

import { assertBackgroundSyncCompleted } from './lib/backgroundSync'
import { createIndexedDBOfflineStore } from './lib/offlineStore'
import { IMAGE_CACHE_NAME, runSyncCycle } from './lib/syncEngine'

interface ExtendableEventLike extends Event {
  waitUntil(promise: Promise<unknown>): void
}

interface FetchEventLike extends Event {
  readonly request: Request
  respondWith(response: Response | PromiseLike<Response>): void
}

interface SyncEventLike extends ExtendableEventLike {
  readonly tag: string
}

interface ExtendableMessageEventLike extends ExtendableEventLike {
  readonly data: unknown
}

interface WindowClientLike {
  postMessage(message: unknown): void
}

interface ServiceWorkerClientsLike {
  claim(): Promise<void>
  matchAll(options?: {
    type?: 'window' | 'worker' | 'sharedworker' | 'all'
    includeUncontrolled?: boolean
  }): Promise<WindowClientLike[]>
}

interface ServiceWorkerGlobalScopeLike {
  readonly location: Location
  readonly clients: ServiceWorkerClientsLike
  skipWaiting(): Promise<void>
  addEventListener(type: 'install', listener: (event: ExtendableEventLike) => void): void
  addEventListener(type: 'activate', listener: (event: ExtendableEventLike) => void): void
  addEventListener(type: 'fetch', listener: (event: FetchEventLike) => void): void
  addEventListener(type: 'sync', listener: (event: SyncEventLike) => void): void
  addEventListener(type: 'periodicsync', listener: (event: SyncEventLike) => void): void
  addEventListener(type: 'message', listener: (event: ExtendableMessageEventLike) => void): void
}

const sw = self as unknown as ServiceWorkerGlobalScopeLike

const SHELL_CACHE = 'edition-shell-v5'
const ASSET_CACHE = 'edition-assets-v2'
const FONT_CACHE = 'edition-fonts-v1'
const API_CACHE = 'edition-api-v4'
const IMAGE_CACHE = IMAGE_CACHE_NAME
const ACTIVE_CACHES = new Set([
  SHELL_CACHE,
  ASSET_CACHE,
  FONT_CACHE,
  API_CACHE,
  IMAGE_CACHE,
])

const MAX_CACHED_IMAGES = 150
const BACKGROUND_SYNC_TAG = 'edition-sync-outbox'
const PERIODIC_SYNC_TAG = 'edition-periodic-sync'

const SHELL_URLS = [
  '/',
  '/index.html',
  '/manifest.webmanifest',
  '/icon.svg',
  '/apple-touch-icon.png',
  '/icons/icon-192.png',
  '/icons/icon-512.png',
]

// Storage errors must reject the sync event so the browser retries it.
const offlineStore = createIndexedDBOfflineStore({ throwOnError: true })

async function fetchPrecacheAssets(): Promise<string[]> {
  try {
    const response = await fetch('/precache-manifest.json', { cache: 'no-store' })
    if (!response.ok) return []
    const manifest = (await response.json()) as { assets?: unknown } | null
    if (!manifest || !Array.isArray(manifest.assets)) return []
    return manifest.assets.filter(
      (item): item is string => typeof item === 'string' && item.startsWith('/'),
    )
  } catch {
    return []
  }
}

async function precacheAppAndAssets(): Promise<void> {
  const shellCache = await caches.open(SHELL_CACHE)
  await shellCache.addAll(SHELL_URLS)

  const assets = await fetchPrecacheAssets()
  if (assets.length > 0) {
    const assetCache = await caches.open(ASSET_CACHE)
    await Promise.all(
      assets.map(async (url) => {
        const existing = await assetCache.match(url)
        if (!existing) {
          await assetCache.add(url)
        }
      }),
    )
  }
}

async function pruneOldCaches(): Promise<void> {
  const keys = await caches.keys()
  await Promise.all(
    keys.filter((key) => !ACTIVE_CACHES.has(key)).map((key) => caches.delete(key)),
  )

  const assets = await fetchPrecacheAssets()
  if (assets.length > 0) {
    const keep = new Set(assets.map((u) => new URL(u, sw.location.origin).href))
    const assetCache = await caches.open(ASSET_CACHE)
    const cachedRequests = await assetCache.keys()
    await Promise.all(
      cachedRequests
        .filter((req) => {
          const path = new URL(req.url).pathname
          return path.startsWith('/assets/') && !keep.has(req.url)
        })
        .map((req) => assetCache.delete(req)),
    )
  }
}

sw.addEventListener('install', (event) => {
  event.waitUntil(precacheAppAndAssets().then(() => sw.skipWaiting()))
})

sw.addEventListener('activate', (event) => {
  event.waitUntil(pruneOldCaches().then(() => sw.clients.claim()))
})

async function networkFirst(
  request: Request,
  cacheName: string,
  fallbackUrl?: string,
): Promise<Response> {
  const cache = await caches.open(cacheName)
  try {
    const response = await fetch(request)
    if (response.ok) {
      cache.put(request, response.clone()).catch(() => {})
    }
    return response
  } catch (err) {
    const cached = await cache.match(request)
    if (cached) {
      return cached
    }
    if (fallbackUrl) {
      const shell = await caches.open(SHELL_CACHE)
      const fallback = (await shell.match(fallbackUrl)) || (await shell.match('/'))
      if (fallback) {
        return fallback
      }
    }
    throw err
  }
}

async function cacheFirst(request: Request, cacheName: string): Promise<Response> {
  const cache = await caches.open(cacheName)
  const cached = await cache.match(request)
  if (cached) {
    return cached
  }
  const response = await fetch(request)
  if (response.ok) {
    cache.put(request, response.clone()).catch(() => {})
  }
  return response
}

async function cacheFirstImage(request: Request): Promise<Response> {
  const cache = await caches.open(IMAGE_CACHE)
  const cached = await cache.match(request)
  if (cached) {
    return cached
  }
  const response = await fetch(request)
  if (response.ok || response.type === 'opaque') {
    cache
      .put(request, response.clone())
      .then(() => trimCache(cache, MAX_CACHED_IMAGES))
      .catch(() => {})
  }
  return response
}

async function trimCache(cache: Cache, maxEntries: number): Promise<void> {
  const keys = await cache.keys()
  if (keys.length <= maxEntries) return
  await Promise.all(
    keys.slice(0, keys.length - maxEntries).map((key) => cache.delete(key)),
  )
}

async function staleWhileRevalidate(
  request: Request,
  cacheName: string,
): Promise<Response> {
  const cache = await caches.open(cacheName)
  const cached = await cache.match(request)
  const networkPromise = fetch(request)
    .then((response) => {
      if (response.ok) {
        cache.put(request, response.clone()).catch(() => {})
      }
      return response
    })
    .catch(() => cached as Response)

  return cached || networkPromise
}

async function runBackgroundSync(): Promise<void> {
  const status = await runSyncCycle({
    store: offlineStore,
    warmImages: false,
  })
  if (status.dataChanged || status.snapshotApplied) {
    const clients = await sw.clients.matchAll({
      type: 'window',
      includeUncontrolled: true,
    })
    for (const client of clients) {
      client.postMessage({ type: 'SYNC_COMPLETE' })
    }
  }
  assertBackgroundSyncCompleted(status)
}

sw.addEventListener('sync', (event) => {
  if (event.tag === BACKGROUND_SYNC_TAG) {
    event.waitUntil(runBackgroundSync())
  }
})

sw.addEventListener('periodicsync', (event) => {
  if (event.tag === PERIODIC_SYNC_TAG) {
    event.waitUntil(runBackgroundSync())
  }
})

sw.addEventListener('message', (event) => {
  if (!event.data || typeof event.data !== 'object') return
  const data = event.data as { type?: unknown }
  if (data.type === 'CLEAR_API_CACHE') {
    event.waitUntil(
      Promise.all([caches.delete(API_CACHE), caches.delete(IMAGE_CACHE)]),
    )
  } else if (data.type === 'SKIP_WAITING') {
    event.waitUntil(sw.skipWaiting())
  }
})

sw.addEventListener('fetch', (event) => {
  const { request } = event
  const url = new URL(request.url)
  if (url.origin === sw.location.origin && request.mode === 'navigate') {
    if (url.pathname === '/share' && request.method === 'POST') {
      // This local redirect also works offline. The body stays in the browser.
      event.respondWith(
        request.formData().then((form) => {
          const params = new URLSearchParams({ share: '1' })
          for (const field of ['url', 'title', 'text']) {
            const value = form.get(field)
            if (typeof value === 'string') params.set(field, value)
          }
          return Response.redirect(url.origin + '/#' + params, 303)
        }),
      )
      return
    }
    // Older installed manifests and bookmarklets still generate GET shares.
    if (
      url.pathname === '/' &&
      request.method === 'GET' &&
      url.searchParams.get('share') === '1'
    ) {
      event.respondWith(Response.redirect(url.origin + '/#' + url.searchParams, 302))
      return
    }
  }
  if (request.method !== 'GET') {
    return
  }

  // Keep Google Fonts crisp when offline.
  if (
    url.origin === 'https://fonts.googleapis.com' ||
    url.origin === 'https://fonts.gstatic.com'
  ) {
    event.respondWith(staleWhileRevalidate(request, FONT_CACHE))
    return
  }

  // Serve cached external story thumbnails offline.
  if (
    url.origin !== sw.location.origin &&
    request.destination === 'image' &&
    (url.protocol === 'https:' || url.protocol === 'http:')
  ) {
    event.respondWith(cacheFirstImage(request))
    return
  }

  if (url.origin !== sw.location.origin) {
    return
  }

  // Server-handled navigations such as the OIDC sign-in redirects carry
  // one-time codes; let the browser fetch them directly and never cache them.
  // A regex rather than startsWith: sw.test.ts finds the API-cache predicate
  // below by searching for the first startsWith check on '/api/'.
  if (request.mode === 'navigate' && /^\/api\//.test(url.pathname)) {
    return
  }

  // App shell navigations (including iOS/iPadOS Home Screen cold launch offline).
  if (request.mode === 'navigate') {
    // A navigation Request can retain a fragment in Cache Storage even
    // though HTTP omits it. Shares and device approval codes stay out of it.
    if (url.hash || url.pathname.replace(/\/+$/, '') === '/device') {
      event.respondWith(
        fetch(request).catch(async () => {
          const shell = await caches.open(SHELL_CACHE)
          return (await shell.match('/index.html')) || Response.error()
        }),
      )
      return
    }
    event.respondWith(networkFirst(request, SHELL_CACHE, '/index.html'))
    return
  }

  // Content-hashed bundles, worker bundle, and static icons.
  if (
    url.pathname.startsWith('/assets/') ||
    url.pathname.startsWith('/icons/') ||
    url.pathname === '/icon.svg' ||
    url.pathname === '/apple-touch-icon.png'
  ) {
    event.respondWith(cacheFirst(request, ASSET_CACHE))
    return
  }

  // Read-only non-auth API responses fall back to last fresh JSON when offline.
  // Exclude /api/auth/* and /api/settings/* (privacy), and /api/sync and story
  // comparisons (persisted in IndexedDB instead). An old cached comparison
  // would otherwise replace the one that a later POST returned.
  if (
    url.pathname.startsWith('/api/') &&
    !url.pathname.startsWith('/api/auth/') &&
    !url.pathname.startsWith('/api/settings/') &&
    !url.pathname.startsWith('/api/social/sources') &&
    url.pathname !== '/api/sync' &&
    !/^\/api\/clusters\/\d+\/comparison$/.test(url.pathname) &&
    url.pathname !== '/api/health' &&
    url.pathname !== '/api/feeds/opml'
  ) {
    event.respondWith(networkFirst(request, API_CACHE))
  }
})
