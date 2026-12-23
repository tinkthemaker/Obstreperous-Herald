import { useId, useLayoutEffect, useRef } from 'react'
import type { JSX, RefObject } from 'react'
import type { Article, ClusterComparison, StreamItem } from '../api/types'
import { coversSameArticles, headlineGroups, sourceName, textBasisNote } from '../lib/comparison'
import type { HeadlineGroup, HeadlineGroups } from '../lib/comparison'
import { formatAge } from '../lib/format'
import { CompareFacts, compareHeadingClass } from './CompareFacts'
import { RetryRow } from './PreviousCoveragePanel'

/** What the reader's story cards need to show and control comparisons. */
export interface StoryCompare {
  openIds: ReadonlySet<number>
  byId: Record<number, ClusterComparison>
  loadingIds: Record<number, boolean>
  errorsById: Record<number, string>
  offline: boolean
  onToggle: (clusterId: number) => void
  onRetry: (clusterId: number) => void
  generatingIds: Record<number, boolean>
  generateErrorsById: Record<number, string>
  onGenerate: (clusterId: number) => void
  onShowSource: (itemIndex: number, articleId: number) => void
}

export interface ComparePanelProps {
  item: StreamItem
  comparison: ClusterComparison | null
  loading: boolean
  error: string | null
  offline: boolean
  /** Gets focus back when the panel closes while focus is inside it. */
  buttonRef: RefObject<HTMLButtonElement | null>
  onRetry: () => void
  generating: boolean
  generateError: string | null
  onGenerate: () => void
  onShowSource: (articleId: number) => void
}

const linkClass =
  'min-w-0 rounded text-left transition-colors duration-150 hover:text-cobalt hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cobalt'

function RelatedArticles({
  label,
  articles,
  describe,
  onShowSource,
}: {
  label: string
  articles: Article[]
  describe: (article: Article) => string
  onShowSource: (articleId: number) => void
}): JSX.Element | null {
  if (articles.length === 0) return null
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-3 text-[13px] text-subtle">
      <span className="shrink-0">{label}:</span>
      {articles.map((article) => (
        <button
          key={article.id}
          type="button"
          onClick={() => onShowSource(article.id)}
          className={`${linkClass} min-h-[44px] min-w-[44px] break-words font-medium text-muted sm:min-h-[26px] sm:min-w-0`}
        >
          {describe(article)}
        </button>
      ))}
    </div>
  )
}

function HeadlineRow({
  group,
  onShowSource,
}: {
  group: HeadlineGroup
  onShowSource: (articleId: number) => void
}): JSX.Element {
  const { article } = group
  // A social feed's links each carry the name of the site they point to.
  const isSameSource = (related: Article): boolean =>
    sourceName(related) === sourceName(article)
  return (
    <li className="min-w-0 py-1.5">
      <button
        type="button"
        onClick={() => onShowSource(article.id)}
        className={`${linkClass} group block min-h-[44px] w-full hover:no-underline sm:min-h-0`}
      >
        <span className="flex min-w-0 items-center gap-x-2 text-[12px] text-subtle">
          <span className="min-w-0 truncate font-medium text-muted">
            {sourceName(article)}
          </span>
          <time dateTime={article.published_at} className="shrink-0 tabular-nums">
            {formatAge(article.published_at)}
          </time>
        </span>
        <span className="mt-0.5 block break-words text-[14px] font-medium leading-[1.4] text-ink group-hover:text-cobalt group-hover:underline">
          {article.title}
        </span>
      </button>
      <RelatedArticles
        label="Same text"
        articles={group.sameText}
        describe={sourceName}
        onShowSource={onShowSource}
      />
      <RelatedArticles
        label={`More from ${sourceName(article)}`}
        articles={group.sameFeed.filter(isSameSource)}
        describe={(related) => related.title}
        onShowSource={onShowSource}
      />
      <RelatedArticles
        label="From the same feed"
        articles={group.sameFeed.filter((related) => !isSameSource(related))}
        describe={(related) => `${sourceName(related)}: ${related.title}`}
        onShowSource={onShowSource}
      />
      <RelatedArticles
        label="Links to it"
        articles={group.linkPosts}
        describe={sourceName}
        onShowSource={onShowSource}
      />
    </li>
  )
}

/**
 * Explains a story whose sources all lead back to one report. An offline copy
 * can lack some of a story's articles, and then this cannot be said.
 */
function singleReportNote(item: StreamItem, groups: HeadlineGroups): string | null {
  const sources = item.distinct_feed_count
  const present = new Set(item.articles.map((article) => article.feed_id)).size
  if (groups.independentSources !== 1 || groups.groups.length !== 1 || present < sources) {
    return null
  }
  const [{ linkPosts, sameFeed }] = groups.groups
  return linkPosts.length === 0 && sameFeed.length === 0
    ? `All ${sources} sources carry the same text.`
    : 'Every other source repeats or links to one report.'
}

export function ComparePanel({
  item,
  comparison,
  loading,
  error,
  offline,
  buttonRef,
  onRetry,
  generating,
  generateError,
  onGenerate,
  onShowSource,
}: ComparePanelProps): JSX.Element {
  const headingId = useId()
  const panelRef = useRef<HTMLElement>(null)
  const headlines = headlineGroups(item, comparison)
  const { groups, independentSources } = headlines
  const singleReport = singleReportNote(item, headlines)

  // Runs before the panel leaves the page, while focus can still be inside it.
  useLayoutEffect(() => {
    const panel = panelRef.current
    return () => {
      if (panel?.contains(document.activeElement)) {
        buttonRef.current?.focus({ preventScroll: true })
      }
    }
  }, [buttonRef])

  const current =
    comparison !== null && coversSameArticles(comparison.groups, item.articles)
  const status = current
    ? textBasisNote(groups, comparison)
    : loading
      ? 'Checking how much text each source provided...'
      : offline && !error
        ? "You're offline. These headlines come from your saved copy."
        : ''

  return (
    <section
      ref={panelRef}
      aria-labelledby={headingId}
      // Enter is also a reader shortcut, which would fold the source list.
      onKeyDown={(event) => {
        if (event.key === 'Enter') event.stopPropagation()
      }}
      className="mt-3 min-w-0 rounded-lg border border-border-subtle bg-surface/50 px-3.5 py-3"
    >
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5">
        <h3 id={headingId} className="text-[14px] font-semibold text-ink">
          Compare coverage
        </h3>
        <p className="text-[12px] tabular-nums text-subtle">
          {independentSources === null
            ? `${item.distinct_feed_count} sources`
            : `${independentSources} independent ${independentSources === 1 ? 'source' : 'sources'}`}
        </p>
      </div>
      {singleReport ? (
        <p className="mt-2 text-[13px] text-prose">{singleReport}</p>
      ) : null}
      <h4 className={`mt-3 ${compareHeadingClass}`}>
        Headlines
      </h4>
      <ul className="mt-0.5 divide-y divide-border-subtle">
        {groups.map((group) => (
          <HeadlineRow
            key={group.article.id}
            group={group}
            onShowSource={onShowSource}
          />
        ))}
      </ul>
      {comparison && comparison.status !== 'same_text' && groups.length > 1 ? (
        <CompareFacts
          comparison={comparison}
          articles={item.articles}
          generating={generating}
          error={generateError}
          offline={offline}
          onGenerate={onGenerate}
          onShowSource={onShowSource}
        />
      ) : null}
      <p role="status" className="mt-2 text-[12px] text-subtle empty:hidden">
        {status}
      </p>
      {error ? <RetryRow error={error} onRetry={onRetry} /> : null}
    </section>
  )
}
