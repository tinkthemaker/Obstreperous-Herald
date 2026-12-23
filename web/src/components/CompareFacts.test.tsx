import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { Article, ClusterComparison, ComparisonResult } from '../api/types'
import { headlineGroups, textBasisNote } from '../lib/comparison'
import type { StreamItem } from '../api/types'
import { CompareFacts, type CompareFactsProps } from './CompareFacts'

const articles = [
  { id: 1, feed_id: 1, feed_title: 'Reuters', title: 'One', published_at: '2026-12-22T01:00:00Z', source_group_id: 1 },
  { id: 2, feed_id: 2, feed_title: 'The Verge', title: 'Two', published_at: '2026-12-22T02:00:00Z', source_group_id: 2 },
  { id: 3, feed_id: 3, feed_title: 'Ars Technica', title: 'Three', published_at: '2026-12-22T03:00:00Z', source_group_id: 3 },
] as Article[]

const result: ComparisonResult = {
  shared: [
    {
      text: 'The regulator opened an inquiry.',
      evidence: [
        { article_id: 1, quote: 'opened a formal inquiry on Monday' },
        { article_id: 2, quote: 'the regulator opened an inquiry' },
      ],
    },
  ],
  single_source: [
    {
      text: 'They offered to sell <b>two</b> factories.',
      evidence: [{ article_id: 1, quote: 'offered to sell two factories' }],
    },
  ],
  conflicts: [
    {
      subject: 'Deal value',
      positions: [
        { text: '$14 billion', evidence: [{ article_id: 1, quote: 'worth $14 billion in cash' }] },
        { text: '$12.5 billion', evidence: [{ article_id: 2, quote: 'put it at $12.5 billion' }] },
      ],
    },
  ],
  sources: [
    { article_id: 1, text: 'full', truncated: false },
    { article_id: 2, text: 'partial', truncated: false },
    { article_id: 3, text: 'full', truncated: false },
  ],
}

function comparison(overrides: Partial<ClusterComparison> = {}): ClusterComparison {
  return {
    cluster_id: 7,
    status: 'ready',
    independent_source_count: 3,
    groups: [],
    ai_available: true,
    compared_source_count: 3,
    comparison: result,
    single_source_checked: true,
    ...overrides,
  }
}

const none = comparison({ status: 'none', comparison: null, compared_source_count: 0 })

function renderFacts(overrides: Partial<CompareFactsProps> = {}) {
  const props: CompareFactsProps = {
    comparison: comparison(),
    articles,
    generating: false,
    error: null,
    offline: false,
    onGenerate: vi.fn(),
    onShowSource: vi.fn(),
    ...overrides,
  }
  return { props, ...render(<CompareFacts {...props} />) }
}

