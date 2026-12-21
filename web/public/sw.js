// Edition local-first PWA Service Worker:
// - Precaches the app shell and exact build-hashed JS/CSS/worker assets on install
// - Serves cached fonts and external story thumbnails offline
// - Flushes the offline outbox on Background Sync and pulls /api/sync deltas on Periodic Sync
// Intentionally implements zero Push or Notification APIs.

const SHELL_CACHE = 'edition-shell-v5'
const ASSET_CACHE = 'edition-assets-v2'
const FONT_CACHE = 'edition-fonts-v1'
const API_CACHE = 'edition-api-v4'
const IMAGE_CACHE = 'edition-images-v1'
const ACTIVE_CACHES = new Set([
  SHELL_CACHE,
  ASSET_CACHE,
  FONT_CACHE,
  API_CACHE,
  IMAGE_CACHE,
])

const MAX_CACHED_IMAGES = 150
const OFFLINE_DB_NAME = 'edition-offline-v2'
const OFFLINE_DB_VERSION = 1
const SYNC_SCHEMA_VERSION = 2
const MAX_CACHED_ARTICLES = 600
const FULL_RESYNC_WINDOW_MS = 13 * 24 * 60 * 60 * 1000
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

async function fetchPrecacheAssets() {
  try {
    const response = await fetch('/precache-manifest.json', { cache: 'no-store' })
    if (!response.ok) return []
    const manifest = await response.json()
    if (!manifest || !Array.isArray(manifest.assets)) return []
    return manifest.assets.filter(
      (item) => typeof item === 'string' && item.startsWith('/'),
    )
  } catch {
    return []
  }
}

