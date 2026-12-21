import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type Dispatch,
  type MutableRefObject,
  type SetStateAction,
} from 'react'
import { apiClient } from '../api/client'
import type {
  CoverageKind,
  Edition,
  EditionSummary,
  LatestEditionResponse,
  PreviousCoverage,
  StoryVoicesSummary,
  StreamItem,
} from '../api/types'
import type { OfflineStore } from '../lib/offlineStore'
import {
  clampZero,
  coverageCacheKey,
  describeError,
  isBrowserOffline,
} from './helpers'
import type { MutedAccountVoiceBackup, StoreSnapshot } from './types'

const EDITION_POLL_INTERVAL_MS = 4000

export interface UseEditionActionsParams {
  offlineStore: OfflineStore
  isAuthenticated: boolean
  itemsRef: MutableRefObject<StreamItem[]>
  setItems: Dispatch<SetStateAction<StreamItem[]>>
  setError: Dispatch<SetStateAction<string | null>>
  captureSnapshot: () => StoreSnapshot
  restoreSnapshot: (snapshot: StoreSnapshot) => void
  refreshRef: MutableRefObject<(() => Promise<void>) | null>
}

export interface EditionActionsResult {
  edition: Edition | null
  setEdition: Dispatch<SetStateAction<Edition | null>>
  editionRef: MutableRefObject<Edition | null>
  editionList: EditionSummary[]
  selectedEditionId: number | null
  editionLoading: boolean
  editionGenerating: boolean
  aiEnabled: boolean
  previousCoverageByKey: Record<string, PreviousCoverage>
  loadingCoverageKeys: Record<string, boolean>
  coverageErrorsByKey: Record<string, string>
  applyLatestEdition: (latest: LatestEditionResponse) => void
  selectEdition: (id: number | null) => Promise<void>
  refreshEdition: () => Promise<void>
  loadPreviousCoverage: (
    kind: CoverageKind,
    id: number,
    refresh?: boolean,
  ) => Promise<void>
  loadStoryVoices: (
    kind: 'cluster' | 'article',
    id: number,
    refresh?: boolean,
  ) => Promise<StoryVoicesSummary>
  muteSocialAccount: (accountId: number) => Promise<boolean>
  unmuteSocialAccount: (accountId: number) => Promise<boolean>
  clearVisibleMutedVoices: (items: StreamItem[]) => void
  resetEditionState: () => void
}

