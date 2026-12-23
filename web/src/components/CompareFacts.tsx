import { useId, useLayoutEffect, useRef, useState } from 'react'
import type { JSX, ReactNode, RefObject } from 'react'
import type {
  Article,
  ClusterComparison,
  ComparisonResult,
  ComparisonStatement,
} from '../api/types'
import { sourceName, supportedByArticles } from '../lib/comparison'
import { IconChevron } from './Icons'
import { RetryRow } from './PreviousCoveragePanel'

export interface CompareFactsProps {
  comparison: ClusterComparison
  articles: Article[]
  generating: boolean
  error: string | null
  offline: boolean
  onGenerate: () => void
  onShowSource: (articleId: number) => void
}

const focusClass =
  'focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cobalt'

export const compareHeadingClass =
  'text-[12px] font-semibold uppercase tracking-[0.08em] text-subtle'

function GenerateButton({
  label,
  generating,
  offline,
  describedBy,
  fallbackFocusRef,
  onGenerate,
}: {
  label: string
  generating: boolean
  offline: boolean
  describedBy?: string
  fallbackFocusRef: RefObject<HTMLElement | null>
  onGenerate: () => void
}): JSX.Element {
  const ref = useRef<HTMLButtonElement>(null)

  // The result replaces this button, so focus moves to the result with it.
  useLayoutEffect(() => {
    const button = ref.current
    return () => {
      if (button !== null && button === document.activeElement) {
        fallbackFocusRef.current?.focus({ preventScroll: true })
      }
    }
  }, [fallbackFocusRef])

  const unavailable = generating || offline
  return (
    <button
      ref={ref}
      type="button"
      // Not "disabled", which would drop focus while the reader waits.
      aria-disabled={unavailable}
      aria-describedby={describedBy}
      onClick={() => {
        if (!unavailable) onGenerate()
      }}
      className={`inline-flex min-h-[44px] items-center rounded-full border border-border bg-canvas px-3.5 text-[13px] font-medium text-prose transition-colors duration-150 sm:min-h-[34px] ${focusClass} ${
        unavailable ? 'cursor-not-allowed opacity-60' : 'hover:bg-surface-hover hover:text-ink'
      }`}
    >
      {label}
    </button>
  )
}

/** A claim, its sources, and on request the passages it rests on. */
function Statement({
  statement,
  articles,
  onShowSource,
}: {
  statement: ComparisonStatement
  articles: ReadonlyMap<number, Article>
  onShowSource: (articleId: number) => void
}): JSX.Element {
  const [open, setOpen] = useState(false)
  const quotesId = useId()
  const evidence = statement.evidence.flatMap(({ article_id, quote }) => {
    const article = articles.get(article_id)
    return article ? [{ article, quote }] : []
  })
  return (
    <li className="min-w-0 py-1.5">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={open ? quotesId : undefined}
        onClick={() => setOpen((value) => !value)}
        className={`flex min-h-[44px] w-full min-w-0 items-start gap-1.5 rounded py-2 text-left text-[14px] leading-[1.45] text-ink transition-colors duration-150 hover:text-cobalt sm:min-h-0 sm:py-0.5 ${focusClass}`}
      >
        <IconChevron open={open} className="mt-1 h-3 w-3 shrink-0 text-subtle" />
        <span className="min-w-0 break-words">{statement.text}</span>
        <span className="sr-only">
          {evidence.length === 1 ? '(supporting quote)' : '(supporting quotes)'}
        </span>
      </button>
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 pl-[18px] text-[13px]">
        {evidence.map(({ article }) => (
          <button
            key={article.id}
            type="button"
            onClick={() => onShowSource(article.id)}
            className={`min-h-[44px] min-w-[44px] break-words rounded text-left font-medium text-muted transition-colors duration-150 hover:text-cobalt hover:underline sm:min-h-[26px] sm:min-w-0 ${focusClass}`}
          >
            {sourceName(article)}
          </button>
        ))}
      </div>
      {open ? (
        <ul id={quotesId} className="mb-1 ml-[18px] space-y-1.5 border-l-2 border-border pl-3">
          {evidence.map(({ article, quote }) => (
            <li key={article.id} className="min-w-0 break-words text-[13px] leading-[1.5] text-prose">
              <q>{quote}</q> <span className="text-subtle">{sourceName(article)}</span>
            </li>
          ))}
        </ul>
      ) : null}
    </li>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }): JSX.Element {
  const headingId = useId()
  return (
    <section aria-labelledby={headingId} className="mt-3 min-w-0">
      <h4 id={headingId} className={compareHeadingClass}>
        {title}
      </h4>
      {children}
    </section>
  )
}

