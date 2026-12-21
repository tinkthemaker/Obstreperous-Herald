import type { SyncMeta, SyncSnapshot } from '../api/types'
import {
  SYNC_SCHEMA_VERSION,
  type OfflineMutation,
  type OfflineStore,
} from './offlineStore'

export const IMAGE_CACHE_NAME = 'edition-images-v1'
const MAX_CACHED_IMAGES = 150
const MAX_WARM_IMAGES_PER_SYNC = 24
const IMAGE_WARM_CONCURRENCY = 4
const FULL_RESYNC_WINDOW_MS = 13 * 24 * 60 * 60 * 1000

export type SyncPhase = 'idle' | 'syncing' | 'error' | 'offline'

export interface SyncStatus {
  phase: SyncPhase
  syncMeta: SyncMeta | null
  pendingOutbox: number
  authExpired: boolean
  dataChanged: boolean
  snapshotApplied?: boolean
  error: string | null
  updatedAt: number
}

export type SyncFetchFn = (
  input: string | URL,
  init?: RequestInit,
) => Promise<Response>

export interface RunSyncOptions {
  store: OfflineStore
  fetchFn?: SyncFetchFn
  forceFull?: boolean
  flushOnly?: boolean
  warmImages?: boolean
  now?: () => number
  isStale?: () => boolean
}

function buildMutationRequest(mutation: OfflineMutation): {
  url: string
  body: unknown
} {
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
  }
}

async function readErrorMessage(response: Response): Promise<string> {
  try {
    const parsed = (await response.json()) as { error?: unknown }
    if (parsed && typeof parsed.error === 'string' && parsed.error.length > 0) {
      return parsed.error
    }
  } catch {
    // Response was not JSON.
  }
  return `HTTP ${response.status}`
}

function isHttpUrl(raw: string | undefined | null): raw is string {
  if (!raw) return false
  return raw.startsWith('https://') || raw.startsWith('http://')
}

export async function warmThumbnailCache(
  snapshot: SyncSnapshot,
  fetchFn: SyncFetchFn,
): Promise<void> {
  if (typeof caches === 'undefined') {
    return
  }

  const urls: string[] = []
  const seen = new Set<string>()
  const pushUrl = (raw?: string | null) => {
    if (!isHttpUrl(raw) || seen.has(raw) || urls.length >= MAX_WARM_IMAGES_PER_SYNC) {
      return
    }
    seen.add(raw)
    urls.push(raw)
  }

  // Prioritize unread clusters first, then unread articles, then remaining items.
  for (const cluster of snapshot.clusters ?? []) {
    if (!cluster.is_read) pushUrl(cluster.image_url)
  }
  for (const article of snapshot.articles ?? []) {
    if (!article.is_read) pushUrl(article.image_url)
  }
  for (const cluster of snapshot.clusters ?? []) {
    pushUrl(cluster.image_url)
  }
  for (const article of snapshot.articles ?? []) {
    pushUrl(article.image_url)
  }

  if (urls.length === 0) {
    return
  }

  try {
    const cache = await caches.open(IMAGE_CACHE_NAME)
    let cursor = 0

    const worker = async () => {
      while (cursor < urls.length) {
        const url = urls[cursor++]
        try {
          const existing = await cache.match(url)
          if (existing) continue
          const res = await fetchFn(url, {
            mode: 'no-cors',
            credentials: 'omit',
          })
          if (res.ok || res.type === 'opaque') {
            await cache.put(url, res)
          }
        } catch {
          // Best-effort thumbnail prefetch; ignore single-image errors.
        }
      }
    }

    const workers = Array.from(
      { length: Math.min(IMAGE_WARM_CONCURRENCY, urls.length) },
      () => worker(),
    )
    await Promise.all(workers)

    const keys = await cache.keys()
    if (keys.length > MAX_CACHED_IMAGES) {
      await Promise.all(
        keys.slice(0, keys.length - MAX_CACHED_IMAGES).map((k) => cache.delete(k)),
      )
    }
  } catch {
    // Ignore Cache Storage quota or permission errors.
  }
}

export async function clearImageCache(): Promise<void> {
  if (typeof caches === 'undefined') return
  try {
    await caches.delete(IMAGE_CACHE_NAME)
  } catch {
    // Best-effort cleanup.
  }
}