export function useEditionActions({
  offlineStore,
  isAuthenticated,
  itemsRef,
  setItems,
  setError,
  captureSnapshot,
  restoreSnapshot,
  refreshRef,
}: UseEditionActionsParams): EditionActionsResult {
  const [edition, setEdition] = useState<Edition | null>(null)
  const [editionList, setEditionList] = useState<EditionSummary[]>([])
  const [selectedEditionId, setSelectedEditionId] = useState<number | null>(null)
  const [editionLoading, setEditionLoading] = useState(false)
  const [editionGenerating, setEditionGenerating] = useState(false)
  const [aiEnabled, setAiEnabled] = useState(false)
  const [previousCoverageByKey, setPreviousCoverageByKey] = useState<
    Record<string, PreviousCoverage>
  >({})
  const [loadingCoverageKeys, setLoadingCoverageKeys] = useState<
    Record<string, boolean>
  >({})
  const [coverageErrorsByKey, setCoverageErrorsByKey] = useState<
    Record<string, string>
  >({})

  const editionRef = useRef<Edition | null>(edition)
  const latestEditionRef = useRef<Edition | null>(null)
  const selectedEditionIdRef = useRef<number | null>(selectedEditionId)
  const previousCoverageRef = useRef(previousCoverageByKey)
  const loadingCoverageRef = useRef(new Set<string>())
  const mutedAccountVoicesRef = useRef(new Map<number, Map<string, MutedAccountVoiceBackup>>())

  editionRef.current = edition
  previousCoverageRef.current = previousCoverageByKey

  const applyLatestEdition = useCallback(
    (latest: LatestEditionResponse) => {
      setAiEnabled(latest.ai_enabled)
      if (latest.edition) {
        latestEditionRef.current = latest.edition
        if (selectedEditionIdRef.current === null) {
          setEdition(latest.edition)
        }
        void offlineStore.saveLatestEdition(latest.edition)
      }
      setEditionGenerating(latest.generating)
    },
    [offlineStore],
  )

  const loadEditionDirectory = useCallback(async () => {
    if (isBrowserOffline()) {
      return
    }
    setEditionLoading(true)
    try {
      const [latestResult, listResult] = await Promise.allSettled([
        apiClient.getLatestEdition(),
        apiClient.listEditions(),
      ])
      if (latestResult.status === 'fulfilled') {
        applyLatestEdition(latestResult.value)
      }
      if (listResult.status === 'fulfilled') {
        setEditionList(listResult.value)
      }
    } finally {
      setEditionLoading(false)
    }
  }, [applyLatestEdition])

  // Render the cached edition immediately so an offline cold boot never
  // flashes the building state while IndexedDB is still opening.
  useEffect(() => {
    let cancelled = false
    void offlineStore.loadLatestEdition().then((cached) => {
      if (cancelled || !cached) {
        return
      }
      latestEditionRef.current = cached
      setEdition((current) => current ?? cached)
    })
    return () => {
      cancelled = true
    }
  }, [offlineStore])

  useEffect(() => {
    if (!isAuthenticated) {
      return
    }
    void loadEditionDirectory()
  }, [isAuthenticated, loadEditionDirectory])

  useEffect(() => {
    if (!editionGenerating) {
      return
    }
    const baselineId = latestEditionRef.current?.id ?? null
    let cancelled = false
    let timer: ReturnType<typeof setTimeout> | null = null

    const poll = async () => {
      try {
        const latest = await apiClient.getLatestEdition()
        if (cancelled) {
          return
        }
        applyLatestEdition(latest)
        const advanced =
          latest.edition !== null && latest.edition.id !== baselineId
        if (advanced || !latest.generating) {
          setEditionGenerating(false)
          return
        }
        timer = setTimeout(() => {
          void poll()
        }, EDITION_POLL_INTERVAL_MS)
      } catch {
        if (!cancelled) {
          timer = setTimeout(() => {
            void poll()
          }, EDITION_POLL_INTERVAL_MS)
        }
      }
    }

    timer = setTimeout(() => {
      void poll()
    }, EDITION_POLL_INTERVAL_MS)
    return () => {
      cancelled = true
      if (timer !== null) {
        clearTimeout(timer)
      }
    }
  }, [applyLatestEdition, editionGenerating])

  const selectEdition = useCallback(async (id: number | null) => {
    selectedEditionIdRef.current = id
    setSelectedEditionId(id)
    if (id === null) {
      const latest = latestEditionRef.current
      if (latest) {
        setEdition(latest)
      }
      return
    }
    if (editionRef.current?.id === id) {
      return
    }
    setEditionLoading(true)
    try {
      const chosen = await apiClient.getEdition(id)
      if (selectedEditionIdRef.current === id) {
        setEdition(chosen)
        editionRef.current = chosen
      }
    } catch (err) {
      setError(describeError(err, 'load the edition'))
    } finally {
      setEditionLoading(false)
    }
  }, [setError])

  const refreshEdition = useCallback(async () => {
    if (isBrowserOffline()) {
      return
    }
    try {
      await apiClient.refreshEdition()
      setEditionGenerating(true)
    } catch (err) {
      setError(describeError(err, 'refresh the edition'))
    }
  }, [setError])

  const loadPreviousCoverage = useCallback(
    async (kind: CoverageKind, id: number, refresh = false) => {
      const key = coverageCacheKey(kind, id)
      if (loadingCoverageRef.current.has(key)) {
        return
      }
      if (!refresh && previousCoverageRef.current[key]) {
        return
      }

      loadingCoverageRef.current.add(key)
      setLoadingCoverageKeys((prev) => ({ ...prev, [key]: true }))
      setCoverageErrorsByKey((prev) => {
        if (!(key in prev)) {
          return prev
        }
        const next = { ...prev }
        delete next[key]
        return next
      })

      try {
        if (!refresh) {
          const cached = await offlineStore.loadPreviousCoverage(key)
          if (cached) {
            previousCoverageRef.current = {
              ...previousCoverageRef.current,
              [key]: cached,
            }
            setPreviousCoverageByKey((prev) => ({ ...prev, [key]: cached }))
            return
          }
        }
        const coverage =
          kind === 'cluster'
            ? await apiClient.getClusterPreviousCoverage(id, refresh)
            : await apiClient.getArticlePreviousCoverage(id, refresh)
        previousCoverageRef.current = {
          ...previousCoverageRef.current,
          [key]: coverage,
        }
        setPreviousCoverageByKey((prev) => ({ ...prev, [key]: coverage }))
        void offlineStore.savePreviousCoverage(key, coverage)
      } catch (err) {
        const cached = refresh
          ? null
          : await offlineStore.loadPreviousCoverage(key)
        if (cached) {
          previousCoverageRef.current = {
            ...previousCoverageRef.current,
            [key]: cached,
          }
          setPreviousCoverageByKey((prev) => ({ ...prev, [key]: cached }))
          return
        }
        setCoverageErrorsByKey((prev) => ({
          ...prev,
          [key]: describeError(err, 'load previous coverage'),
        }))
      } finally {
        loadingCoverageRef.current.delete(key)
        setLoadingCoverageKeys((prev) => {
          if (!(key in prev)) {
            return prev
          }
          const next = { ...prev }
          delete next[key]
          return next
        })
      }
    },
    [offlineStore],
  )

  const loadStoryVoices = useCallback(
    async (kind: 'cluster' | 'article', id: number, refresh = false): Promise<StoryVoicesSummary> => {
      const summary = await apiClient.getStoryVoices(kind, id, refresh)
      setItems((prev) => prev.map((item) => (item.kind === kind && item.id === id ? { ...item, voices: summary } : item)))
      return summary
    },
    [setItems],
  )

  const muteSocialAccount = useCallback(
    async (accountId: number): Promise<boolean> => {
      const snapshot = captureSnapshot()
      setError(null)
      const perItem = new Map<string, MutedAccountVoiceBackup>()
      const nextItems = itemsRef.current.map((item) => {
        const { voices } = item
        if (!voices) return item
        const inline = voices.inline_voices ?? []
        const also = voices.also_voices ?? []
        const removedInline = inline.filter((v) => v.account_id === accountId)
        const removedAlso = also.filter((v) => v.account_id === accountId)
        if (removedInline.length === 0 && removedAlso.length === 0) return item
        const followedDelta = [...removedInline, ...removedAlso].some((v) => v.is_followed) ? 1 : 0
        perItem.set(`${item.kind}:${item.id}`, { inline: removedInline, also: removedAlso, inlineIndex: inline.findIndex((v) => v.account_id === accountId), alsoIndex: also.findIndex((v) => v.account_id === accountId), followedDelta })
        return { ...item, voices: { ...voices, total_voices: clampZero(voices.total_voices - 1), followed_count: clampZero(voices.followed_count - followedDelta), inline_voices: inline.filter((v) => v.account_id !== accountId), also_voices: also.filter((v) => v.account_id !== accountId) } }
      })
      if (perItem.size > 0) mutedAccountVoicesRef.current.set(accountId, perItem)
      itemsRef.current = nextItems
      setItems(nextItems)
      try {
        await apiClient.setSocialAccountMuted(accountId, true)
        return true
      } catch (err) {
        mutedAccountVoicesRef.current.delete(accountId)
        restoreSnapshot(snapshot)
        setError(describeError(err, 'mute Bluesky account'))
        return false
      }
    },
    [captureSnapshot, itemsRef, restoreSnapshot, setError, setItems],
  )

  const unmuteSocialAccount = useCallback(
    async (accountId: number): Promise<boolean> => {
      const snapshot = captureSnapshot()
      const savedByKey = mutedAccountVoicesRef.current.get(accountId)
      setError(null)
      let restoredAny = false
      if (savedByKey && savedByKey.size > 0) {
        const nextItems = itemsRef.current.map((item) => {
          const backup = savedByKey.get(`${item.kind}:${item.id}`)
          if (!backup || !item.voices) return item
          restoredAny = true
          const inline = [...(item.voices.inline_voices ?? [])], also = [...(item.voices.also_voices ?? [])]
          const seenInline = new Set(inline.map((v) => v.post_id)), seenAlso = new Set(also.map((v) => v.account_id))
          inline.splice(backup.inlineIndex >= 0 ? Math.min(backup.inlineIndex, inline.length) : inline.length, 0, ...backup.inline.filter((v) => !seenInline.has(v.post_id)))
          also.splice(backup.alsoIndex >= 0 ? Math.min(backup.alsoIndex, also.length) : also.length, 0, ...backup.also.filter((v) => !seenAlso.has(v.account_id)))
          return { ...item, voices: { ...item.voices, total_voices: item.voices.total_voices + 1, followed_count: item.voices.followed_count + backup.followedDelta, inline_voices: inline, also_voices: also } }
        })
        if (restoredAny) {
          mutedAccountVoicesRef.current.delete(accountId)
          itemsRef.current = nextItems
          setItems(nextItems)
        }
      }
      try {
        await apiClient.setSocialAccountMuted(accountId, false)
        mutedAccountVoicesRef.current.delete(accountId)
        if (!restoredAny) await refreshRef.current?.()
        return true
      } catch (err) {
        if (restoredAny && savedByKey) mutedAccountVoicesRef.current.set(accountId, savedByKey)
        restoreSnapshot(snapshot)
        setError(describeError(err, 'unmute social account'))
        return false
      }
    },
    [captureSnapshot, itemsRef, refreshRef, restoreSnapshot, setError, setItems],
  )

  const clearVisibleMutedVoices = useCallback((items: StreamItem[]) => {
    if (mutedAccountVoicesRef.current.size === 0) {
      return
    }
    for (const item of items) {
      for (const v of [...(item.voices?.inline_voices ?? []), ...(item.voices?.also_voices ?? [])]) {
        mutedAccountVoicesRef.current.delete(v.account_id)
      }
    }
  }, [])

  const resetEditionState = useCallback(() => {
    latestEditionRef.current = null
    selectedEditionIdRef.current = null
    previousCoverageRef.current = {}
    loadingCoverageRef.current.clear()
    mutedAccountVoicesRef.current.clear()
    setEdition(null)
    setEditionList([])
    setSelectedEditionId(null)
    setEditionGenerating(false)
    setEditionLoading(false)
    setAiEnabled(false)
    setPreviousCoverageByKey({})
    setLoadingCoverageKeys({})
    setCoverageErrorsByKey({})
  }, [])

  return {
    edition,
    setEdition,
    editionRef,
    editionList,
    selectedEditionId,
    editionLoading,
    editionGenerating,
    aiEnabled,
    previousCoverageByKey,
    loadingCoverageKeys,
    coverageErrorsByKey,
    applyLatestEdition,
    selectEdition,
    refreshEdition,
    loadPreviousCoverage,
    loadStoryVoices,
    muteSocialAccount,
    unmuteSocialAccount,
    clearVisibleMutedVoices,
    resetEditionState,
  }
}