function Results({
  result,
  articles,
  onShowSource,
}: {
  result: ComparisonResult
  articles: Article[]
  onShowSource: (articleId: number) => void
}): JSX.Element {
  const byId = new Map(articles.map((article) => [article.id, article]))
  const list = (statements: ComparisonStatement[]): JSX.Element => (
    <ul className="mt-0.5 divide-y divide-border-subtle">
      {statements.map((statement, index) => (
        <Statement
          key={`${index}:${statement.text}`}
          statement={statement}
          articles={byId}
          onShowSource={onShowSource}
        />
      ))}
    </ul>
  )
  const { result: supported, incomplete } = supportedByArticles(result, articles)
  const { shared, single_source: single, conflicts } = supported
  if (!incomplete && shared.length + single.length + conflicts.length === 0) {
    return (
      <p className="mt-3 text-[13px] text-prose">
        No clear differences found in the text available.
      </p>
    )
  }
  return (
    <>
      {shared.length > 0 ? <Section title="All or most report">{list(shared)}</Section> : null}
      {single.length > 0 ? <Section title="Only one reports">{list(single)}</Section> : null}
      {conflicts.length > 0 ? (
        <Section title="Sources disagree">
          {conflicts.map((conflict, index) => (
            <div key={`${index}:${conflict.subject}`} className="mt-1.5 min-w-0">
              <h5 className="break-words text-[13px] font-semibold text-prose">
                {conflict.subject}
              </h5>
              {list(conflict.positions)}
            </div>
          ))}
        </Section>
      ) : null}
      {incomplete ? (
        <p className="mt-3 text-[13px] text-prose">
          Some of this comparison is about articles that are not loaded here yet. Refresh to see
          all of it.
        </p>
      ) : null}
    </>
  )
}

function outdatedNote(newSources: number): string {
  if (newSources === 0) return 'The sources, settings or Edition itself have changed since this comparison.'
  return `${newSources} new ${newSources === 1 ? 'source' : 'sources'} since this comparison.`
}

/** The AI comparison of a story's facts, and the controls that ask for one. */
export function CompareFacts({
  comparison,
  articles,
  generating,
  error,
  offline,
  onGenerate,
  onShowSource,
}: CompareFactsProps): JSX.Element | null {
  const regionRef = useRef<HTMLDivElement>(null)
  const offlineNoteId = useId()
  const [asked, setAsked] = useState(generating)
  if (generating && !asked) setAsked(true)

  const result = comparison.comparison ?? null
  const available = comparison.ai_available === true
  if (!available && !result) {
    // A copy saved by an earlier version does not say.
    return comparison.ai_available === false ? (
      <p className="mt-3 text-[12px] text-subtle">
        Comparing facts needs AI, which is not set up on this server.
      </p>
    ) : null
  }

  const outdated = comparison.status === 'outdated'
  const unchecked = comparison.single_source_skipped === 'unavailable'
  const action = !result ? 'Compare facts' : outdated ? 'Update' : unchecked ? 'Try again' : null
  let note: string | null = null
  if (result && outdated) note = outdatedNote(comparison.new_source_count ?? 0)
  else if (result && unchecked) {
    note =
      'Edition could not check which facts only one source reports, so that section is left out.'
  }

  return (
    <div ref={regionRef} tabIndex={-1} role="group" aria-label="Compared facts" className="min-w-0 outline-none">
      {result ? (
        <Results result={result} articles={articles} onShowSource={onShowSource} />
      ) : null}
      {result && comparison.single_source_skipped === 'off' ? (
        <p className="mt-3 text-[12px] text-subtle">
          Facts that only one source reports are turned off in Settings.
        </p>
      ) : null}
      {note ? <p className="mt-3 text-[13px] text-prose">{note}</p> : null}
      <p
        role="status"
        className={generating ? 'mt-3 text-[13px] text-muted' : 'sr-only'}
      >
        {generating
          ? 'Comparing what each source reports. This can take up to 3 minutes.'
          : asked && !error
            ? 'Comparison finished.'
            : ''}
      </p>
      {available && error && !generating && !offline ? (
        <div className="mt-3">
          <RetryRow
            error={error}
            onRetry={() => {
              // The retry button goes away while the request runs.
              regionRef.current?.focus({ preventScroll: true })
              onGenerate()
            }}
          />
        </div>
      ) : available && action ? (
        <div className="mt-3 flex flex-wrap items-center gap-x-3 gap-y-1">
          <GenerateButton
            label={action}
            generating={generating}
            offline={offline}
            describedBy={offline ? offlineNoteId : undefined}
            fallbackFocusRef={regionRef}
            onGenerate={onGenerate}
          />
          {offline ? (
            <span id={offlineNoteId} className="text-[12px] text-subtle">
              Connect to the server to compare facts.
            </span>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}
