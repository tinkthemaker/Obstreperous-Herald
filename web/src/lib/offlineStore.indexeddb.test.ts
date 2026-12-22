import { afterEach, describe, expect, it, vi } from 'vitest'

import type { SyncSnapshot } from '../api/types'
import { createIndexedDBOfflineStore } from './offlineStore'

interface FakeDB {
  close: ReturnType<typeof vi.fn>
  transaction: () => never
  onversionchange: (() => void) | null
  onclose: (() => void) | null
}

/**
 * A minimal indexedDB stand-in. Opening either fails or yields a connection
 * whose transactions always throw, which is enough to observe how the store
 * handles errors and manages its connection.
 */
function stubIndexedDB(mode: 'fail-open' | 'open') {
  const connections: FakeDB[] = []
  const open = vi.fn(() => {
    const req: {
      result?: FakeDB
      error?: Error
      onsuccess?: () => void
      onerror?: () => void
      onupgradeneeded?: () => void
    } = {}
    setTimeout(() => {
      if (mode === 'fail-open') {
        req.error = new Error('open failed')
        req.onerror?.()
        return
      }
      const db: FakeDB = {
        close: vi.fn(),
        transaction: () => {
          throw new Error('transaction failed')
        },
        onversionchange: null,
        onclose: null,
      }
      connections.push(db)
      req.result = db
      req.onsuccess?.()
    }, 0)
    return req
  })
  vi.stubGlobal('indexedDB', { open })
  return { open, connections }
}

const snapshot = { server_time: '2026-12-21T00:00:00Z', full: false } as unknown as SyncSnapshot

describe('createIndexedDBOfflineStore', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('returns fallbacks when IndexedDB fails by default', async () => {
    stubIndexedDB('fail-open')
    const store = createIndexedDBOfflineStore()

    await expect(store.listMutations()).resolves.toEqual([])
    await expect(store.applySyncSnapshot(snapshot)).resolves.toMatchObject({
      cursor: snapshot.server_time,
    })
  })

  it('rethrows IndexedDB errors when throwOnError is set', async () => {
    stubIndexedDB('fail-open')
    const store = createIndexedDBOfflineStore({ throwOnError: true })

    await expect(store.listMutations()).rejects.toThrow('open failed')
    await expect(store.applySyncSnapshot(snapshot)).rejects.toThrow('open failed')
  })

  it('rethrows transaction errors when throwOnError is set', async () => {
    stubIndexedDB('open')
    const store = createIndexedDBOfflineStore({ throwOnError: true })

    await expect(store.applySyncSnapshot(snapshot)).rejects.toThrow('transaction failed')
  })

  it('closes and reopens the connection after a version change', async () => {
    const { open, connections } = stubIndexedDB('open')
    const store = createIndexedDBOfflineStore()

    await store.listMutations()
    await store.listMutations()
    expect(open).toHaveBeenCalledTimes(1)

    connections[0].onversionchange?.()
    expect(connections[0].close).toHaveBeenCalledTimes(1)

    await store.listMutations()
    expect(open).toHaveBeenCalledTimes(2)
  })

  it('reopens the connection after the browser closes it', async () => {
    const { open, connections } = stubIndexedDB('open')
    const store = createIndexedDBOfflineStore()

    await store.listMutations()
    connections[0].onclose?.()
    await store.listMutations()

    expect(open).toHaveBeenCalledTimes(2)
  })
})
