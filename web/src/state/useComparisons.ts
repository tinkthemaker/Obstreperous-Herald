import { useCallback, useRef, useState } from 'react'
import { apiClient } from '../api/client'
import type { ClusterComparison } from '../api/types'
import type { OfflineStore } from '../lib/offlineStore'
import { describeError, isBrowserOffline } from './helpers'

export interface ComparisonsResult {
  comparisonsById: Record<number, ClusterComparison>
  loadingComparisonIds: Record<number, boolean>
  comparisonErrorsById: Record<number, string>
  loadComparison: (clusterId: number) => Promise<void>
  resetComparisons: () => void
}

function without<T>(record: Record<number, T>, id: number): Record<number, T> {
  if (!(id in record)) return record
  const next = { ...record }
  delete next[id]
  return next
}

/**
 * Loads story comparisons. The saved copy shows at once and a fresh one
 * replaces it, because the request is cheap and never calls an AI model.
 */
export function useComparisons(offlineStore: OfflineStore): ComparisonsResult {
  const [comparisonsById, setComparisons] = useState<Record<number, ClusterComparison>>({})
  const [loadingComparisonIds, setLoading] = useState<Record<number, boolean>>({})
  const [comparisonErrorsById, setErrors] = useState<Record<number, string>>({})
  const inFlightRef = useRef(new Set<number>())
  // Signing out starts a new session, and late replies belong to the old one.
  const sessionRef = useRef(0)

  const loadComparison = useCallback(
    async (clusterId: number) => {
      if (inFlightRef.current.has(clusterId)) return
      const session = sessionRef.current
      const current = (): boolean => sessionRef.current === session
      inFlightRef.current.add(clusterId)
      setLoading((prev) => ({ ...prev, [clusterId]: true }))
      setErrors((prev) => without(prev, clusterId))
      try {
        const saved = await offlineStore.loadComparison(clusterId)
        if (saved && current()) {
          setComparisons((prev) => (prev[clusterId] ? prev : { ...prev, [clusterId]: saved }))
        }
        if (isBrowserOffline() || !current()) return
        const comparison = await apiClient.getClusterComparison(clusterId)
        if (!current()) return
        setComparisons((prev) => ({ ...prev, [clusterId]: comparison }))
        void offlineStore.saveComparison(comparison)
      } catch (err) {
        if (current() && !isBrowserOffline()) {
          setErrors((prev) => ({
            ...prev,
            [clusterId]: describeError(err, 'load the comparison'),
          }))
        }
      } finally {
        if (current()) {
          inFlightRef.current.delete(clusterId)
          setLoading((prev) => without(prev, clusterId))
        }
      }
    },
    [offlineStore],
  )

  const resetComparisons = useCallback(() => {
    sessionRef.current += 1
    inFlightRef.current.clear()
    setComparisons({})
    setLoading({})
    setErrors({})
  }, [])

  return {
    comparisonsById,
    loadingComparisonIds,
    comparisonErrorsById,
    loadComparison,
    resetComparisons,
  }
}