export async function runSyncCycle(options: RunSyncOptions): Promise<SyncStatus> {
  const {
    store,
    fetchFn = (input, init) => fetch(input, init),
    forceFull = false,
    flushOnly = false,
    warmImages = true,
    now = () => Date.now(),
    isStale = () => false,
  } = options

  const makeStatus = async (
    partial: Omit<SyncStatus, 'syncMeta' | 'pendingOutbox' | 'updatedAt'> & {
      syncMeta?: SyncMeta | null
    },
  ): Promise<SyncStatus> => {
    const [syncMeta, remaining] = await Promise.all([
      partial.syncMeta !== undefined ? Promise.resolve(partial.syncMeta) : store.loadSyncMeta(),
      store.listMutations(),
    ])
    return {
      ...partial,
      snapshotApplied: partial.snapshotApplied ?? false,
      syncMeta,
      pendingOutbox: remaining.length,
      updatedAt: now(),
    }
  }

  if (typeof navigator !== 'undefined' && navigator.onLine === false) {
    return makeStatus({
      phase: 'offline',
      authExpired: false,
      dataChanged: false,
      error: null,
    })
  }

  let dataChanged = false

  // Phase 1: Flush queued offline mutations FIFO before pulling fresh server state.
  const mutations = await store.listMutations()
  for (const mutation of mutations) {
    const { url, body } = buildMutationRequest(mutation)
    let response: Response
    try {
      response = await fetchFn(url, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      })
    } catch (err) {
      return makeStatus({
        phase: 'error',
        authExpired: false,
        dataChanged,
        error: err instanceof Error ? err.message : 'Network error',
      })
    }

    if (response.status === 401) {
      return makeStatus({
        phase: 'idle',
        authExpired: true,
        dataChanged,
        error: null,
      })
    }

    // Drop permanently invalid or deleted target mutations so they cannot wedge the outbox.
    if (
      response.ok ||
      response.status === 400 ||
      response.status === 404 ||
      response.status === 410 ||
      response.status === 422
    ) {
      await store.removeMutation(mutation.key, mutation.updatedAt)
      dataChanged = true
      continue
    }

    return makeStatus({
      phase: 'error',
      authExpired: false,
      dataChanged,
      error: await readErrorMessage(response),
    })
  }

  if (flushOnly) {
    return makeStatus({
      phase: 'idle',
      authExpired: false,
      dataChanged,
      error: null,
    })
  }

  // Phase 2: Pull incremental delta (or full snapshot on cold start / stale cursor).
  const prevMeta = await store.loadSyncMeta()
  const prevCursor = prevMeta?.cursor ?? null
  const cursorTime = prevCursor ? Date.parse(prevCursor) : Number.NaN
  const cursorIsFresh =
    prevCursor !== null &&
    Number.isFinite(cursorTime) &&
    now() - cursorTime <= FULL_RESYNC_WINDOW_MS &&
    (prevMeta?.articleCount ?? 0) > 0 &&
    (prevMeta?.schemaVersion ?? 1) >= SYNC_SCHEMA_VERSION

  const useIncremental = !forceFull && cursorIsFresh
  const syncUrl =
    useIncremental && prevCursor !== null
      ? `/api/sync?since=${encodeURIComponent(prevCursor)}`
      : '/api/sync'

  let syncResponse: Response
  try {
    syncResponse = await fetchFn(syncUrl, {
      method: 'GET',
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
    })
  } catch (err) {
    return makeStatus({
      phase: 'error',
      authExpired: false,
      dataChanged,
      error: err instanceof Error ? err.message : 'Network error',
    })
  }

  if (syncResponse.status === 401) {
    return makeStatus({
      phase: 'idle',
      authExpired: true,
      dataChanged,
      error: null,
    })
  }

  if (!syncResponse.ok) {
    return makeStatus({
      phase: 'error',
      authExpired: false,
      dataChanged,
      error: await readErrorMessage(syncResponse),
    })
  }

  const snapshot = (await syncResponse.json()) as SyncSnapshot

  if (isStale()) {
    return makeStatus({
      phase: 'idle',
      authExpired: false,
      dataChanged: false,
      error: null,
    })
  }

  const nextMeta = await store.applySyncSnapshot(snapshot)

  const snapshotChanged =
    snapshot.full ||
    (snapshot.clusters?.length ?? 0) > 0 ||
    (snapshot.articles?.length ?? 0) > 0 ||
    (prevMeta?.clusterCount ?? -1) !== nextMeta.clusterCount ||
    (prevMeta?.articleCount ?? -1) !== nextMeta.articleCount

  if (snapshotChanged) {
    dataChanged = true
  }

  // Phase 3: Best-effort lead thumbnail warming into Cache Storage.
  if (warmImages) {
    void warmThumbnailCache(snapshot, fetchFn)
  }

  return makeStatus({
    phase: 'idle',
    syncMeta: nextMeta,
    authExpired: false,
    dataChanged,
    snapshotApplied: true,
    error: null,
  })
}

