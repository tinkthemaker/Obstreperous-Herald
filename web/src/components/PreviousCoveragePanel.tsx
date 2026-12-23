import type { JSX } from 'react'
import type { PreviousCoverage, PreviousCoverageItem } from '../api/types'
import { formatAge } from '../lib/format'
import { safeExternalUrl } from '../lib/url'
import { IconExternal } from './Icons'

export interface PreviousCoveragePanelProps {
  coverage: PreviousCoverage | null
  loading: boolean
  error: string | null
  onRetry: () => void
}

const MONTH_YEAR = new Intl.DateTimeFormat('en-US', {
  month: 'short',
  year: 'numeric',
  timeZone: 'UTC',
})

/**
 * Prior coverage reads as relative time while it still feels recent and as a
 * calendar month once it becomes archive material.
 */
export function coverageDateLabel(publishedAt: string): string {
  const timestamp = new Date(publishedAt).getTime()
  if (Number.isNaN(timestamp)) return ''
  const elapsedDays = Math.floor(
    Math.max(0, Date.now() - timestamp) / 86_400_000,
  )
  if (elapsedDays < 60) {
    const age = formatAge(publishedAt)
    return age === 'now' ? 'now' : `${age} ago`
  }
  return MONTH_YEAR.format(new Date(timestamp))
}

function readDotClass(isRead: boolean): string {
  return isRead
    ? 'absolute -left-5 top-1.5 h-2 w-2 rounded-full border border-subtle/60 bg-canvas'
    : 'absolute -left-5 top-1.5 h-2 w-2 rounded-full bg-cobalt'
}

function coverageRowKey(item: PreviousCoverageItem): string {
  return `${item.kind}:${item.id}:${item.article_id}`
}

function CoverageRow({ item }: { item: PreviousCoverageItem }): JSX.Element {
  const safeUrl = safeExternalUrl(item.url)
  const dateLabel = coverageDateLabel(item.published_at)
  const sourceLabel =
    item.kind === 'cluster' && item.source_count > 1
      ? `${item.source_count} sources`
      : null

  return (
    <li
      data-read={item.is_read ? 'true' : undefined}
      className="relative min-w-0 break-words"
    >
      <span aria-hidden="true" className={readDotClass(item.is_read)} />
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px] text-subtle">
        <span className="min-w-0 truncate font-medium text-muted">
          {item.feed_title}
        </span>
        {sourceLabel ? <span className="shrink-0">{sourceLabel}</span> : null}
        {dateLabel ? (
          <time
            dateTime={item.published_at}
            className="shrink-0 tabular-nums"
          >
            {dateLabel}
          </time>
        ) : null}
        <span className="sr-only">{item.is_read ? 'Read' : 'Unread'}</span>
      </div>
      <div className="mt-0.5 min-w-0 text-[14px] font-medium leading-[1.4]">
        {safeUrl ? (
          <a
            href={safeUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex min-w-0 items-start gap-1 text-ink transition-colors duration-150 hover:text-cobalt hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cobalt"
          >
            <span className="min-w-0 break-words">{item.headline}</span>
            <IconExternal className="mt-0.5 h-3 w-3 shrink-0 text-subtle" />
          </a>
        ) : (
          <span className="break-words text-prose">{item.headline}</span>
        )}
      </div>
      {item.snippet ? (
        <p className="mt-1 line-clamp-3 text-[13px] leading-[1.55] text-muted">
          {item.snippet}
        </p>
      ) : null}
    </li>
  )
}

export function RetryRow({
  error,
  onRetry,
}: {
  error: string
  onRetry: () => void
}): JSX.Element {
  return (
    <div
      role="alert"
      className="flex flex-wrap items-center gap-2 text-[13px] text-crimson"
    >
      <span className="min-w-0">{error}</span>
      <button
        type="button"
        onClick={onRetry}
        className="rounded-full border border-border bg-canvas px-2.5 py-1 text-[13px] font-medium text-prose transition-colors duration-150 hover:bg-surface-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cobalt"
      >
        Retry
      </button>
    </div>
  )
}

export function PreviousCoveragePanel({
  coverage,
  loading,
  error,
  onRetry,
}: PreviousCoveragePanelProps): JSX.Element {
  const items = coverage?.items ?? []
  const coveragePct = coverage?.embedded_coverage_pct ?? 100

  return (
    <section
      role="region"
      aria-label="Previous coverage"
      className="mt-3 min-w-0 rounded-lg border border-border-subtle bg-surface/50 px-3.5 py-3"
    >
      {loading && !coverage ? (
        <p role="status" className="text-[13px] text-subtle">
          Loading previous coverage...
        </p>
      ) : error && !coverage ? (
        <RetryRow error={error} onRetry={onRetry} />
      ) : (
        <>
          <div className="flex flex-wrap items-center justify-between gap-2">
            {items.length === 0 ? (
              <p className="text-[13px] text-subtle">
                No earlier coverage found
              </p>
            ) : (
              <h3 className="text-[12px] font-semibold uppercase tracking-[0.08em] text-subtle">
                Earlier coverage
              </h3>
            )}
            {coveragePct < 100 ? (
              <p className="text-[12px] tabular-nums text-subtle">
                {`Archive index ${coveragePct}% complete`}
              </p>
            ) : null}
          </div>
          {items.length > 0 ? (
            <ol className="mt-3 space-y-3 border-l border-border pl-4">
              {items.map((item) => (
                <CoverageRow key={coverageRowKey(item)} item={item} />
              ))}
            </ol>
          ) : null}
          {error ? <RetryRow error={error} onRetry={onRetry} /> : null}
          {loading ? (
            <p role="status" className="mt-2 text-[13px] text-subtle">
              Refreshing coverage...
            </p>
          ) : null}
        </>
      )}
    </section>
  )
}