async function precacheAppAndAssets() {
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

async function pruneOldCaches() {
  const keys = await caches.keys()
  await Promise.all(
    keys.filter((key) => !ACTIVE_CACHES.has(key)).map((key) => caches.delete(key)),
  )

  const assets = await fetchPrecacheAssets()
  if (assets.length > 0) {
    const keep = new Set(assets.map((u) => new URL(u, self.location.origin).href))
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

self.addEventListener('install', (event) => {
  event.waitUntil(precacheAppAndAssets().then(() => self.skipWaiting()))
})

self.addEventListener('activate', (event) => {
  event.waitUntil(pruneOldCaches().then(() => self.clients.claim()))
})

async function networkFirst(request, cacheName, fallbackUrl) {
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

async function cacheFirst(request, cacheName) {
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

async function cacheFirstImage(request) {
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

async function trimCache(cache, maxEntries) {
  const keys = await cache.keys()
  if (keys.length <= maxEntries) return
  await Promise.all(
    keys.slice(0, keys.length - maxEntries).map((key) => cache.delete(key)),
  )
}

async function staleWhileRevalidate(request, cacheName) {
  const cache = await caches.open(cacheName)
  const cached = await cache.match(request)
  const networkPromise = fetch(request)
    .then((response) => {
      if (response.ok) {
        cache.put(request, response.clone()).catch(() => {})
      }
      return response
    })
    .catch(() => cached)

  return cached || networkPromise
}

// --- IndexedDB helpers shared with edition-offline-v2 for Background / Periodic Sync ---

function idbReq(request) {
  return new Promise((resolve, reject) => {
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error || new Error('IDB request failed'))
  })
}

function idbTxDone(tx) {
  return new Promise((resolve, reject) => {
    tx.oncomplete = () => resolve()
    tx.onerror = () => reject(tx.error || new Error('IDB tx failed'))
    tx.onabort = () => reject(tx.error || new Error('IDB tx aborted'))
  })
}

function openOfflineDB() {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open(OFFLINE_DB_NAME, OFFLINE_DB_VERSION)
    req.onupgradeneeded = () => {
      const db = req.result
      for (const [name, keyPath] of [
        ['meta', 'key'],
        ['streams', 'key'],
        ['clusters', 'id'],
        ['articles', 'id'],
        ['outbox', 'key'],
      ]) {
        if (!db.objectStoreNames.contains(name)) {
          db.createObjectStore(name, { keyPath })
        }
      }
    }
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error || new Error('Failed to open IndexedDB'))
  })
}

function mutationEndpoint(mutation) {
  switch (mutation.kind) {
    case 'article_read':
      return {
        url: `/api/articles/${mutation.articleId}/read`,
        body: { is_read: mutation.isRead },
      }
    case 'cluster_read':
      return {
        url: `/api/clusters/${mutation.clusterId}/read`,
        body: { is_read: mutation.isRead },
      }
    case 'article_save':
      return {
        url: `/api/articles/${mutation.articleId}/save`,
        body: { is_saved: mutation.isSaved },
      }
    case 'feedback':
      return {
        url: '/api/feedback',
        body: {
          target_type: mutation.targetType,
          target_id: mutation.targetId,
          value: mutation.value,
        },
      }
    case 'mark_all_read':
      return {
        url: '/api/stream/mark-all-read',
        body: {
          scope: mutation.scope,
          id: mutation.scopeId ?? undefined,
          before_timestamp: mutation.beforeTimestamp,
        },
      }
    default:
      return null
  }
}

async function flushOutboxInSW(db) {
  const readTx = db.transaction('outbox', 'readonly')
  const mutations = (await idbReq(readTx.objectStore('outbox').getAll())).sort(
    (a, b) => a.updatedAt - b.updatedAt,
  )

  let changed = false
  for (const mutation of mutations) {
    const endpoint = mutationEndpoint(mutation)
    if (!endpoint) continue
    const response = await fetch(endpoint.url, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(endpoint.body),
    })
    if (response.status === 401) {
      return { authExpired: true, changed }
    }
    if (
      response.ok ||
      response.status === 400 ||
      response.status === 404 ||
      response.status === 410 ||
      response.status === 422
    ) {
      const delTx = db.transaction('outbox', 'readwrite')
      const store = delTx.objectStore('outbox')
      const current = await idbReq(store.get(mutation.key))
      if (current && current.updatedAt === mutation.updatedAt) {
        store.delete(mutation.key)
      }
      await idbTxDone(delTx)
      changed = true
      continue
    }
    throw new Error(`Outbox flush failed with HTTP ${response.status}`)
  }
  return { authExpired: false, changed }
}

async function applySnapshotInSW(db, snapshot) {
  const tx = db.transaction(['meta', 'clusters', 'articles'], 'readwrite')
  const metaStore = tx.objectStore('meta')
  const clusterStore = tx.objectStore('clusters')
  const articleStore = tx.objectStore('articles')
  const now = Date.now()

  if (snapshot.sidebar) {
    metaStore.put({ key: 'sidebar', value: snapshot.sidebar, updatedAt: now })
  }

  if (snapshot.latest_edition) {
    metaStore.put({
      key: 'latest_edition',
      value: snapshot.latest_edition,
      updatedAt: now,
    })
  }

  if (snapshot.full) {
    clusterStore.clear()
  } else {
    const existing = await idbReq(clusterStore.getAll())
    const activeSet = new Set(snapshot.active_cluster_ids || [])
    for (const c of existing) {
      if (!activeSet.has(c.id)) {
        clusterStore.delete(c.id)
      }
    }
  }

  for (const cluster of snapshot.clusters || []) {
    clusterStore.put({
      ...cluster,
      topics: Array.isArray(cluster.topics) ? cluster.topics : [],
      article_ids: Array.isArray(cluster.article_ids) ? cluster.article_ids : [],
    })
  }

  for (const article of snapshot.articles || []) {
    articleStore.put({
      id: article.id,
      article: {
        ...article,
        topics: Array.isArray(article.topics) ? article.topics : [],
      },
      cachedAt: now,
    })
  }

  const [allClusters, allArticles, existingMetaRow] = await Promise.all([
    idbReq(clusterStore.getAll()),
    idbReq(articleStore.getAll()),
    idbReq(metaStore.get('sync_meta')),
  ])
  const existingMeta = existingMetaRow && existingMetaRow.value

  let evicted = 0
  if (allArticles.length > MAX_CACHED_ARTICLES) {
    const protectedIDs = new Set()
    for (const c of allClusters) {
      for (const id of c.article_ids || []) protectedIDs.add(id)
    }
    const evictable = allArticles
      .filter((r) => !r.article.is_saved && !protectedIDs.has(r.id))
      .sort((a, b) => {
        if (a.article.is_read !== b.article.is_read) {
          return a.article.is_read ? -1 : 1
        }
        return a.cachedAt - b.cachedAt
      })
    const toDelete = evictable.slice(0, allArticles.length - MAX_CACHED_ARTICLES)
    for (const rec of toDelete) {
      articleStore.delete(rec.id)
    }
    evicted = toDelete.length
  }

  metaStore.put({
    key: 'sync_meta',
    value: {
      cursor: snapshot.server_time,
      lastSyncedAt: new Date(now).toISOString(),
      articleCount: allArticles.length - evicted,
      clusterCount: allClusters.length,
      schemaVersion: snapshot.full
        ? SYNC_SCHEMA_VERSION
        : ((existingMeta && existingMeta.schemaVersion) ?? 1),
    },
    updatedAt: now,
  })
  await idbTxDone(tx)
}

async function runBackgroundSyncInSW(pullDelta) {
  const db = await openOfflineDB()
  try {
    const flushed = await flushOutboxInSW(db)
    if (flushed.authExpired) {
      return
    }

    let synced = flushed.changed
    if (pullDelta) {
      const metaTx = db.transaction('meta', 'readonly')
      const metaRow = await idbReq(metaTx.objectStore('meta').get('sync_meta'))
      const syncMeta = metaRow && metaRow.value
      const cursorMs = syncMeta && syncMeta.cursor ? Date.parse(syncMeta.cursor) : NaN
      const cursorFresh =
        Boolean(syncMeta && syncMeta.cursor) &&
        Number.isFinite(cursorMs) &&
        Date.now() - cursorMs <= FULL_RESYNC_WINDOW_MS &&
        (syncMeta.articleCount || 0) > 0 &&
        ((syncMeta && syncMeta.schemaVersion) ?? 1) >= SYNC_SCHEMA_VERSION

      const syncUrl = cursorFresh
        ? `/api/sync?since=${encodeURIComponent(syncMeta.cursor)}`
        : '/api/sync'

      const response = await fetch(syncUrl, {
        method: 'GET',
        credentials: 'same-origin',
        headers: { Accept: 'application/json' },
      })
      if (response.ok) {
        const snapshot = await response.json()
        await applySnapshotInSW(db, snapshot)
        synced = true
      }
    }

    if (synced) {
      const clients = await self.clients.matchAll({
        type: 'window',
        includeUncontrolled: true,
      })
      for (const client of clients) {
        client.postMessage({ type: 'SYNC_COMPLETE' })
      }
    }
  } finally {
    db.close()
  }
}

self.addEventListener('sync', (event) => {
  if (event.tag === BACKGROUND_SYNC_TAG) {
    event.waitUntil(runBackgroundSyncInSW(true))
  }
})

self.addEventListener('periodicsync', (event) => {
  if (event.tag === PERIODIC_SYNC_TAG) {
    event.waitUntil(runBackgroundSyncInSW(true))
  }
})

self.addEventListener('message', (event) => {
  if (!event.data || typeof event.data !== 'object') return
  if (event.data.type === 'CLEAR_API_CACHE') {
    event.waitUntil(
      Promise.all([caches.delete(API_CACHE), caches.delete(IMAGE_CACHE)]),
    )
  } else if (event.data.type === 'SKIP_WAITING') {
    event.waitUntil(self.skipWaiting())
  }
})

self.addEventListener('fetch', (event) => {
  const { request } = event
  const url = new URL(request.url)
  if (url.origin === self.location.origin && request.mode === 'navigate') {
    if (url.pathname === '/share' && request.method === 'POST') {
      // This local redirect also works offline. The body stays in the browser.
      event.respondWith(request.formData().then((form) => {
        const params = new URLSearchParams({ share: '1' })
        for (const field of ['url', 'title', 'text']) {
          const value = form.get(field)
          if (typeof value === 'string') params.set(field, value)
        }
        return Response.redirect(url.origin + '/#' + params, 303)
      }))
      return
    }
    // Older installed manifests and bookmarklets still generate GET shares.
    if (url.pathname === '/' && request.method === 'GET' && url.searchParams.get('share') === '1') {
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
    url.origin !== self.location.origin &&
    request.destination === 'image' &&
    (url.protocol === 'https:' || url.protocol === 'http:')
  ) {
    event.respondWith(cacheFirstImage(request))
    return
  }

  if (url.origin !== self.location.origin) {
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
  // Exclude /api/auth/* and /api/settings/* (privacy) and /api/sync
  // (persisted in IndexedDB instead).
  if (
    url.pathname.startsWith('/api/') &&
    !url.pathname.startsWith('/api/auth/') &&
    !url.pathname.startsWith('/api/settings/') &&
    !url.pathname.startsWith('/api/social/sources') &&
    url.pathname !== '/api/sync' &&
    url.pathname !== '/api/health' &&
    url.pathname !== '/api/feeds/opml'
  ) {
    event.respondWith(networkFirst(request, API_CACHE))
  }
})