export interface SyncCoordinatorOptions {
  store: OfflineStore
  fetchFn?: SyncFetchFn
  warmImages?: boolean
  onStatus?: (status: SyncStatus) => void
  now?: () => number
}

/**
 * Single-flight sync coordinator that coalesces overlapping triggers into at most
 * one immediate follow-up pass. Used inside both the Web Worker and inline fallback.
 */
export class SyncCoordinator {
  private readonly store: OfflineStore
  private readonly fetchFn?: SyncFetchFn
  private readonly warmImages: boolean
  private readonly onStatus?: (status: SyncStatus) => void
  private readonly now: () => number

  private running: Promise<SyncStatus> | null = null
  private rerunRequested = false
  private rerunForceFull = false
  private rerunFlushOnly = true
  private generation = 0
  private lastStatus: SyncStatus

  constructor(options: SyncCoordinatorOptions) {
    this.store = options.store
    this.fetchFn = options.fetchFn
    this.warmImages = options.warmImages ?? true
    this.onStatus = options.onStatus
    this.now = options.now ?? (() => Date.now())
    this.lastStatus = {
      phase: 'idle',
      syncMeta: null,
      pendingOutbox: 0,
      authExpired: false,
      dataChanged: false,
      snapshotApplied: false,
      error: null,
      updatedAt: this.now(),
    }
  }

  getStatus(): SyncStatus {
    return this.lastStatus
  }

  invalidate(): void {
    this.generation += 1
    this.rerunRequested = false
    this.rerunForceFull = false
    this.rerunFlushOnly = true
  }

  sync(opts?: { forceFull?: boolean; flushOnly?: boolean }): Promise<SyncStatus> {
    const forceFull = Boolean(opts?.forceFull)
    const flushOnly = Boolean(opts?.flushOnly)

    if (this.running) {
      this.rerunRequested = true
      if (forceFull) this.rerunForceFull = true
      if (!flushOnly) this.rerunFlushOnly = false
      return this.running
    }

    this.running = this.drain(forceFull, flushOnly).finally(() => {
      this.running = null
    })
    return this.running
  }

  private emit(status: SyncStatus): void {
    this.lastStatus = status
    this.onStatus?.(status)
  }

  private async drain(
    initialForceFull: boolean,
    initialFlushOnly: boolean,
  ): Promise<SyncStatus> {
    const generation = this.generation
    let forceFull = initialForceFull
    let flushOnly = initialFlushOnly
    let finalStatus = this.lastStatus

    while (true) {
      const [syncMeta, outbox] = await Promise.all([
        this.store.loadSyncMeta(),
        this.store.listMutations(),
      ])
      if (generation !== this.generation) {
        return this.lastStatus
      }
      this.emit({
        phase: 'syncing',
        syncMeta,
        pendingOutbox: outbox.length,
        authExpired: false,
        dataChanged: false,
        error: null,
        updatedAt: this.now(),
      })

      finalStatus = await runSyncCycle({
        store: this.store,
        fetchFn: this.fetchFn,
        forceFull,
        flushOnly,
        warmImages: this.warmImages,
        now: this.now,
        isStale: () => generation !== this.generation,
      })
      if (generation !== this.generation) {
        return this.lastStatus
      }
      this.emit(finalStatus)

      if (!this.rerunRequested || finalStatus.authExpired || finalStatus.phase === 'offline') {
        this.rerunRequested = false
        this.rerunForceFull = false
        this.rerunFlushOnly = true
        return finalStatus
      }

      forceFull = this.rerunForceFull
      flushOnly = this.rerunFlushOnly
      this.rerunRequested = false
      this.rerunForceFull = false
      this.rerunFlushOnly = true
    }
  }
}
