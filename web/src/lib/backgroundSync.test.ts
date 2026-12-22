import { describe, expect, it } from 'vitest'

import { assertBackgroundSyncCompleted } from './backgroundSync'
import type { SyncStatus } from './syncEngine'

function status(partial: Partial<SyncStatus>): SyncStatus {
  return {
    phase: 'idle',
    syncMeta: null,
    pendingOutbox: 0,
    authExpired: false,
    dataChanged: false,
    error: null,
    updatedAt: 0,
    ...partial,
  }
}

describe('assertBackgroundSyncCompleted', () => {
  it('accepts a finished cycle', () => {
    expect(() => assertBackgroundSyncCompleted(status({ phase: 'idle' }))).not.toThrow()
  })

  it('throws on an error so the browser retries', () => {
    expect(() =>
      assertBackgroundSyncCompleted(status({ phase: 'error', error: 'HTTP 502' })),
    ).toThrow('HTTP 502')
  })

  it('throws when the cycle was skipped offline, leaving the outbox unsent', () => {
    expect(() =>
      assertBackgroundSyncCompleted(status({ phase: 'offline', pendingOutbox: 2 })),
    ).toThrow(/offline/)
  })
})
