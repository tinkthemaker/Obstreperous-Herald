import { describe, expect, it, vi } from 'vitest'
import type { Article, SidebarData, SyncCluster, SyncSnapshot } from '../api/types'
import { createMemoryOfflineStore } from './offlineStore'
import {
  SyncCoordinator,
  runSyncCycle,
  type SyncFetchFn,
} from './syncEngine'

function makeSidebar(allUnread = 3): SidebarData {
  return {
    all_unread: allUnread,
    saved_count: 1,
    topics: [],
    feeds: [],
    categories: [],
  }
}

function makeArticle(id: number, overrides: Partial<Article> = {}): Article {
  return {
    id,
    feed_id: 1,
    feed_title: 'Feed',
    guid: `guid-${id}`,
    title: `Article ${id}`,
    url: `https://example.com/${id}`,
    author: 'Author',
    snippet: 'Snippet',
    published_at: '2026-11-28T10:00:00Z',
    fetched_at: '2026-11-28T10:01:00Z',
    is_read: false,
    is_saved: false,
    is_dimmed: false,
    affinity_score: 0,
    feedback_value: 0,
    topics: [],
    ...overrides,
  }
}

function makeCluster(id: number, articleIDs: number[]): SyncCluster {
  return {
    id,
    headline: `Cluster ${id}`,
    overview_html: '<p>Summary</p>',
    image_url: `https://cdn.example.com/c-${id}.jpg`,
    published_at: '2026-11-28T10:00:00Z',
    updated_at: '2026-11-28T10:00:00Z',
    article_count: articleIDs.length,
    is_read: false,
    is_saved: false,
    is_dimmed: false,
    affinity_score: 0,
    feedback_value: 0,
    distinct_feed_count: 1,
    topics: [],
    article_ids: articleIDs,
  }
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

describe('runSyncCycle', () => {
  it('pulls a full snapshot on initial sync and then incremental deltas with since cursor', async () => {
    const store = createMemoryOfflineStore()
    const calls: string[] = []

    const fetchFn: SyncFetchFn = async (input) => {
      const url = typeof input === 'string' ? input : input.toString()
      calls.push(url)
      if (calls.length === 1) {
        const snapshot: SyncSnapshot = {
          server_time: '2026-11-28T12:00:00Z',
          full: true,
          sidebar: makeSidebar(2),
          clusters: [makeCluster(10, [101])],
          articles: [makeArticle(101), makeArticle(102)],
          active_cluster_ids: [10],
        }
        return jsonResponse(snapshot)
      }
      const delta: SyncSnapshot = {
        server_time: '2026-11-28T12:05:00Z',
        full: false,
        sidebar: makeSidebar(3),
        clusters: [],
        articles: [makeArticle(103)],
        active_cluster_ids: [10],
      }
      return jsonResponse(delta)
    }

    const first = await runSyncCycle({ store, fetchFn, now: () => Date.parse('2026-11-28T12:00:01Z') })
    expect(first.phase).toBe('idle')
    expect(first.dataChanged).toBe(true)
    expect(first.syncMeta?.cursor).toBe('2026-11-28T12:00:00Z')
    expect(first.syncMeta?.articleCount).toBe(2)
    expect(calls[0]).toBe('/api/sync')

    const second = await runSyncCycle({ store, fetchFn, now: () => Date.parse('2026-11-28T12:05:01Z') })
    expect(second.phase).toBe('idle')
    expect(second.dataChanged).toBe(true)
    expect(second.syncMeta?.cursor).toBe('2026-11-28T12:05:00Z')
    expect(second.syncMeta?.articleCount).toBe(3)
    expect(calls[1]).toBe('/api/sync?since=2026-11-28T12%3A00%3A00Z')
  })

  it('forces a full snapshot when stored cursor is older than 13 days', async () => {
    const store = createMemoryOfflineStore()
    await store.applySyncSnapshot({
      server_time: '2026-11-01T00:00:00Z',
      full: true,
      sidebar: makeSidebar(1),
      clusters: [],
      articles: [makeArticle(1)],
      active_cluster_ids: [],
    })

    const calls: string[] = []
    const fetchFn: SyncFetchFn = async (input) => {
      calls.push(typeof input === 'string' ? input : input.toString())
      return jsonResponse({
        server_time: '2026-11-28T12:00:00Z',
        full: true,
        sidebar: makeSidebar(1),
        clusters: [],
        articles: [makeArticle(1)],
        active_cluster_ids: [],
      } satisfies SyncSnapshot)
    }

    await runSyncCycle({ store, fetchFn, now: () => Date.parse('2026-11-28T12:00:00Z') })
    expect(calls).toEqual(['/api/sync'])
  })

  it('triggers a full resync for an unversioned fresh cursor, writes schemaVersion 2, then resumes deltas', async () => {
    const store = createMemoryOfflineStore()
    vi.spyOn(store, 'loadSyncMeta').mockResolvedValueOnce({
      cursor: '2026-11-28T11:55:00Z',
      lastSyncedAt: '2026-11-28T11:55:01Z',
      articleCount: 2,
      clusterCount: 1,
    })

    const calls: string[] = []
    const fetchFn: SyncFetchFn = async (input) => {
      const url = typeof input === 'string' ? input : input.toString()
      calls.push(url)
      if (calls.length === 1) {
        return jsonResponse({
          server_time: '2026-11-28T12:00:00Z',
          full: true,
          sidebar: makeSidebar(2),
          clusters: [makeCluster(10, [101])],
          articles: [makeArticle(101, { followed_sharer_count: 3 })],
          active_cluster_ids: [10],
        } satisfies SyncSnapshot)
      }
      return jsonResponse({
        server_time: '2026-11-28T12:05:00Z',
        full: false,
        sidebar: makeSidebar(2),
        clusters: [],
        articles: [],
        active_cluster_ids: [10],
      } satisfies SyncSnapshot)
    }

    const first = await runSyncCycle({ store, fetchFn, now: () => Date.parse('2026-11-28T12:00:01Z') })
    expect(calls[0]).toBe('/api/sync')
    expect(first.syncMeta?.schemaVersion).toBe(2)

    const second = await runSyncCycle({ store, fetchFn, now: () => Date.parse('2026-11-28T12:05:01Z') })
    expect(calls[1]).toBe('/api/sync?since=2026-11-28T12%3A00%3A00Z')
    expect(second.syncMeta?.schemaVersion).toBe(2)
  })

  it('keeps schemaVersion at 1 when a delta snapshot is applied to an unversioned cache', async () => {
    const store = createMemoryOfflineStore()
    const meta = await store.applySyncSnapshot({
      server_time: '2026-11-28T12:00:00Z',
      full: false,
      sidebar: makeSidebar(1),
      clusters: [],
      articles: [makeArticle(1)],
      active_cluster_ids: [],
    })
    expect(meta.schemaVersion).toBe(1)
  })

  it('flushes all outbox kinds including mark_all_read and drops 404s while keeping newer concurrent edits', async () => {
    const store = createMemoryOfflineStore()
    await store.enqueueMutation({ kind: 'article_read', articleId: 10, isRead: true })
    await store.enqueueMutation({ kind: 'cluster_read', clusterId: 20, isRead: true })
    await store.enqueueMutation({ kind: 'article_save', articleId: 30, isSaved: true })
    await store.enqueueMutation({ kind: 'feedback', targetType: 'topic', targetId: 40, value: 1 })
    await store.enqueueMutation({
      kind: 'mark_all_read',
      scope: 'topic',
      scopeId: 7,
      beforeTimestamp: '2026-11-28T11:00:00Z',
      articleIds: [10],
    })

    const requests: Array<{ url: string; method: string; body: unknown }> = []
    const fetchFn: SyncFetchFn = async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString()
      const method = init?.method ?? 'GET'
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
      requests.push({ url, method, body })

      if (url === '/api/articles/10/read') {
        // Simulate the user toggling article 10 unread while the read POST is in flight.
        const current = (await store.listMutations()).find((m) => m.key === 'article_read:10')
        const nextTs = (current?.updatedAt ?? Date.now()) + 50
        vi.spyOn(Date, 'now').mockReturnValueOnce(nextTs)
        await store.enqueueMutation({ kind: 'article_read', articleId: 10, isRead: false })
        return jsonResponse({ id: 10, is_read: true })
      }
      if (url === '/api/clusters/20/read') {
        return jsonResponse({ error: 'cluster not found' }, 404)
      }
      if (url.startsWith('/api/sync')) {
        return jsonResponse({
          server_time: '2026-11-28T12:00:00Z',
          full: true,
          sidebar: makeSidebar(0),
          clusters: [],
          articles: [],
          active_cluster_ids: [],
        } satisfies SyncSnapshot)
      }
      return jsonResponse({ ok: true })
    }

    const result = await runSyncCycle({ store, fetchFn })
    expect(result.phase).toBe('idle')
    expect(result.error).toBeNull()

    // mark_all_read used the right endpoint & payload
    expect(requests.find((r) => r.url === '/api/stream/mark-all-read')?.body).toEqual({
      scope: 'topic',
      id: 7,
      before_timestamp: '2026-11-28T11:00:00Z',
    })

    // The 404 cluster_read and other completed mutations were removed,
    // while the newer concurrent article_read:10 (isRead: false) was preserved!
    const remaining = await store.listMutations()
    expect(remaining).toHaveLength(1)
    expect(remaining[0]).toMatchObject({
      key: 'article_read:10',
      isRead: false,
    })
  })

  it('stops on 401 without losing queued outbox mutations and marks authExpired', async () => {
    const store = createMemoryOfflineStore()
    await store.enqueueMutation({ kind: 'article_read', articleId: 5, isRead: true })

    const fetchFn: SyncFetchFn = async () => jsonResponse({ error: 'unauthorized' }, 401)

    const result = await runSyncCycle({ store, fetchFn })
    expect(result.authExpired).toBe(true)
    expect(result.pendingOutbox).toBe(1)
    expect(await store.listMutations()).toHaveLength(1)
  })

  it('keeps outbox mutations and reports error when server returns 503 or network fails', async () => {
    const store = createMemoryOfflineStore()
    await store.enqueueMutation({ kind: 'article_save', articleId: 9, isSaved: true })

    const fetchFn: SyncFetchFn = async () => {
      throw new TypeError('Failed to fetch')
    }

    const result = await runSyncCycle({ store, fetchFn })
    expect(result.phase).toBe('error')
    expect(result.pendingOutbox).toBe(1)
    expect(result.error).toContain('Failed to fetch')
    expect(await store.listMutations()).toHaveLength(1)
  })

  it('coalesces overlapping sync calls in SyncCoordinator and runs a follow-up pass', async () => {
    const store = createMemoryOfflineStore()
    let syncCalls = 0
    let releaseFirst!: () => void
    const firstGate = new Promise<void>((resolve) => {
      releaseFirst = resolve
    })

    const fetchFn: SyncFetchFn = async () => {
      syncCalls += 1
      if (syncCalls === 1) {
        await firstGate
      }
      return jsonResponse({
        server_time: `2026-11-28T12:0${syncCalls}:00Z`,
        full: syncCalls === 1,
        sidebar: makeSidebar(syncCalls),
        clusters: [],
        articles: [makeArticle(syncCalls)],
        active_cluster_ids: [],
      } satisfies SyncSnapshot)
    }

    const statuses: string[] = []
    const coordinator = new SyncCoordinator({
      store,
      fetchFn,
      onStatus: (s) => statuses.push(s.phase),
    })

    const p1 = coordinator.sync()
    const p2 = coordinator.sync()
    const p3 = coordinator.sync()
    releaseFirst()

    await Promise.all([p1, p2, p3])
    // 1 initial run + 1 coalesced follow-up run (not 3!)
    expect(syncCalls).toBe(2)
    expect(statuses[0]).toBe('syncing')
    expect(statuses[statuses.length - 1]).toBe('idle')
  })
})