describe('CompareFacts', () => {
  it('waits for the reader to ask', () => {
    const { props } = renderFacts({ comparison: none })
    expect(props.onGenerate).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Compare facts' }))
    expect(props.onGenerate).toHaveBeenCalledTimes(1)
  })

  it('announces progress and completion and keeps focus in the result', () => {
    const { props, rerender } = renderFacts({ comparison: none })
    const button = screen.getByRole('button', { name: 'Compare facts' })
    button.focus()
    rerender(<CompareFacts {...props} generating />)
    expect(screen.getByRole('status')).toHaveTextContent('Comparing what each source reports.')
    expect(button).toHaveFocus()
    expect(button).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(button)
    expect(props.onGenerate).not.toHaveBeenCalled()

    rerender(<CompareFacts {...props} comparison={comparison()} />)
    expect(screen.getByRole('status')).toHaveTextContent('Comparison finished.')
    expect(screen.getByRole('group', { name: 'Compared facts' })).toHaveFocus()
    expect(screen.queryByRole('button', { name: 'Compare facts' })).toBeNull()
  })

  it('does not announce a comparison that was already there', () => {
    renderFacts()
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
  })

  it('lists each section and shows quotes on request', () => {
    const { props } = renderFacts()
    const shared = screen.getByRole('region', { name: 'All or most report' })
    expect(within(shared).queryByText('opened a formal inquiry on Monday')).toBeNull()
    fireEvent.click(within(shared).getByRole('button', { name: /The regulator opened/ }))
    expect(within(shared).getByText('opened a formal inquiry on Monday')).toBeInTheDocument()
    expect(within(shared).getByText('the regulator opened an inquiry')).toBeInTheDocument()
    fireEvent.click(within(shared).getByRole('button', { name: 'The Verge' }))
    expect(props.onShowSource).toHaveBeenCalledWith(2)

    const conflicts = screen.getByRole('region', { name: 'Sources disagree' })
    expect(within(conflicts).getByText('Deal value')).toBeInTheDocument()
    expect(within(conflicts).getAllByRole('listitem')).toHaveLength(2)
  })

  it('shows model output as plain text', () => {
    const { container } = renderFacts()
    const single = screen.getByRole('region', { name: 'Only one reports' })
    expect(single).toHaveTextContent('They offered to sell <b>two</b> factories.')
    expect(container.querySelector('b, a')).toBeNull()
  })

  it('says when nothing stands out', () => {
    renderFacts({
      comparison: comparison({ comparison: { ...result, shared: [], single_source: [], conflicts: [] } }),
    })
    expect(screen.getByText('No clear differences found in the text available.')).toBeInTheDocument()
    expect(screen.queryByRole('region')).toBeNull()
  })

  it('omits empty sections', () => {
    renderFacts({ comparison: comparison({ comparison: { ...result, single_source: [], conflicts: [] } }) })
    expect(screen.getAllByRole('region')).toHaveLength(1)
  })

  it.each([
    [2, '2 new sources since this comparison.'],
    [1, '1 new source since this comparison.'],
    [0, 'The sources, settings or Edition itself have changed since this comparison.'],
  ])('keeps an outdated comparison with %i new sources and offers an update', (count, text) => {
    const { props } = renderFacts({ comparison: comparison({ status: 'outdated', new_source_count: count }) })
    expect(screen.getByText(text)).toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'All or most report' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Update' }))
    expect(props.onGenerate).toHaveBeenCalledTimes(1)
  })

  it('says why single-source facts are missing', () => {
    const unchecked = { comparison: { ...result, single_source: [] }, single_source_checked: false }
    const { props, rerender } = renderFacts({
      comparison: comparison({ ...unchecked, single_source_skipped: 'unavailable' }),
    })
    expect(screen.getByText(/could not check which facts only one source reports/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument()
    rerender(
      <CompareFacts {...props} comparison={comparison({ ...unchecked, single_source_skipped: 'off' })} />,
    )
    expect(screen.getByText(/turned off in Settings/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull()
  })

  it('shows an error with a retry and keeps the old result', () => {
    const { props } = renderFacts({
      comparison: comparison({ status: 'outdated' }),
      error: "This model's context window is too small to compare these sources.",
    })
    expect(screen.getByRole('alert')).toHaveTextContent('context window is too small')
    expect(screen.getByRole('region', { name: 'All or most report' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(props.onGenerate).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('group', { name: 'Compared facts' })).toHaveFocus()
  })

  it('explains why it cannot compare', () => {
    const { props, rerender } = renderFacts({ comparison: none, offline: true })
    const button = screen.getByRole('button', { name: 'Compare facts' })
    expect(button).toHaveAccessibleDescription('Connect to the server to compare facts.')
    fireEvent.click(button)
    expect(props.onGenerate).not.toHaveBeenCalled()
    rerender(<CompareFacts {...props} comparison={{ ...none, ai_available: false }} />)
    expect(screen.getByText(/AI, which is not set up on this server/)).toBeInTheDocument()
    expect(screen.queryByRole('button')).toBeNull()
  })

  it('shows a saved comparison offline', () => {
    renderFacts({ offline: true })
    expect(screen.getByRole('region', { name: 'All or most report' })).toBeInTheDocument()
  })

  it('leaves out evidence from articles this device lacks', () => {
    renderFacts({ articles: articles.slice(1) })
    // Everything here rests on the missing article, so no section is left.
    expect(screen.queryByRole('region')).toBeNull()
    expect(screen.queryByText(/No clear differences/)).toBeNull()
    expect(screen.getByText(/not loaded here yet/)).toBeInTheDocument()
  })
})

describe('textBasisNote for a comparison', () => {
  const item = { kind: 'cluster', id: 7, articles, distinct_feed_count: 3 } as StreamItem
  const note = (value: ClusterComparison): string =>
    textBasisNote(headlineGroups(item, value).groups, value)
  const cut = (...ids: number[]): ComparisonResult => ({
    ...result,
    sources: result.sources.map((source) => ({ ...source, truncated: ids.includes(source.article_id) })),
  })

  it('names the sources that were cut short', () => {
    expect(note(comparison())).toBe('Based on the text Edition has.')
    expect(note(comparison({ comparison: cut(1, 3) }))).toBe(
      'Based on the text Edition has. Only the first part of Reuters and Ars Technica was compared.',
    )
    expect(note(comparison({ comparison: cut(1, 2, 3), shortened: true }))).toBe(
      'Based on the text Edition has. Only the first part of each source was compared. Compared shortened text.',
    )
  })

  it('says how many sources were compared', () => {
    expect(note(comparison({ compared_source_count: 2 }))).toContain(
      'Compared the 2 sources with the most text, of 3.',
    )
  })
})
