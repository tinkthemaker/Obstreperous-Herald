import { useCallback, useRef, useState } from 'react'
import { ApiError, apiClient } from '../api/client'
import type { ClusterComparison } from '../api/types'
import type { OfflineStore } from '../lib/offlineStore'
import { describeError, isBrowserOffline, isGatewayError } from './helpers'

export interface ComparisonsResult {
  comparisonsById: Record<number, ClusterComparison>
  loadingComparisonIds: Record<number, boolean>
  comparisonErrorsById: Record<number, string>
  loadComparison: (clusterId: number) => Promise<void>
  generatingComparisonIds: Record<number, boolean>
  generateErrorsById: Record<number, string>
  generateComparison: (clusterId: number) => Promise<void>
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
 * When the server cannot be reached the copy on screen stays without complaint,
 * but an error from the server is always reported so it can be retried.
 */
export function useComparisons(offlineStore: OfflineStore): ComparisonsResult {
  const latestRef = useRef(new Map<number, ClusterComparison>())
  const [comparisonsById, setComparisons] = useState<Record<number, ClusterComparison>>({})
  const [loadingComparisonIds, setLoading] = useState<Record<number, boolean>>({})
  const [comparisonErrorsById, setErrors] = useState<Record<number, string>>({})
  const [generatingComparisonIds, setGenerating] = useState<Record<number, boolean>>({})
  const [generateErrorsById, setGenerateErrors] = useState<Record<number, string>>({})
  const generatingRef = useRef(new Set<number>())
  /** Counts finished generations, so an older reply cannot replace one. */
  const generatedRef = useRef(new Map<number, number>())
  /**
   * Attempts that failed, with when the comparison they were to replace was
   * made. After a lost connection the server may still finish.
   */
  const failedRef = useRef(new Map<number, { replaces: string | null; lost: boolean }>())
  const inFlightRef = useRef(new Set<number>())
  /** Asked for again while loading, because the story or connection changed. */
  const repeatRef = useRef(new Set<number>())
  const shownRef = useRef(new Set<number>())
  // Signing out starts a new session, and late replies belong to the old one.
  const sessionRef = useRef(0)

  const show = useCallback((comparison: ClusterComparison) => {
    const clusterId = comparison.cluster_id
    latestRef.current.set(clusterId, comparison)
    shownRef.current.add(clusterId)
    setComparisons((prev) => ({ ...prev, [clusterId]: comparison }))
    const failed = failedRef.current.get(clusterId)
    if (failed && failed.replaces !== (comparison.generated_at ?? null)) {
      failedRef.current.delete(clusterId)
      setGenerateErrors((prev) => without(prev, clusterId))
    }
  }, [])

  const loadComparison = useCallback(
    async (clusterId: number) => {
      if (inFlightRef.current.has(clusterId)) {
        repeatRef.current.add(clusterId)
        return
      }
      const session = sessionRef.current
      const current = (): boolean => sessionRef.current === session
      inFlightRef.current.add(clusterId)
      setLoading((prev) => ({ ...prev, [clusterId]: true }))
      try {
        const saved = await offlineStore.loadComparison(clusterId)
        if (saved && current() && !latestRef.current.has(clusterId)) show(saved)
        if (!current()) return
        do {
          repeatRef.current.delete(clusterId)
          setErrors((prev) => without(prev, clusterId))
          if (isBrowserOffline()) return
          try {
            const generated = generatedRef.current.get(clusterId)
            const comparison = await apiClient.getClusterComparison(clusterId)
            if (!current()) return
            if (generatedRef.current.get(clusterId) !== generated) continue
            show(comparison)
            void offlineStore.saveComparison(comparison)
          } catch (err) {
            if (!current()) return
            const answered = err instanceof ApiError
            if (isBrowserOffline() || (!answered && shownRef.current.has(clusterId))) continue
            setErrors((prev) => ({
              ...prev,
              [clusterId]: describeError(err, 'load the comparison'),
            }))
          }
        } while (repeatRef.current.has(clusterId))
      } finally {
        if (current()) {
          inFlightRef.current.delete(clusterId)
          setLoading((prev) => without(prev, clusterId))
        }
      }
    },
    [offlineStore, show],
  )

  const generateComparison = useCallback(
    async (clusterId: number) => {
      if (generatingRef.current.has(clusterId)) return
      const session = sessionRef.current
      const current = (): boolean => sessionRef.current === session
      generatingRef.current.add(clusterId)
      setGenerating((prev) => ({ ...prev, [clusterId]: true }))
      setGenerateErrors((prev) => without(prev, clusterId))
      const failed = failedRef.current.get(clusterId)
      const replaces = failed
        ? failed.replaces
        : (latestRef.current.get(clusterId)?.generated_at ?? null)
      try {
        // Do not pay twice for a comparison that finished after all.
        let comparison = failed?.lost ? await apiClient.getClusterComparison(clusterId) : null
        if (!current()) return
        if (!comparison || (comparison.generated_at ?? null) === replaces) {
          comparison = await apiClient.generateClusterComparison(clusterId)
          if (!current()) return
        }
        failedRef.current.delete(clusterId)
        generatedRef.current.set(clusterId, (generatedRef.current.get(clusterId) ?? 0) + 1)
        show(comparison)
        void offlineStore.saveComparison(comparison)
      } catch (err) {
        if (!current()) return
        const answered = err instanceof ApiError && !isGatewayError(err)
        failedRef.current.set(clusterId, { replaces, lost: !answered })
        setGenerateErrors((prev) => ({
          ...prev,
          [clusterId]: answered
            ? describeError(err, 'compare these sources')
            : 'The connection was lost, but the server may still finish this comparison. Try again in a moment.',
        }))
        if (!answered) void loadComparison(clusterId)
      } finally {
        if (current()) {
          generatingRef.current.delete(clusterId)
          setGenerating((prev) => without(prev, clusterId))
        }
      }
    },
    [offlineStore, loadComparison, show],
  )

  const resetComparisons = useCallback(() => {
    sessionRef.current += 1
    inFlightRef.current.clear()
    repeatRef.current.clear()
    shownRef.current.clear()
    generatingRef.current.clear()
    generatedRef.current.clear()
    failedRef.current.clear()
    latestRef.current.clear()
    setGenerating({})
    setGenerateErrors({})
    setComparisons({})
    setLoading({})
    setErrors({})
  }, [])

  return {
    comparisonsById,
    loadingComparisonIds,
    comparisonErrorsById,
    loadComparison,
    generatingComparisonIds,
    generateErrorsById,
    generateComparison,
    resetComparisons,
  }
}
