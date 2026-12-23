import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '../api/client'
import type { ClusterComparison } from '../api/types'
import { createMemoryOfflineStore } from '../lib/offlineStore'
import { useComparisons } from './useComparisons'

function comparison(id: number, independent: number): ClusterComparison {
  return { cluster_id: id, status: 'none', independent_source_count: independent, groups: [] }
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('useComparisons', () => {
  it('refreshes every time and saves the result', async () => {
    const store = createMemoryOfflineStore()
    const get = vi
      .spyOn(apiClient, 'getClusterComparison')
      .mockResolvedValueOnce(comparison(7, 2))
      .mockResolvedValueOnce(comparison(7, 3))
    const { result } = renderHook(() => useComparisons(store))

    await act(() => result.current.loadComparison(7))
    expect(result.current.comparisonsById[7]?.independent_source_count).toBe(2)
    await act(() => result.current.loadComparison(7))
    expect(get).toHaveBeenCalledTimes(2)
    expect(result.current.comparisonsById[7]?.independent_source_count).toBe(3)
    expect(result.current.loadingComparisonIds).toEqual({})
    expect((await store.loadComparison(7))?.independent_source_count).toBe(3)
  })

  it('uses the saved copy offline without a request or an error', async () => {
    const store = createMemoryOfflineStore()
    await store.saveComparison(comparison(7, 2))
    vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(false)
    const get = vi.spyOn(apiClient, 'getClusterComparison')
    const { result } = renderHook(() => useComparisons(store))

    await act(() => result.current.loadComparison(7))
    await act(() => result.current.loadComparison(8))
    expect(get).not.toHaveBeenCalled()
    expect(result.current.comparisonsById).toEqual({ 7: comparison(7, 2) })
    expect(result.current.comparisonErrorsById).toEqual({})
  })

  it('reports a failed request and clears it on retry', async () => {
    vi.spyOn(apiClient, 'getClusterComparison')
      .mockRejectedValueOnce(new Error('boom'))
      .mockResolvedValueOnce(comparison(7, 2))
    const store = createMemoryOfflineStore()
    const { result } = renderHook(() => useComparisons(store))

    await act(() => result.current.loadComparison(7))
    expect(result.current.comparisonErrorsById[7]).toContain("Couldn't load the comparison")
    await act(() => result.current.loadComparison(7))
    expect(result.current.comparisonErrorsById).toEqual({})
  })

  it('drops a reply that arrives after signing out', async () => {
    let reply: (value: ClusterComparison) => void = () => {}
    vi.spyOn(apiClient, 'getClusterComparison').mockReturnValue(
      new Promise((resolve) => {
        reply = resolve
      }),
    )
    const store = createMemoryOfflineStore()
    const { result } = renderHook(() => useComparisons(store))

    let pending: Promise<void> = Promise.resolve()
    await act(async () => {
      pending = result.current.loadComparison(7)
      await Promise.resolve()
      await Promise.resolve()
    })
    act(() => result.current.resetComparisons())
    await act(async () => {
      reply(comparison(7, 2))
      await pending
    })
    expect(result.current.comparisonsById).toEqual({})
    expect(await store.loadComparison(7)).toBeNull()
  })
})
