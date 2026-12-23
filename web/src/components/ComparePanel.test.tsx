import { fireEvent, render, screen, within } from '@testing-library/react'
import { createRef } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { Article, ClusterComparison, StreamItem } from '../api/types'
import { ComparePanel, type ComparePanelProps } from './ComparePanel'

function article(id: number, feed: string, group: number, reason?: string): Article {
  return {
    id,
    feed_id: id,
    feed_title: feed,
    title: `Headline ${id}`,
    published_at: `2026-12-22T0${id}:00:00Z`,
    source_group_id: group,
    source_group_reason: reason,
  } as Article
}

const item = {
  kind: 'cluster',
  id: 7,
  distinct_feed_count: 3,
  independent_source_count: 2,
  articles: [
    article(1, 'Reuters', 1),
    article(2, 'Yahoo News', 1, 'reprint'),
    article(3, 'The Verge', 3),
  ],
} as StreamItem

const comparison: ClusterComparison = {
  cluster_id: 7,
  status: 'none',
  independent_source_count: 2,
  groups: [
    { article_id: 1, reprint_ids: [2], link_post_ids: [], same_feed_ids: [], text: 'full' },
    { article_id: 3, reprint_ids: [], link_post_ids: [], same_feed_ids: [], text: 'partial' },
  ],
}

function renderPanel(overrides: Partial<ComparePanelProps> = {}) {
  const props: ComparePanelProps = {
    item,
    comparison: null,
    loading: false,
    error: null,
    offline: false,
    buttonRef: createRef<HTMLButtonElement>(),
    onRetry: vi.fn(),
    generating: false,
    generateError: null,
    onGenerate: vi.fn(),
    onShowSource: vi.fn(),
    ...overrides,
  }
  render(<ComparePanel {...props} />)
  return props
}

describe('ComparePanel', () => {
  it('shows headlines while the server is still being asked', () => {
    renderPanel({ loading: true })
    expect(screen.getByText('2 independent sources')).toBeInTheDocument()
    const rows = screen.getAllByRole('listitem')
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent(/Reuters.*Headline 1.*Same text:.*Yahoo News/)
    expect(screen.getByRole('status')).toHaveTextContent('Checking how much text')
  })

  it('opens the source that was selected', () => {
    const { onShowSource } = renderPanel({ comparison })
    fireEvent.click(screen.getByRole('button', { name: /Headline 3/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Yahoo News' }))
    expect(vi.mocked(onShowSource).mock.calls).toEqual([[3], [2]])
  })

  it('says which text was partial once that is known', () => {
    renderPanel({ comparison })
    expect(screen.getByRole('status')).toHaveTextContent(
      'Based on the text Edition has. The Verge provided only a summary.',
    )
  })

  it('says when every source carries the same text', () => {
    renderPanel({
      item: {
        ...item,
        independent_source_count: 1,
        articles: [
          article(1, 'Reuters', 1),
          article(2, 'Yahoo News', 1, 'reprint'),
          article(3, 'MSN', 1, 'reprint'),
        ],
      },
    })
    expect(screen.getByText('All 3 sources carry the same text.')).toBeInTheDocument()
    expect(screen.getByText('1 independent source')).toBeInTheDocument()
  })

  it('does not claim a link post carries the same text', () => {
    renderPanel({
      item: {
        ...item,
        distinct_feed_count: 2,
        independent_source_count: 1,
        articles: [article(1, 'Reuters', 1), article(2, 'Link Blog', 1, 'link_post')],
      },
    })
    expect(screen.queryByText(/carry the same text/)).toBeNull()
    expect(screen.getByRole('listitem')).toHaveTextContent('Links to it:Link Blog')
  })

  it('does not claim copies when some sources are missing from this device', () => {
    renderPanel({
      item: { ...item, independent_source_count: 3, articles: [article(1, 'Reuters', 1)] },
    })
    expect(screen.queryByText(/carry the same text|repeats or links/)).toBeNull()
    expect(screen.getByText('3 independent sources')).toBeInTheDocument()
  })

  it('credits links from one social feed to the sites they point to', () => {
    const link = (id: number, site: string) => ({ ...article(id, site, id), feed_id: 50 })
    renderPanel({
      item: {
        ...item,
        articles: [
          link(1, 'nytimes.com'),
          link(2, 'washingtonpost.com'),
          link(4, 'nytimes.com'),
          article(3, 'Reuters', 3),
        ],
      },
    })
    const row = screen.getAllByRole('listitem')[0]
    expect(row).toHaveTextContent('More from nytimes.com:Headline 4')
    expect(row).toHaveTextContent('From the same feed:washingtonpost.com: Headline 2')
  })

  it('offers a retry instead of saying offline when a request failed', () => {
    renderPanel({ offline: true, error: 'Server error' })
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument()
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
  })

  it('does not describe a changed story with an older comparison', () => {
    renderPanel({
      comparison,
      item: { ...item, articles: [...item.articles, article(4, 'AP', 4)] },
    })
    expect(screen.getAllByRole('listitem')).toHaveLength(3)
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
  })

  it('keeps the headlines and offers a retry after an error', () => {
    const { onRetry } = renderPanel({ error: 'Server error' })
    expect(screen.getAllByRole('listitem')).toHaveLength(2)
    const alert = screen.getByRole('alert')
    expect(alert).toHaveTextContent('Server error')
    fireEvent.click(within(alert).getByRole('button', { name: 'Retry' }))
    expect(onRetry).toHaveBeenCalledOnce()
  })

  it('explains itself offline without a saved comparison', () => {
    renderPanel({ offline: true })
    expect(screen.getAllByRole('listitem')).toHaveLength(2)
    expect(screen.getByRole('status')).toHaveTextContent("You're offline.")
  })

  it('keeps Enter from also triggering the reader shortcut', () => {
    const onKeyDown = vi.fn()
    document.addEventListener('keydown', onKeyDown)
    renderPanel()
    const button = screen.getByRole('button', { name: /Headline 1/ })
    fireEvent.keyDown(button, { key: 'Enter' })
    expect(onKeyDown).not.toHaveBeenCalled()
    fireEvent.keyDown(button, { key: 'c' })
    expect(onKeyDown).toHaveBeenCalledOnce()
    document.removeEventListener('keydown', onKeyDown)
  })
})
