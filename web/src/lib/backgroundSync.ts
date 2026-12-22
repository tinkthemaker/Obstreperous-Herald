import type { SyncStatus } from './syncEngine'

/**
 * Throws unless a background or periodic sync cycle really finished, so the
 * service worker rejects the sync event and the browser schedules a retry.
 * An offline cycle returns without flushing the outbox, so it counts as a
 * failure too.
 */
export function assertBackgroundSyncCompleted(status: SyncStatus): void {
  if (status.phase === 'error') {
    throw new Error(status.error || 'Background sync failed')
  }
  if (status.phase === 'offline') {
    throw new Error('Background sync skipped while offline')
  }
}
