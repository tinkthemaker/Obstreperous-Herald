import { useCallback, useEffect, useRef, useState } from 'react'
import type { JSX } from 'react'
import type { AISettings } from '../api/types'
import { PillGroup } from './PillGroup'
import { RetryRow } from './PreviousCoveragePanel'

export interface AiSettingsPaneProps {
  isOffline: boolean
  onLoad: () => Promise<AISettings>
  onSave: (patch: Partial<AISettings>) => Promise<AISettings>
}

const CHECK_OPTIONS = [
  { value: 'on', label: 'On' },
  { value: 'off', label: 'Off' },
] as const

const TEXT_LIMITS = [8000, 16000, 24000, 32000]

const boxClass =
  'rounded-lg border border-border-subtle bg-surface/60 px-3.5 py-3 text-[13px] leading-[1.45] text-muted'

function message(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback
}

/** Choices about AI features that are stored on the server. */
export function AiSettingsPane({ isOffline, onLoad, onSave }: AiSettingsPaneProps): JSX.Element {
  const [settings, setSettings] = useState<AISettings | null>(null)
  const [saving, setSaving] = useState(false)
  const [saved, setSaved] = useState(false)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [saveError, setSaveError] = useState<string | null>(null)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const load = useCallback(async () => {
    setLoadError(null)
    try {
      const loaded = await onLoad()
      if (mountedRef.current) setSettings(loaded)
    } catch (error) {
      if (mountedRef.current) setLoadError(message(error, 'Could not load AI settings.'))
    }
  }, [onLoad])

  const needsLoad = settings === null && !isOffline
  useEffect(() => {
    if (needsLoad) void load()
  }, [needsLoad, load])

  async function save(patch: Partial<AISettings>): Promise<void> {
    if (saving) return
    setSaving(true)
    setSaved(false)
    setSaveError(null)
    try {
      const updated = await onSave(patch)
      if (!mountedRef.current) return
      setSettings(updated)
      setSaved(true)
    } catch (error) {
      if (mountedRef.current) setSaveError(message(error, 'Could not save this setting.'))
    } finally {
      if (mountedRef.current) setSaving(false)
    }
  }

  // Another client may have stored a limit that is not one of the choices.
  const limits = settings
    ? [...new Set([...TEXT_LIMITS, settings.comparison_text_limit])].sort((a, b) => a - b)
    : TEXT_LIMITS

  return (
    <div className="mx-auto w-full max-w-2xl space-y-3.5 px-4 py-4 sm:px-5">
      <p className={boxClass}>
        These settings apply when you select <strong className="font-semibold">Compare facts</strong> on
        a story. Edition never compares sources with AI on its own.
      </p>
      {isOffline ? (
        <p role="status" className={boxClass}>
          Connect to the server to change AI settings.
        </p>
      ) : null}
      {needsLoad && !loadError ? (
        <p role="status" className="text-[13px] text-muted">Loading AI settings...</p>
      ) : null}
      {loadError ? <RetryRow error={loadError} onRetry={() => void load()} /> : null}
      {settings ? (
        <section aria-label="Comparing sources" className="divide-y divide-border-subtle rounded-xl border border-border bg-surface/40">
          <PillGroup
            label={'Check "only one reports" claims'}
            description="Asks the decision model whether another source also makes the claim. A comparison then takes 1 request to the summary model and up to 8 small ones to the decision model. Off uses 1 request and hides the section."
            value={settings.check_single_source ? 'on' : 'off'}
            options={CHECK_OPTIONS}
            disabled={isOffline}
            onChange={(value) => void save({ check_single_source: value === 'on' })}
          />
          <PillGroup
            label="Comparison text limit"
            description="How many characters of article text one comparison sends, shared equally between its sources. Lower it for a model with a small context window."
            value={String(settings.comparison_text_limit)}
            options={limits.map((limit) => ({
              value: String(limit),
              label: limit.toLocaleString('en-US'),
            }))}
            disabled={isOffline}
            onChange={(value) => void save({ comparison_text_limit: Number(value) })}
          />
        </section>
      ) : null}
      <p role="status" className="text-[13px] text-muted empty:hidden">
        {saving ? 'Saving...' : saved ? 'Saved' : ''}
      </p>
      {saveError ? <p role="alert" className="text-[13px] leading-[1.45] text-crimson">{saveError}</p> : null}
    </div>
  )
}
