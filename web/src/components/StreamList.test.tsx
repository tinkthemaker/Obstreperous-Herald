import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Article, PreviousCoverage, StoryVoicesSummary, StreamItem } from '../api/types'
import type { FocusTarget } from '../hooks/useKeyboardNav'
import { formatAge } from '../lib/format'
import { ExpandedArticle } from './ExpandedArticle'
import type { StoryCompare } from './ComparePanel'
import StreamList, { type StreamListProps } from './StreamList'

const BASE_NOW = new Date('2026-11-27T20:42:00.000Z')

function hoursAgo(hours: number): string {
  return new Date(BASE_NOW.getTime() - hours * 60 * 60 * 1000).toISOString()
}

function makeArticle(overrides: Partial<Article> = {}): Article {
  const base: Article = {
    id: 101,
    feed_id: 1,
    feed_title: 'The Verge',
    guid: 'guid-101',
    url: 'https://example.com/articles/101',
    title: 'Standalone article',
    author: 'Jane Doe',
    content_html: '<p>Feed body text</p>',
    content_text: 'Feed body text',
    extracted_html: '<p>Readable body text</p>',
    extracted_text: 'Readable body text',
    extraction_status: 'ok',
    published_at: hoursAgo(4),
    fetched_at: BASE_NOW.toISOString(),
    is_read: false,
    is_saved: false,
    is_dimmed: false,
    affinity_score: 0,
    feedback_value: 0,
    topics: [],
  }
  return { ...base, ...overrides }
}

function makeItem(overrides: Partial<StreamItem> = {}): StreamItem {
  const article = makeArticle()
  const base: StreamItem = {
    kind: 'article',
    id: article.id,
    headline: article.title,
    published_at: article.published_at,
    feed_id: article.feed_id,
    feed_title: article.feed_title,
    url: article.url,
    author: article.author,
    is_read: article.is_read,
    is_saved: article.is_saved,
    is_dimmed: article.is_dimmed,
    affinity_score: article.affinity_score,
    rank_score: 0,
    feedback_value: article.feedback_value,
    distinct_feed_count: 1,
    article_count: 1,
    topics: [],
    articles: [article],
  }
  return { ...base, ...overrides }
}

function makeCluster(overrides: Partial<StreamItem> = {}): StreamItem {
  const techmeme = makeArticle({
    id: 201,
    feed_title: 'Techmeme',
    title: 'Techmeme report',
    snippet: 'Techmeme brief text',
    url: 'https://example.com/articles/201',
    content_html: '<p>Techmeme source body</p>',
    content_text: 'Techmeme source body',
    published_at: hoursAgo(4),
  })
  const ft = makeArticle({
    id: 202,
    feed_title: 'FT',
    title: 'FT report',
    snippet: 'FT brief text',
    url: 'https://example.com/articles/202',
    content_html: '<p>FT source body</p>',
    content_text: 'FT source body',
    published_at: hoursAgo(3),
  })
  return makeItem({
    kind: 'cluster',
    id: 500,
    headline: 'Big story',
    overview_html: '<p>Overview briefing text</p>',
    published_at: hoursAgo(3),
    distinct_feed_count: 2,
    article_count: 2,
    articles: [techmeme, ft],
    ...overrides,
  })
}

function compareProps(overrides: Partial<StoryCompare> = {}): StoryCompare {
  return {
    openIds: new Set<number>([500]),
    byId: {},
    loadingIds: {},
    errorsById: {},
    offline: false,
    onToggle: vi.fn(),
    onRetry: vi.fn(),
    generatingIds: {},
    generateErrorsById: {},
    onGenerate: vi.fn(),
    onShowSource: vi.fn(),
    ...overrides,
  }
}

function baseProps(
  items: StreamItem[],
  overrides: Partial<StreamListProps> = {},
): StreamListProps {
  return {
    items,
    sort: 'ranked',
    focus: { itemIndex: 0, subIndex: null } satisfies FocusTarget,
    openSubArticles: new Set<number>(),
    openArticles: new Set<number>(),
    foldedClusters: new Set<number>(),
    peekUnfolded: new Set<number>(),
    articlesById: {},
    loadingArticleIds: new Set<number>(),
    onSelect: vi.fn(),
    onToggleSubArticles: vi.fn(),
    onToggleSubArticle: vi.fn(),
    onToggleStandalone: vi.fn(),
    onPeek: vi.fn(),
    onArticleRead: vi.fn(),
    onClusterRead: vi.fn(),
    onSave: vi.fn(),
    onFeedback: vi.fn(),
    ...overrides,
  }
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(BASE_NOW)
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function installCompactViewport(): void {
  vi.stubGlobal(
    'matchMedia',
    vi.fn((query: string) => ({
      matches: query === '(max-width: 767px)',
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })),
  )
}

function installDesktopViewport(): void {
  vi.stubGlobal(
    'matchMedia',
    vi.fn((query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })),
  )
}

describe('StreamList', () => {
  it('shows fewer independent sources, explains them, and marks copies', () => {
    const [original, copy] = makeCluster().articles
    const cluster = makeCluster({
      independent_source_count: 1,
      articles: [
        { ...original, source_group_id: 201 },
        { ...copy, feed_id: 2, source_group_id: 201, source_group_reason: 'reprint' },
      ],
    })
    render(<StreamList {...baseProps([cluster])} />)

    const label = screen.getByRole('button', { name: '2 sources, 1 independent' })
    expect(label).toHaveAttribute('aria-expanded', 'false')
    const help = document.getElementById(label.getAttribute('aria-controls') ?? '')
    expect(help).not.toBeVisible()
    fireEvent.click(label)
    expect(label).toHaveAttribute('aria-expanded', 'true')
    expect(help).toBeVisible()
    expect(help).toHaveTextContent('Rewritten copies can still count as independent.')
    expect(screen.getAllByText(/^Same text as/)).toHaveLength(1)
    expect(screen.getByText('Same text as Techmeme')).toBeInTheDocument()
  })

  it.each([undefined, null, 2])('keeps the plain source count when independent is %s', (count) => {
    render(<StreamList {...baseProps([makeCluster({ independent_source_count: count })])} />)
    expect(screen.getByText('2 sources')).toBeInTheDocument()
    expect(screen.queryByText(/independent/)).not.toBeInTheDocument()
  })

  it('TestClusterExpandsOverviewAndNestedThreeLineBriefs', () => {
    const cluster = makeCluster()

    render(<StreamList {...baseProps([cluster])} />)

    expect(screen.getByText('Overview briefing text')).toBeInTheDocument()
    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveTextContent('Articles')
    expect(toggle).toHaveTextContent('2 articles')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(screen.queryByRole('button', { name: /2 sources/ })).not.toBeInTheDocument()
    expect(screen.getByText('Techmeme report')).toBeInTheDocument()
    expect(screen.getByText('FT report')).toBeInTheDocument()

    const brief = screen.getByText('Techmeme brief text')
    expect(brief).toHaveClass('line-clamp-3')
    expect(screen.queryByText('Techmeme source body')).not.toBeInTheDocument()
    expect(screen.queryByText('FT source body')).not.toBeInTheDocument()
  })

  it('TestClusterWithoutOverviewShowsGeneratingCaptionAboveSources', () => {
    const cluster = makeCluster({ overview_html: '   ' })

    render(<StreamList {...baseProps([cluster])} />)

    expect(screen.getByText('Generating overview...')).toBeInTheDocument()
    expect(screen.getByText('Techmeme brief text')).toBeInTheDocument()
    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveTextContent('Articles')
    expect(toggle).toHaveTextContent('2 articles')
  })

  it('TestOpenSubArticleRendersFullBodyInline', () => {
    const cluster = makeCluster()
    const hydrated = makeArticle({
      id: 201,
      feed_title: 'Techmeme',
      title: 'Techmeme report',
      snippet: 'Techmeme brief text',
      content_html: '<p>Feed alpha stub</p>',
      extracted_html: '<p>Hydrated alpha body</p>',
      extraction_status: 'ok',
    })

    render(
      <StreamList
        {...baseProps([cluster], {
          openSubArticles: new Set([201]),
          articlesById: { 201: hydrated },
        })}
      />,
    )

    expect(screen.getByText('Hydrated alpha body')).toBeInTheDocument()
    expect(screen.queryByText('Feed alpha stub')).not.toBeInTheDocument()
    expect(screen.queryByText('Techmeme brief text')).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: /Techmeme report/ }),
    ).toHaveAttribute('aria-expanded', 'true')
    // Must not repeat the article title inside a nested article header.
    expect(screen.getAllByText('Techmeme report')).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Feed view' }))
    expect(screen.getByText('Feed alpha stub')).toBeInTheDocument()
  })

  it('TestSubArticleHeaderClickFocusesAndToggles', () => {
    const cluster = makeCluster()
    const onSelect = vi.fn()
    const onToggleSubArticle = vi.fn()
    const onSave = vi.fn()

    render(
      <StreamList
        {...baseProps([cluster], { onSelect, onToggleSubArticle, onSave })}
      />,
    )

    fireEvent.click(screen.getByText('Techmeme report'))
    expect(onSelect).toHaveBeenCalledWith({ itemIndex: 0, subIndex: 0 })
    expect(onToggleSubArticle).toHaveBeenCalledWith(201)

    const subArticleRow = screen
      .getByRole('button', { name: /Techmeme report/ })
      .closest('li') as HTMLElement
    fireEvent.click(
      within(subArticleRow).getByRole('button', { name: 'Save' }),
    )
    expect(onSave).toHaveBeenCalledWith(201, true)
    expect(onToggleSubArticle).toHaveBeenCalledTimes(1)

    const original = screen.getAllByRole('link', { name: 'Open original' })[0]
    expect(original).toHaveAttribute('href', 'https://example.com/articles/201')
    expect(original).toHaveAttribute('target', '_blank')
    expect(original).toHaveAttribute('rel', 'noopener noreferrer')
  })

  it('TestFoldedClusterShowsCompactSourceBar', () => {
    const cluster = makeCluster()
    const onToggleSubArticles = vi.fn()

    render(
      <StreamList
        {...baseProps([cluster], {
          foldedClusters: new Set([500]),
          onToggleSubArticles,
        })}
      />,
    )

    expect(screen.queryByRole('button', { name: /2 sources/ })).not.toBeInTheDocument()
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()
    expect(screen.queryByText('Techmeme report')).not.toBeInTheDocument()

    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(toggle).toHaveTextContent('Articles')
    expect(toggle).toHaveTextContent('2 articles')
    fireEvent.click(toggle)
    expect(onToggleSubArticles).toHaveBeenCalledWith(500)
  })

  it('TestMobileClusterSourcesStartCollapsedUntilExpandedClustersOpensThem', () => {
    const cluster = makeCluster()
    const onToggleSubArticles = vi.fn()
    const props = {
      defaultSourcesCollapsed: true,
      onToggleSubArticles,
    }

    const { rerender } = render(
      <StreamList {...baseProps([cluster], props)} />,
    )

    expect(screen.getByText('Overview briefing text')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /2 sources/ })).not.toBeInTheDocument()
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()
    expect(screen.queryByText('Techmeme report')).not.toBeInTheDocument()
    expect(screen.queryByText('FT report')).not.toBeInTheDocument()

    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    fireEvent.click(toggle)
    expect(onToggleSubArticles).toHaveBeenCalledWith(500)

    rerender(
      <StreamList
        {...baseProps([cluster], {
          ...props,
          expandedClusters: new Set([500]),
        })}
      />,
    )

    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByTestId('story-context-tray')).toBeInTheDocument()
    expect(screen.getByText('Techmeme report')).toBeInTheDocument()
    expect(screen.getByText('FT report')).toBeInTheDocument()
  })

  it('TestDimmedRendersOneLineStripInBothSorts', () => {
    const normal = makeItem({ id: 1, headline: 'Normal story' })
    const dimmed = makeItem({
      id: 2,
      headline: 'Dimmed story',
      is_dimmed: true,
      feed_title: 'The Verge',
      articles: [makeArticle({ id: 2, title: 'Dimmed story' })],
    })
    const onSelect = vi.fn()
    const onPeek = vi.fn()
    const onFeedback = vi.fn()
    const onArticleRead = vi.fn()
    const onClusterRead = vi.fn()

    const ranked = render(
      <StreamList
        {...baseProps([normal, dimmed], {
          onSelect,
          onPeek,
          onFeedback,
          onArticleRead,
          onClusterRead,
        })}
      />,
    )

    expect(screen.getByText('Muted')).toBeInTheDocument()
    expect(screen.getByText('Muted · The Verge')).toBeInTheDocument()
    const strip = screen.getByText('Dimmed story').closest('li')
    expect(strip).not.toBeNull()
    expect(strip).toHaveAttribute('data-dimmed', 'true')
    expect(within(strip as HTMLElement).getByRole('button', { name: 'Show' })).toBeInTheDocument()
    expect(within(strip as HTMLElement).getByRole('button', { name: 'Unmute' })).toBeInTheDocument()
    expect(
      within(strip as HTMLElement).queryByRole('button', { name: 'More like this' }),
    ).not.toBeInTheDocument()
    expect(onArticleRead).not.toHaveBeenCalled()
    expect(onClusterRead).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Show' }))
    expect(onPeek).toHaveBeenCalledWith(2)
    expect(onSelect).not.toHaveBeenCalled()

    fireEvent.click(screen.getByText('Dimmed story'))
    expect(onSelect).toHaveBeenCalledWith({ itemIndex: 1, subIndex: null })
    expect(onPeek).toHaveBeenCalledTimes(2)

    fireEvent.click(screen.getByRole('button', { name: 'Unmute' }))
    expect(onFeedback).toHaveBeenCalledWith('article', 2, 0)

    ranked.unmount()

    render(
      <StreamList
        {...baseProps([normal, dimmed], {
          sort: 'chrono',
          onSelect,
          onPeek,
          onFeedback,
        })}
      />,
    )

    expect(screen.queryByText('Muted')).not.toBeInTheDocument()
    expect(screen.getByText('Muted · The Verge')).toBeInTheDocument()
    expect(
      screen.getByText('Dimmed story').closest('li'),
    ).toHaveAttribute('data-dimmed', 'true')
  })

  it('TestPeekedDimmedRendersFullCard', () => {
    const dimmed = makeItem({
      id: 2,
      headline: 'Dimmed story',
      is_dimmed: true,
      feed_title: 'The Verge',
      articles: [makeArticle({ id: 2, title: 'Dimmed story' })],
    })

    render(
      <StreamList
        {...baseProps([dimmed], { peekUnfolded: new Set([2]) })}
      />,
    )

    expect(screen.queryByRole('button', { name: 'Show' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'More like this' })).toBeInTheDocument()
    expect(screen.getByText('Dimmed story')).toBeInTheDocument()
  })

  it('TestShortLinkblogRendersPreviewInlineWithSafeLinks', () => {
    const item = makeItem({
      id: 4,
      headline: 'Linkblog roundup',
      preview_html:
        '<p>Visit <a href="https://example.com/roundup">Example</a> and <a href="javascript:alert(1)">bad link</a>.</p>',
      snippet: undefined,
      articles: [],
    })
    const onToggleStandalone = vi.fn()
    const { container } = render(
      <StreamList {...baseProps([item], { onToggleStandalone })} />,
    )

    const link = screen.getByRole('link', { name: 'Example' })
    expect(link).toHaveAttribute('href', 'https://example.com/roundup')
    expect(container.querySelector('a[href^="javascript:"]')).toBeNull()
    expect(screen.getByText(/Visit/)).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /Full article/ }))
    expect(onToggleStandalone).toHaveBeenCalledWith(4)
  })

  it('TestLongStandaloneShowsThreeLineBriefAndReadFullPost', () => {
    const item = makeItem({ id: 1, headline: 'Standalone article', snippet: 'A long lead brief' })
    const onToggleStandalone = vi.fn()

    const { rerender } = render(
      <StreamList {...baseProps([item], { onToggleStandalone })} />,
    )

    const brief = screen.getByText('A long lead brief')
    expect(brief).toHaveClass('line-clamp-3')
    expect(screen.queryByText('Full cached body')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /Read full post/ }))
    expect(onToggleStandalone).toHaveBeenCalledWith(1)

    rerender(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([1]),
          articlesById: {
            1: makeArticle({
              id: 1,
              title: 'Standalone article',
              content_html: '<p>Full cached body</p>',
              extracted_html: '<p>Readable standalone body</p>',
              extraction_status: 'ok',
            }),
          },
          onToggleStandalone,
        })}
      />,
    )

    // Defaults to hydrated readable text and does not duplicate the headline.
    expect(screen.getByText('Readable standalone body')).toBeInTheDocument()
    expect(screen.queryByText('Full cached body')).not.toBeInTheDocument()
    expect(screen.queryByText('A long lead brief')).not.toBeInTheDocument()
    expect(screen.getAllByText('Standalone article')).toHaveLength(1)

    fireEvent.click(screen.getByRole('button', { name: 'Feed view' }))
    expect(screen.getByText('Full cached body')).toBeInTheDocument()
  })

  it('TestSummaryThumbnailFloatsAndFallsBack', () => {
    const cluster = makeCluster({
      image_url: 'https://example.com/images/lead.jpg',
    })
    const { container, rerender } = render(
      <StreamList {...baseProps([cluster])} />,
    )

    const image = container.querySelector<HTMLImageElement>(
      'img[data-summary-thumbnail]',
    )
    expect(image).not.toBeNull()
    expect(image).toHaveAttribute('src', 'https://example.com/images/lead.jpg')
    expect(image).toHaveAttribute('alt', '')
    expect(image).toHaveAttribute('loading', 'lazy')
    expect(image).toHaveAttribute('decoding', 'async')
    expect(image).toHaveAttribute('referrerpolicy', 'no-referrer')
    expect(image).toHaveClass('float-right')

    fireEvent.error(image as HTMLImageElement)
    expect(
      container.querySelector('img[data-summary-thumbnail]'),
    ).toBeNull()

    rerender(
      <StreamList
        {...baseProps([makeCluster({ image_url: 'javascript:alert(1)' })])}
      />,
    )
    expect(
      container.querySelector('img[data-summary-thumbnail]'),
    ).toBeNull()

    rerender(
      <StreamList
        {...baseProps([
          makeItem({
            id: 4,
            headline: 'Linkblog roundup',
            image_url: 'https://example.com/images/lead.jpg',
            preview_html:
              '<p><img src="https://example.com/images/lead.jpg" alt="" />inline</p>',
            articles: [],
          }),
        ])}
      />,
    )
    expect(
      container.querySelector('img[data-summary-thumbnail]'),
    ).toBeNull()
  })

  it('TestFocusSpotlightOnCardAndSubArticle', () => {
    const cluster = makeCluster()

    const { rerender } = render(<StreamList {...baseProps([cluster])} />)

    const card = document.querySelector<HTMLElement>('[data-focus-key="item-0"]')
    expect(card).not.toBeNull()
    expect(card).toHaveAttribute('aria-selected', 'true')
    expect(card).toHaveClass(
      'border-l-0',
      'md:border-l-2',
      'border-l-cobalt',
    )
    expect(
      document.querySelector('[data-focus-key="sub-0-0"]'),
    ).toHaveAttribute('aria-selected', 'false')

    rerender(
      <StreamList
        {...baseProps([cluster], {
          focus: { itemIndex: 0, subIndex: 0 },
        })}
      />,
    )

    expect(
      document.querySelector('[data-focus-key="item-0"]'),
    ).toHaveAttribute('aria-selected', 'false')
    const subRow = document.querySelector<HTMLElement>(
      '[data-focus-key="sub-0-0"]',
    )
    expect(subRow).toHaveAttribute('aria-selected', 'true')
    expect(subRow).toHaveClass(
      'border-l-2',
      'border-l-cobalt',
      'bg-cobalt-soft/75',
      'rounded-r-md',
    )
  })

  it('TestCardActionsTargetTheirOwnIds', () => {
    const cluster = makeCluster({ feedback_value: 1 })
    const onClusterRead = vi.fn()
    const onFeedback = vi.fn()
    const onSelect = vi.fn()

    const { rerender } = render(
      <StreamList
        {...baseProps([cluster], { onClusterRead, onFeedback, onSelect })}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'More like this' }))
    expect(onFeedback).toHaveBeenCalledWith('cluster', 500, 0)

    fireEvent.click(screen.getByRole('button', { name: 'Less like this' }))
    expect(onFeedback).toHaveBeenCalledWith('cluster', 500, -1)

    fireEvent.click(screen.getByRole('button', { name: 'Mark cluster read' }))
    expect(onClusterRead).toHaveBeenCalledWith(cluster, true)

    const clusterActions = screen.getByRole('group', { name: 'Cluster actions' })
    expect(
      within(clusterActions).getByRole('button', { name: 'Save' }),
    ).toBeInTheDocument()
    expect(onSelect).not.toHaveBeenCalled()

    fireEvent.click(screen.getByText('Big story'))
    expect(onSelect).toHaveBeenCalledWith({ itemIndex: 0, subIndex: null })

    const article = makeItem({ id: 101, headline: 'Standalone article' })
    const onArticleRead = vi.fn()
    const onSave = vi.fn()
    rerender(
      <StreamList
        {...baseProps([article], { onArticleRead, onSave })}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(onSave).toHaveBeenCalledWith(101, true)

    fireEvent.click(screen.getByRole('button', { name: 'Mark read' }))
    expect(onArticleRead).toHaveBeenCalledWith(101, true)
  })

  it('TestUnsafeOriginalLinksAreOmitted', () => {
    const article = makeArticle({ url: 'javascript:alert(1)' })
    const item = makeItem({ articles: [article] })

    const { container } = render(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([101]),
          articlesById: { 101: article },
        })}
      />,
    )

    expect(
      screen.queryByRole('link', { name: 'Open original' }),
    ).not.toBeInTheDocument()
    expect(container.querySelector('a[href^="javascript:"]')).toBeNull()
  })

  it('TestLoadingAndEmptyStates', () => {
    const { rerender } = render(
      <StreamList {...baseProps([], { loading: true })} />,
    )
    expect(screen.getByText('Loading...')).toBeInTheDocument()

    rerender(<StreamList {...baseProps([], { loading: false })} />)
    expect(screen.getByText("You're all caught up.")).toBeInTheDocument()

    rerender(
      <StreamList
        {...baseProps([], { loading: false, emptyMessage: 'Nothing to read' })}
      />,
    )
    expect(screen.getByText('Nothing to read')).toBeInTheDocument()
  })

  it('TestOverviewClampToggle', () => {
    installCompactViewport()
    const cluster = makeCluster()
    render(<StreamList {...baseProps([cluster])} />)

    const body = screen.getByText('Overview briefing text').parentElement
    expect(body).toHaveClass('line-clamp-5')
    expect(
      screen.queryByRole('button', { name: 'Show full overview' }),
    ).not.toBeInTheDocument()

    fireEvent.click(body as HTMLElement)
    expect(body).not.toHaveClass('line-clamp-5')

    fireEvent.click(body as HTMLElement)
    expect(body).toHaveClass('line-clamp-5')
  })

  it('TestOverviewDoesNotWrapLinksInRoleButtonOrSwallowLinkClicks', () => {
    installCompactViewport()
    const cluster = makeCluster({
      overview_html:
        '<p>Coverage by <a href="https://example.com/a">Techmeme</a> continues.</p>',
    })
    render(<StreamList {...baseProps([cluster])} />)

    const link = screen.getByRole('link', { name: 'Techmeme' })
    const overview = link.closest('[data-card-overview="true"]') as HTMLElement
    expect(overview).not.toHaveAttribute('role', 'button')
    expect(overview).toHaveClass('line-clamp-5')

    fireEvent.click(link)
    expect(overview).toHaveClass('line-clamp-5')
  })

  it('offers Compare only on stories with at least two sources', () => {
    const { rerender } = render(
      <StreamList
        {...baseProps([makeCluster()], { compare: compareProps({ openIds: new Set() }) })}
      />,
    )
    expect(screen.getByRole('button', { name: 'Compare' })).toHaveAttribute(
      'aria-expanded',
      'false',
    )
    expect(screen.queryByText('Compare coverage')).toBeNull()

    rerender(
      <StreamList
        {...baseProps([makeItem(), makeCluster({ distinct_feed_count: 1 })], {
          compare: compareProps(),
        })}
      />,
    )
    expect(screen.queryByRole('button', { name: 'Compare' })).toBeNull()
    expect(screen.queryByText('Compare coverage')).toBeNull()
  })

  it('shows the comparison above the source list and returns focus on close', () => {
    const compare = compareProps()
    const props = baseProps([makeCluster()], { compare })
    const { rerender } = render(<StreamList {...props} />)

    const panel = screen.getByRole('region', { name: 'Compare coverage' })
    const sources = document.querySelector('[data-focus-key="sub-0-0"]') as HTMLElement
    expect(
      panel.compareDocumentPosition(sources) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    const headline = within(panel).getByRole('button', { name: /FT report/ })
    fireEvent.click(headline)
    expect(compare.onShowSource).toHaveBeenCalledWith(0, 202)

    headline.focus()
    rerender(
      <StreamList {...props} compare={{ ...compare, openIds: new Set() }} />,
    )
    expect(screen.getByRole('button', { name: 'Compare' })).toHaveFocus()
  })

  it('leaves focus alone when the comparison closes from elsewhere', () => {
    const compare = compareProps()
    const props = baseProps([makeCluster()], { compare })
    const { rerender } = render(<StreamList {...props} />)
    const save = screen.getAllByRole('button', { name: 'Save' })[0]
    save.focus()
    rerender(
      <StreamList {...props} compare={{ ...compare, openIds: new Set() }} />,
    )
    expect(save).toHaveFocus()
  })

  it('TestOverviewSelectionDoesNotToggleClamp', () => {
    const cluster = makeCluster()
    render(<StreamList {...baseProps([cluster], { compactCards: true })} />)

    const overview = screen.getByText('Overview briefing text')
      .parentElement as HTMLElement
    expect(overview).toHaveClass('line-clamp-5')

    const selectionSpy = vi.spyOn(window, 'getSelection').mockReturnValue({
      isCollapsed: false,
      toString: () => 'Overview briefing',
    } as unknown as Selection)

    fireEvent.click(overview)
    expect(overview).toHaveClass('line-clamp-5')

    selectionSpy.mockRestore()
    fireEvent.click(overview)
    expect(overview).not.toHaveClass('line-clamp-5')
  })

  it('TestLeavingCompactViewResetsExpandedClusterOverview', () => {
    const cluster = makeCluster()
    const { rerender } = render(
      <StreamList {...baseProps([cluster], { compactCards: true })} />,
    )

    const overview = screen.getByText('Overview briefing text')
      .parentElement as HTMLElement
    expect(overview).toHaveClass('line-clamp-5')
    fireEvent.click(overview)
    expect(overview).not.toHaveClass('line-clamp-5')

    rerender(<StreamList {...baseProps([cluster], { compactCards: false })} />)
    expect(
      screen.getByText('Overview briefing text').parentElement,
    ).not.toHaveClass('line-clamp-5')

    rerender(<StreamList {...baseProps([cluster], { compactCards: true })} />)
    expect(
      screen.getByText('Overview briefing text').parentElement,
    ).toHaveClass('line-clamp-5')
  })

  it('TestCompactCardsOnDesktopRenderCompactPreviewAndToggleBehavior', () => {
    installDesktopViewport()
    const article = makeItem({
      id: 42,
      headline: 'Compact standalone',
      preview_html:
        '<p><img src="https://example.com/photo.jpg" alt="" width="640" />' +
        'Body copy for the compact card.</p>',
      articles: [],
    })
    const cluster = makeCluster()
    const onToggleStandalone = vi.fn()
    const { container, rerender } = render(
      <StreamList
        {...baseProps([article, cluster], {
          compactCards: true,
          onToggleStandalone,
        })}
      />,
    )

    const card = container.querySelector<HTMLElement>(
      '[data-focus-key="item-0"]',
    )
    expect(card).toHaveAttribute('data-compact', 'true')
    expect(
      container.querySelector('[data-focus-key="item-1"]'),
    ).toHaveAttribute('data-compact', 'true')

    const preview = container.querySelector<HTMLElement>(
      '[data-card-mobile-preview]',
    )
    expect(preview).not.toBeNull()
    expect(preview).toHaveAttribute('aria-label', 'Open story')
    expect(preview).not.toHaveClass('md:hidden')

    const thumbnail = preview?.querySelector<HTMLImageElement>(
      'img[data-summary-thumbnail]',
    )
    expect(thumbnail).toHaveClass('h-[68px]', 'w-[78px]')
    expect(thumbnail).not.toHaveClass('sm:w-[136px]')
    expect(thumbnail).not.toHaveClass('sm:h-[92px]')

    const overview = screen.getByText('Overview briefing text').parentElement
    expect(overview).toHaveClass('line-clamp-5')
    expect(overview).not.toHaveClass('md:line-clamp-none')
    fireEvent.click(overview as HTMLElement)
    expect(overview).not.toHaveClass('line-clamp-5')
    fireEvent.click(overview as HTMLElement)
    expect(overview).toHaveClass('line-clamp-5')

    fireEvent.click(screen.getByRole('button', { name: 'Compact standalone' }))
    expect(onToggleStandalone).toHaveBeenCalledWith(42)
    fireEvent.click(preview as HTMLElement)
    expect(onToggleStandalone).toHaveBeenCalledTimes(2)
    expect(onToggleStandalone).toHaveBeenCalledWith(42)

    rerender(
      <StreamList
        {...baseProps([article, cluster], {
          compactCards: true,
          onToggleStandalone,
          openArticles: new Set([42]),
          articlesById: {
            42: makeArticle({
              id: 42,
              title: 'Compact standalone',
              content_html: '<p>Expanded compact body</p>',
              extracted_html: '<p>Expanded compact body</p>',
              extraction_status: 'ok',
            }),
          },
        })}
      />,
    )

    const collapse = screen.getByRole('button', { name: 'Collapse article' })
    expect(collapse).toHaveClass('edition-collapse-btn')
    fireEvent.click(collapse)
    expect(onToggleStandalone).toHaveBeenCalledWith(42)
  })

  it('TestFullCardsOnMobileRenderFullPreviewAndUnclampedOverview', () => {
    installCompactViewport()
    const article = makeItem({
      id: 42,
      headline: 'Full standalone',
      preview_html: '<p>Body copy for the full card.</p>',
      articles: [],
    })
    const cluster = makeCluster()
    const { container } = render(
      <StreamList {...baseProps([article, cluster], { compactCards: false })} />,
    )

    expect(
      container.querySelector('[data-focus-key="item-0"]'),
    ).not.toHaveAttribute('data-compact')
    expect(
      container.querySelector('[data-card-mobile-preview]'),
    ).toBeNull()

    const fullButton = screen.getByRole('button', { name: /Full article/ })
    expect(fullButton.closest('div.hidden')).toBeNull()
    expect(screen.getByText('Body copy for the full card.')).toBeInTheDocument()

    const overview = screen.getByText('Overview briefing text').parentElement
    expect(overview).not.toHaveClass('line-clamp-5')
    fireEvent.click(overview as HTMLElement)
    expect(overview).not.toHaveClass('line-clamp-5')
  })

  it('TestSwipeHandlersAndOffsetApplyToActiveCard', () => {
    const onPointerDown = vi.fn()
    const noop = vi.fn()
    const item = makeItem()
    const { rerender } = render(
      <StreamList
        {...baseProps([item], {
          swipe: {
            getRowHandlers: (idx) => ({
              onPointerDown: idx === 0 ? onPointerDown : noop,
              onPointerMove: noop,
              onPointerUp: noop,
              onPointerCancel: noop,
            }),
            activeIndex: 0,
            offsetX: 42,
          },
        })}
      />,
    )

    const card = document.querySelector<HTMLElement>('[data-focus-key="item-0"]')
    expect(card).not.toBeNull()
    const surface = card?.querySelector<HTMLElement>('[data-swipe-surface]')
    expect(surface?.style.transform).toBe('translateX(42px)')
    expect(card?.querySelector('[data-swipe-tray="right"]')).toHaveTextContent('Mark read')
    fireEvent.pointerDown(card!)
    expect(onPointerDown).toHaveBeenCalledTimes(1)

    rerender(
      <StreamList
        {...baseProps([item], {
          swipe: {
            getRowHandlers: () => ({
              onPointerDown,
              onPointerMove: vi.fn(),
              onPointerUp: vi.fn(),
              onPointerCancel: vi.fn(),
            }),
            activeIndex: 0,
            offsetX: -84,
            threshold: 72,
          },
        })}
      />,
    )
    const leftTray = document.querySelector('[data-swipe-tray="left"]')
    expect(leftTray).toHaveTextContent('Save')
    expect(leftTray).toHaveClass('bg-amber-save', 'text-white')
  })

  it('TestLeftSwipeTrayShowsUnsaveForSavedItems', () => {
    const saved = makeItem({
      id: 101,
      is_saved: true,
      articles: [makeArticle({ is_saved: true })],
    })
    const swipeHandlers = {
      getRowHandlers: () => ({
        onPointerDown: vi.fn(),
        onPointerMove: vi.fn(),
        onPointerUp: vi.fn(),
        onPointerCancel: vi.fn(),
      }),
      activeIndex: 0,
    }
    const { rerender } = render(
      <StreamList
        {...baseProps([saved], {
          swipe: { ...swipeHandlers, offsetX: -42, threshold: 72 },
        })}
      />,
    )

    const pullingTray = document.querySelector('[data-swipe-tray="left"]')
    expect(pullingTray).toHaveTextContent('Unsave')
    expect(pullingTray).toHaveClass('bg-amber-save/10', 'text-amber-save')

    rerender(
      <StreamList
        {...baseProps([saved], {
          swipe: { ...swipeHandlers, offsetX: -84, threshold: 72 },
        })}
      />,
    )

    const armedTray = document.querySelector('[data-swipe-tray="left"]')
    expect(armedTray).toHaveTextContent('Unsave')
    expect(armedTray).toHaveClass('bg-amber-save', 'text-white')
  })

  it('TestSwipeTraysFollowConfiguredActionsAndHideWhenOff', () => {
    const item = makeItem()
    const swipeHandlers = {
      getRowHandlers: () => ({
        onPointerDown: vi.fn(),
        onPointerMove: vi.fn(),
        onPointerUp: vi.fn(),
        onPointerCancel: vi.fn(),
      }),
      activeIndex: 0,
    }
    const swipeWith = (offsetX: number) => ({
      ...swipeHandlers,
      offsetX,
      threshold: 72,
    })

    const { rerender } = render(
      <StreamList
        {...baseProps([item], {
          swipe: swipeWith(84),
          swipeRightAction: 'save',
        })}
      />,
    )

    const rightTray = document.querySelector('[data-swipe-tray="right"]')
    expect(rightTray).toHaveTextContent('Save')
    expect(rightTray).toHaveClass('bg-amber-save', 'text-white')

    rerender(
      <StreamList
        {...baseProps([item], {
          swipe: swipeWith(-84),
          swipeLeftAction: 'mute',
        })}
      />,
    )

    const muteTray = document.querySelector('[data-swipe-tray="left"]')
    expect(muteTray).toHaveTextContent('Less like this')
    expect(muteTray).toHaveClass('bg-muted', 'text-white')

    rerender(
      <StreamList
        {...baseProps([item], {
          swipe: swipeWith(-84),
          swipeLeftAction: 'off',
        })}
      />,
    )
    expect(document.querySelector('[data-swipe-tray="left"]')).toBeNull()

    rerender(
      <StreamList
        {...baseProps([item], {
          swipe: swipeWith(84),
          swipeRightAction: 'off',
        })}
      />,
    )
    expect(document.querySelector('[data-swipe-tray="right"]')).toBeNull()
  })

  it('TestReadEntriesDesaturateAndGreyOut', () => {
    const readCluster = makeCluster({
      id: 901,
      is_read: true,
      image_url: 'https://example.com/images/photo.jpg',
      articles: [
        makeArticle({ id: 911, title: 'Read sub headline', is_read: true }),
      ],
    })
    const { container } = render(<StreamList {...baseProps([readCluster])} />)

    const card = container.querySelector<HTMLElement>('[data-focus-key="item-0"]')
    expect(card).toHaveAttribute('data-read', 'true')
    expect(card).toHaveClass('bg-surface-read')
    expect(screen.getByRole('button', { name: readCluster.headline }).closest('h2')).toHaveClass('text-muted')
    const thumb = container.querySelector<HTMLImageElement>('img[data-summary-thumbnail]')
    expect(thumb).toHaveClass('grayscale')
    expect(screen.getByText('Read sub headline')).toHaveClass('text-muted')
  })

  it('TestStoryCardFooterShowsLabeledActionsWithoutHeaderIcons', () => {
    const item = makeItem({ id: 101, headline: 'Standalone article' })
    const onArticleRead = vi.fn()
    const onSave = vi.fn()

    const { container, rerender } = render(
      <StreamList {...baseProps([item], { onArticleRead, onSave })} />,
    )

    const card = container.querySelector<HTMLElement>(
      '[data-focus-key="item-0"]',
    )
    expect(card).not.toBeNull()
    const metadata = card?.querySelector<HTMLElement>('[data-card-meta]')
    expect(metadata).not.toBeNull()
    expect(within(metadata as HTMLElement).queryAllByRole('button')).toHaveLength(
      0,
    )

    const readButton = screen.getByRole('button', { name: 'Mark read' })
    expect(readButton).toHaveTextContent('Mark read')
    expect(readButton).toHaveAttribute('aria-pressed', 'false')

    const saveButton = screen.getByRole('button', { name: 'Save' })
    expect(saveButton).toHaveTextContent('Save')
    expect(saveButton).toHaveAttribute('aria-pressed', 'false')

    expect(
      screen.getByRole('button', { name: 'Previous coverage' }),
    ).toHaveAttribute('aria-expanded', 'false')
    expect(
      screen.getByRole('button', { name: 'More like this' }),
    ).toHaveTextContent('More')
    expect(
      screen.getByRole('button', { name: 'Less like this' }),
    ).toHaveTextContent('Less')
    expect(
      screen.getByRole('button', { name: 'Tune relevance' }),
    ).toHaveTextContent('Tune')

    fireEvent.click(readButton)
    expect(onArticleRead).toHaveBeenCalledWith(101, true)
    fireEvent.click(saveButton)
    expect(onSave).toHaveBeenCalledWith(101, true)

    const readItem = makeItem({
      id: 101,
      headline: 'Standalone article',
      is_read: true,
      is_saved: true,
      articles: [makeArticle({ is_read: true, is_saved: true })],
    })
    rerender(
      <StreamList {...baseProps([readItem], { onArticleRead, onSave })} />,
    )

    const readStateButton = screen.getByRole('button', {
      name: 'Mark unread',
    })
    expect(readStateButton).toHaveTextContent('Read')
    expect(readStateButton).toHaveAttribute('aria-pressed', 'true')

    const savedButton = screen.getByRole('button', { name: 'Unsave' })
    expect(savedButton).toHaveTextContent('Saved')
    expect(savedButton).toHaveAttribute('aria-pressed', 'true')

    fireEvent.click(readStateButton)
    expect(onArticleRead).toHaveBeenCalledWith(101, false)
    fireEvent.click(savedButton)
    expect(onSave).toHaveBeenCalledWith(101, false)
  })

  it('TestMobileStandalonePreviewStripsReadMoreAndShowsThumbnail', () => {
    installCompactViewport()
    const item = makeItem({
      id: 42,
      headline: 'Compact standalone',
      preview_html:
        '<p><img src="https://example.com/tracking.gif" width="1" height="1" />' +
        '<img src="https://example.com/photo.jpg" alt="" width="640" />' +
        'Body copy for the compact card. [Read More]</p>',
      articles: [],
    })
    const onToggleStandalone = vi.fn()
    const onSelect = vi.fn()
    const { container } = render(
      <StreamList {...baseProps([item], { onToggleStandalone, onSelect })} />,
    )

    const preview = container.querySelector<HTMLElement>(
      '[data-card-mobile-preview]',
    )
    expect(preview).not.toBeNull()
    expect(preview).toHaveAttribute('aria-label', 'Open story')

    const thumbnail = preview?.querySelector('img[data-summary-thumbnail]')
    expect(thumbnail).toHaveAttribute(
      'src',
      'https://example.com/photo.jpg',
    )

    const excerpt = preview?.querySelector<HTMLElement>(
      '[data-card-excerpt]',
    )
    expect(excerpt).toHaveTextContent('Body copy for the compact card.')
    expect(excerpt).not.toHaveTextContent(/Read More/i)
    expect(excerpt).toHaveClass('line-clamp-5', 'text-[13.5px]')

    expect(
      screen.queryByRole('button', { name: /Full article/ }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: /Read full post/ }),
    ).not.toBeInTheDocument()

    fireEvent.click(preview as HTMLElement)
    expect(onSelect).toHaveBeenCalledWith({ itemIndex: 0, subIndex: null })
    expect(onToggleStandalone).toHaveBeenCalledWith(42)
  })

  it('TestMobileHeadlineTapOpensTextlessImageLessStandaloneArticle', () => {
    installCompactViewport()
    const item = makeItem({
      id: 77,
      headline: 'Bare standalone',
      snippet: undefined,
      preview_html: undefined,
      articles: [],
    })
    const onToggleStandalone = vi.fn()

    render(<StreamList {...baseProps([item], { onToggleStandalone })} />)

    fireEvent.click(screen.getByRole('button', { name: 'Bare standalone' }))
    expect(onToggleStandalone).toHaveBeenCalledWith(77)
  })

  it('TestMobileExpandedStandaloneRendersTapCollapseButton', () => {
    installCompactViewport()
    const item = makeItem({ id: 79, headline: 'Open article' })
    const article = makeArticle({
      id: 79,
      title: 'Open article',
      content_html: '<p>Expanded body</p>',
      extracted_html: '<p>Expanded body</p>',
      extraction_status: 'ok',
    })
    const onToggleStandalone = vi.fn()

    render(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([79]),
          articlesById: { 79: article },
          onToggleStandalone,
        })}
      />,
    )

    const collapse = screen.getByRole('button', {
      name: 'Collapse article',
    })
    expect(collapse).toHaveTextContent('Collapse')
    expect(collapse).toHaveClass('edition-collapse-btn')

    fireEvent.click(collapse)
    expect(onToggleStandalone).toHaveBeenCalledWith(79)
  })

  it('TestFullCardExpandedStandaloneKeepsCollapseControl', () => {
    const item = makeItem({ id: 79, headline: 'Open article' })
    const article = makeArticle({
      id: 79,
      title: 'Open article',
      content_html: '<p>Expanded body</p>',
      extracted_html: '<p>Expanded body</p>',
      extraction_status: 'ok',
    })
    const onToggleStandalone = vi.fn()
    const props = {
      compactCards: false,
      openArticles: new Set([79]),
      articlesById: { 79: article },
      onToggleStandalone,
    }

    installCompactViewport()
    const mobile = render(<StreamList {...baseProps([item], props)} />)
    const mobileCollapse = screen.getByRole('button', {
      name: 'Collapse article',
    })
    expect(mobileCollapse).toHaveTextContent('Collapse')
    fireEvent.click(mobileCollapse)
    expect(onToggleStandalone).toHaveBeenCalledWith(79)
    mobile.unmount()

    installDesktopViewport()
    render(<StreamList {...baseProps([item], props)} />)
    const desktopCollapse = screen.getByRole('button', {
      name: 'Collapse article',
    })
    expect(desktopCollapse).toHaveTextContent('Collapse')
    fireEvent.click(desktopCollapse)
    expect(onToggleStandalone).toHaveBeenCalledTimes(2)
  })

  it('TestMobileCardReclaimsSafeStreamPadding', () => {
    const item = makeItem()
    const { container } = render(<StreamList {...baseProps([item])} />)

    const surface = container.querySelector<HTMLElement>(
      '[data-swipe-surface]',
    )
    expect(surface).not.toBeNull()
    expect(surface).toHaveClass('px-0')
    expect(surface).not.toHaveClass('pl-3.5')
    expect(surface).not.toHaveClass('pr-3')
  })

  it('TestDesktopBriefStripsReadMoreTokensFromSnippet', () => {
    const item = makeItem({
      id: 33,
      headline: 'Brief cleanup',
      snippet: 'Lead text [Read More]',
    })

    render(<StreamList {...baseProps([item])} />)

    expect(screen.getByText('Lead text')).toBeInTheDocument()
    expect(screen.queryByText(/Read More/i)).not.toBeInTheDocument()
  })

  it('TestClusterActionStripPutsAllControlsInOneFooterRow', () => {
    const cluster = makeCluster()
    const { container } = render(
      <StreamList {...baseProps([cluster])} />,
    )

    const card = container.querySelector<HTMLElement>(
      '[data-focus-key="item-0"]',
    )
    const footer = within(card as HTMLElement).getByRole('group', {
      name: 'Cluster actions',
    })
    expect(footer).toHaveClass('edition-action-strip', 'flex-nowrap')
    expect(footer).not.toHaveClass('flex-wrap')

    const read = within(footer).getByRole('button', {
      name: 'Mark cluster read',
    })
    expect(read).toHaveClass('edition-action-btn')
    expect(read).toHaveAttribute('aria-pressed', 'false')

    const save = within(footer).getByRole('button', { name: 'Save' })
    expect(save).toHaveClass('edition-action-btn')

    expect(
      within(footer).queryByRole('button', { name: /sources|src/i }),
    ).not.toBeInTheDocument()

    const earlier = within(footer).getByRole('button', {
      name: 'Previous coverage',
    })
    expect(earlier).toHaveClass('edition-action-btn')
    expect(earlier).toHaveAttribute('aria-expanded', 'false')

    const tune = within(footer).getByRole('button', {
      name: 'Tune relevance',
    })
    expect(tune).toHaveClass('edition-action-btn')
    expect(tune).toHaveAttribute('aria-expanded', 'false')

    const contextToggle = within(card as HTMLElement).getByTestId('story-context-toggle')
    expect(footer.compareDocumentPosition(contextToggle) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0)
    expect(contextToggle).toHaveAttribute('aria-expanded', 'true')
  })

  it('TestClusterSaveSavesLeadArticleAndUnsaveClearsSavedMembers', () => {
    const onSave = vi.fn()
    const cluster = makeCluster()
    const { rerender } = render(
      <StreamList {...baseProps([cluster], { onSave })} />,
    )

    fireEvent.click(
      within(
        screen.getByRole('group', { name: 'Cluster actions' }),
      ).getByRole('button', { name: 'Save' }),
    )
    expect(onSave).toHaveBeenCalledWith(201, true)

    const savedCluster = makeCluster({
      articles: [
        makeArticle({ id: 201, is_saved: true }),
        makeArticle({ id: 202, is_saved: true }),
      ],
    })
    rerender(<StreamList {...baseProps([savedCluster], { onSave })} />)

    const unsave = within(
      screen.getByRole('group', { name: 'Cluster actions' }),
    ).getByRole('button', { name: 'Unsave' })
    expect(unsave).toHaveTextContent('Saved')
    fireEvent.click(unsave)
    expect(onSave).toHaveBeenCalledWith(201, false)
    expect(onSave).toHaveBeenCalledWith(202, false)
  })

  it('TestPreviousCoverageToggleLoadsAndExpandsInlinePanel', () => {
    const cluster = makeCluster()
    const onLoadPreviousCoverage = vi.fn()
    const coverage: PreviousCoverage = {
      cached: false,
      embedded_coverage_pct: 88,
      items: [
        {
          kind: 'cluster',
          id: 700,
          article_id: 701,
          headline: 'Earlier cluster report',
          feed_title: 'Techmeme',
          source_count: 3,
          url: 'https://example.com/earlier-cluster',
          snippet: 'Earlier cluster brief',
          published_at: new Date(
            BASE_NOW.getTime() - 3 * 24 * 60 * 60 * 1000,
          ).toISOString(),
          is_read: false,
          confidence: 0.9,
        },
      ],
    }

    const { rerender } = render(
      <StreamList
        {...baseProps([cluster], { onLoadPreviousCoverage })}
      />,
    )

    expect(
      screen.queryByRole('region', { name: 'Previous coverage' }),
    ).not.toBeInTheDocument()

    const toggle = screen.getByRole('button', { name: 'Previous coverage' })
    fireEvent.click(toggle)

    expect(onLoadPreviousCoverage).toHaveBeenCalledWith('cluster', 500)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(
      screen.getByRole('region', { name: 'Previous coverage' }),
    ).toBeInTheDocument()

    rerender(
      <StreamList
        {...baseProps([cluster], {
          onLoadPreviousCoverage,
          loadingCoverageKeys: { 'cluster:500': true },
        })}
      />,
    )
    expect(screen.getByRole('status')).toHaveTextContent(
      'Loading previous coverage...',
    )

    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(onLoadPreviousCoverage).toHaveBeenCalledTimes(1)

    rerender(
      <StreamList
        {...baseProps([cluster], {
          onLoadPreviousCoverage,
          previousCoverageByKey: { 'cluster:500': coverage },
        })}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Previous coverage' }))
    expect(onLoadPreviousCoverage).toHaveBeenCalledTimes(1)
    expect(screen.getByText('Earlier cluster report')).toBeInTheDocument()
    expect(
      screen.getByText('Archive index 88% complete'),
    ).toBeInTheDocument()
  })

  it('TestManualSavedArticleRendersExtractedHtmlWithoutFeedToggleOrRankFeedback', async () => {
    vi.useRealTimers()
    const article = makeArticle({
      id: 301,
      feed_id: 900,
      feed_kind: 'manual',
      feed_title: 'example.com',
      title: 'Saved manual read',
      url: 'https://example.com/saved-301',
      content_html: '',
      content_text: '',
      extracted_html:
        '<p>Extracted readable body</p>' +
        '<figure><img src="https://example.com/figure.jpg" alt="Diagram" />' +
        '<figcaption>Figure caption text</figcaption></figure>',
      extracted_text: 'Extracted readable body Figure caption text',
      extraction_status: 'ok',
      is_saved: true,
    })
    const item = makeItem({
      id: 301,
      headline: 'Saved manual read',
      feed_kind: 'manual',
      is_saved: true,
      articles: [article],
    })
    const onRefetchSaved = vi.fn().mockResolvedValue(undefined)
    const { container } = render(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([301]),
          articlesById: { 301: article },
          onRefetchSaved,
        })}
      />,
    )

    expect(screen.getByText('Extracted readable body')).toBeInTheDocument()
    expect(container.querySelector('figure')).not.toBeNull()
    expect(
      container.querySelector('figcaption'),
    ).toHaveTextContent('Figure caption text')
    expect(
      screen.queryByRole('button', { name: 'Feed view' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Reader view' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'More like this' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Less like this' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Tune relevance' }),
    ).not.toBeInTheDocument()
    expect(
      screen.getAllByRole('button', { name: 'Mark read' }).length,
    ).toBeGreaterThan(0)

    fireEvent.click(screen.getByRole('button', { name: 'Refetch' }))
    await waitFor(() => expect(onRefetchSaved).toHaveBeenCalledWith(301))
  })

  it('TestRssArticleWithBothBodiesKeepsFeedViewToggle', () => {
    const article = makeArticle({ id: 302, is_saved: true })
    const item = makeItem({
      id: 302,
      is_saved: true,
      articles: [article],
    })
    render(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([302]),
          articlesById: { 302: article },
        })}
      />,
    )

    expect(screen.getByText('Readable body text')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Feed view' }))
    expect(screen.getByText('Feed body text')).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: 'Reader view' }),
    ).toBeInTheDocument()
  })

  it('TestSavedExtractionFailureAndSkippedBannersOfferRefetch', async () => {
    vi.useRealTimers()
    const failed = makeArticle({
      id: 303,
      title: 'Failed extraction',
      is_saved: true,
      content_html: '',
      content_text: '',
      extracted_html: '',
      extracted_text: '',
      extraction_status: 'failed',
      extraction_error: 'The page returned HTTP 403.',
    })
    const item = makeItem({
      id: 303,
      headline: 'Failed extraction',
      is_saved: true,
      articles: [failed],
    })
    const onRefetchSaved = vi.fn().mockResolvedValue(undefined)
    const props = {
      openArticles: new Set([303]),
      articlesById: { 303: failed },
      onRefetchSaved,
    }
    const { rerender } = render(
      <StreamList {...baseProps([item], props)} />,
    )

    const banner = screen.getByTestId('extraction-status-banner')
    expect(banner).toHaveTextContent('The page returned HTTP 403.')
    expect(
      within(banner).getByRole('link', { name: 'Open original' }),
    ).toHaveAttribute('href', failed.url)
    fireEvent.click(
      within(banner).getByRole('button', { name: 'Refetch readable copy' }),
    )
    await waitFor(() => expect(onRefetchSaved).toHaveBeenCalledWith(303))

    const skipped = makeArticle({
      id: 303,
      title: 'Failed extraction',
      is_saved: true,
      content_html: '',
      content_text: '',
      extracted_html: '',
      extracted_text: '',
      extraction_status: 'skipped',
    })
    rerender(
      <StreamList
        {...baseProps([item], {
          ...props,
          articlesById: { 303: skipped },
        })}
      />,
    )
    expect(screen.getByTestId('extraction-status-banner')).toHaveTextContent(
      'This page could not be extracted into Reader view.',
    )

    const failedWithoutError = makeArticle({
      id: 303,
      title: 'Failed extraction',
      is_saved: true,
      content_html: '',
      content_text: '',
      extracted_html: '',
      extracted_text: '',
      extraction_status: 'failed',
    })
    rerender(
      <StreamList
        {...baseProps([item], {
          ...props,
          articlesById: { 303: failedWithoutError },
        })}
      />,
    )
    expect(screen.getByTestId('extraction-status-banner')).toHaveTextContent(
      'Could not fetch a readable copy of this page.',
    )

    onRefetchSaved.mockRejectedValueOnce(
      new Error('Extraction service unreachable'),
    )
    fireEvent.click(
      within(
        screen.getByTestId('extraction-status-banner'),
      ).getByRole('button', { name: 'Refetch readable copy' }),
    )
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Extraction service unreachable',
    )
  })

  it('TestSavedNotePreviewAndInlineEditor', async () => {
    vi.useRealTimers()
    const savedArticle = makeArticle({
      id: 304,
      title: 'Noted read',
      is_saved: true,
      note: 'Remember this',
    })
    const item = makeItem({
      id: 304,
      headline: 'Noted read',
      is_saved: true,
      note: 'Remember this',
      articles: [savedArticle],
    })
    const onUpdateSavedNote = vi.fn().mockResolvedValue(undefined)
    const { container, rerender } = render(
      <StreamList {...baseProps([item], { onUpdateSavedNote })} />,
    )

    expect(
      container.querySelector<HTMLElement>('[data-card-note="true"]'),
    ).toHaveTextContent('Remember this')

    rerender(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([304]),
          articlesById: { 304: savedArticle },
          onUpdateSavedNote,
        })}
      />,
    )

    expect(screen.getByTestId('saved-note-display')).toHaveTextContent(
      'Remember this',
    )
    fireEvent.click(screen.getByRole('button', { name: 'Edit note' }))
    const editor = screen.getByRole('textbox', { name: 'Personal note' })
    expect(editor).toHaveValue('Remember this')
    fireEvent.change(editor, { target: { value: 'Updated note' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save note' }))
    await waitFor(() =>
      expect(onUpdateSavedNote).toHaveBeenCalledWith(304, 'Updated note'),
    )

    const blankArticle = makeArticle({
      id: 305,
      title: 'No note yet',
      is_saved: true,
    })
    const blankItem = makeItem({
      id: 305,
      headline: 'No note yet',
      is_saved: true,
      articles: [blankArticle],
    })
    rerender(
      <StreamList
        {...baseProps([blankItem], {
          openArticles: new Set([305]),
          articlesById: { 305: blankArticle },
          onUpdateSavedNote,
        })}
      />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Add note' }))
    const blankEditor = screen.getByRole('textbox', { name: 'Personal note' })
    expect(blankEditor).toHaveValue('')
    fireEvent.change(blankEditor, { target: { value: 'New note' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save note' }))
    await waitFor(() =>
      expect(onUpdateSavedNote).toHaveBeenCalledWith(305, 'New note'),
    )
  })

  it('TestSavedNoteEditorShowsInlineErrorWhenSaveFails', async () => {
    vi.useRealTimers()
    const article = makeArticle({
      id: 306,
      is_saved: true,
      note: 'Existing note',
    })
    const item = makeItem({
      id: 306,
      is_saved: true,
      note: 'Existing note',
      articles: [article],
    })
    const onUpdateSavedNote = vi
      .fn()
      .mockRejectedValue(new Error('Note service unavailable'))
    render(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([306]),
          articlesById: { 306: article },
          onUpdateSavedNote,
        })}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Edit note' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save note' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Note service unavailable',
    )
  })

  it('TestManualBookmarkDeleteUsesInlineConfirmation', async () => {
    vi.useRealTimers()
    const article = makeArticle({
      id: 307,
      feed_kind: 'manual',
      is_saved: true,
      content_html: '<p>Bookmark body</p>',
      content_text: 'Bookmark body',
      extracted_html: '<p>Bookmark body</p>',
      extracted_text: 'Bookmark body',
      extraction_status: 'ok',
    })
    const item = makeItem({
      id: 307,
      feed_kind: 'manual',
      is_saved: true,
      articles: [article],
    })
    const onDeleteSaved = vi.fn().mockResolvedValue(undefined)
    render(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([307]),
          articlesById: { 307: article },
          onDeleteSaved,
        })}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(
      screen.getByRole('button', { name: 'Confirm delete' }),
    ).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(
      screen.queryByRole('button', { name: 'Confirm delete' }),
    ).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Delete' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => expect(onDeleteSaved).toHaveBeenCalledWith(307))
    expect(onDeleteSaved).toHaveBeenCalledTimes(1)
    await waitFor(() =>
      expect(
        screen.queryByRole('button', { name: 'Confirm delete' }),
      ).not.toBeInTheDocument(),
    )
    expect(screen.getByRole('button', { name: 'Delete' })).toBeInTheDocument()
  })

  it('TestManualBookmarkDeleteFailureLeavesConfirmationMode', async () => {
    vi.useRealTimers()
    const article = makeArticle({
      id: 308,
      feed_kind: 'manual',
      is_saved: true,
      content_html: '<p>Bookmark body</p>',
      content_text: 'Bookmark body',
      extracted_html: '<p>Bookmark body</p>',
      extracted_text: 'Bookmark body',
      extraction_status: 'ok',
    })
    const item = makeItem({
      id: 308,
      feed_kind: 'manual',
      is_saved: true,
      articles: [article],
    })
    const onDeleteSaved = vi
      .fn()
      .mockRejectedValue(new Error('Delete service unavailable'))
    render(
      <StreamList
        {...baseProps([item], {
          openArticles: new Set([308]),
          articlesById: { 308: article },
          onDeleteSaved,
        })}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Delete service unavailable',
    )
    await waitFor(() =>
      expect(
        screen.queryByRole('button', { name: 'Confirm delete' }),
      ).not.toBeInTheDocument(),
    )
    expect(screen.getByRole('button', { name: 'Delete' })).toBeInTheDocument()
  })

  it('TestUnifiedArticlesAndSocialDrawerRendersBelowClusterFooterAndTogglesTogether', async () => {
    vi.useRealTimers()
    const voices: StoryVoicesSummary = {
      total_voices: 4,
      followed_count: 1,
      inline_voices: [
        {
          post_id: 901,
          account_id: 501,
          platform: 'bluesky',
          remote_id: 'at://did:plc:u1/app.bsky.feed.post/1',
          post_url: 'https://bsky.app/profile/alice.bsky.social/post/1',
          handle: 'alice.bsky.social',
          display_name: 'Alice',
          is_followed: true,
          text: 'Important context from the author.',
          match_kind: 'link',
          like_count: 5,
          repost_count: 1,
          reply_count: 0,
          quote_count: 0,
          posted_at: hoursAgo(1),
        },
      ],
      also_voices: [
        {
          account_id: 502,
          platform: 'bluesky',
          handle: 'bob.bsky.social',
          post_url: 'https://bsky.app/profile/bob.bsky.social/post/2',
          is_followed: false,
        },
      ],
    }
    const clusterWithVoices = makeCluster({ voices })
    const itemWithoutVoices = makeItem({ id: 109, headline: 'Quiet story' })
    const onLoadAllVoices = vi.fn().mockResolvedValue(voices)
    const onMuteSocialAccount = vi.fn()
    const onUnmuteSocialAccount = vi.fn()
    const onToggleSubArticles = vi.fn()

    const { rerender } = render(
      <StreamList
        {...baseProps([clusterWithVoices, itemWithoutVoices], {
          defaultSourcesCollapsed: false,
          onToggleSubArticles,
          onLoadAllVoices,
          onMuteSocialAccount,
          onUnmuteSocialAccount,
        })}
      />,
    )

    const card0 = document.querySelector<HTMLElement>('[data-focus-key="item-0"]')!
    const card1 = document.querySelector<HTMLElement>('[data-focus-key="item-1"]')!
    const footer0 = within(card0).getByRole('group', { name: 'Cluster actions' })
    const toggle0 = within(card0).getByTestId('story-context-toggle')
    expect(toggle0).toHaveTextContent('Articles & social')
    expect(toggle0).toHaveTextContent('2 articles')
    expect(toggle0).toHaveTextContent('1 followed')
    expect(toggle0).toHaveTextContent('4 posts')
    expect(toggle0).toHaveAttribute('aria-expanded', 'true')
    expect(footer0.parentElement?.nextElementSibling).toBe(toggle0.closest('section'))
    expect(within(card0).queryByTestId('story-voices-toggle')).not.toBeInTheDocument()
    expect(within(footer0).queryByRole('button', { name: /2 sources/ })).not.toBeInTheDocument()

    const tray0 = within(card0).getByTestId('story-context-tray')
    expect(within(tray0).getByRole('heading', { name: 'Articles' })).toHaveClass('uppercase')
    expect(within(tray0).getByRole('heading', { name: 'Social' })).toHaveClass('uppercase')
    expect(within(tray0).getByText('Techmeme report')).toBeInTheDocument()
    expect(within(tray0).getByText('FT report')).toBeInTheDocument()
    expect(within(tray0).getByText('Important context from the author.')).toBeInTheDocument()
    expect(within(card1).queryByTestId('story-context-toggle')).not.toBeInTheDocument()

    fireEvent.click(within(card0).getByRole('button', { name: 'Show all 4 posts' }))
    await waitFor(() => expect(onLoadAllVoices).toHaveBeenCalledWith('cluster', 500))

    fireEvent.click(within(card0).getByRole('button', { name: 'Mute @alice.bsky.social' }))
    expect(onMuteSocialAccount).toHaveBeenCalledWith(501)
    expect(within(card0).getByText("Muted Alice. Their posts won't appear on stories.")).toBeInTheDocument()
    expect(within(card0).getByText('Techmeme report')).toBeInTheDocument()
    fireEvent.click(within(card0).getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(onUnmuteSocialAccount).toHaveBeenCalledWith(501))
    expect(within(card0).getByText('Important context from the author.')).toBeInTheDocument()

    fireEvent.click(toggle0)
    expect(onToggleSubArticles).toHaveBeenCalledWith(500)

    rerender(
      <StreamList
        {...baseProps([clusterWithVoices], {
          defaultSourcesCollapsed: true,
          onToggleSubArticles,
          onLoadAllVoices,
          onMuteSocialAccount,
        })}
      />,
    )
    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()
    expect(screen.queryByText('Techmeme report')).not.toBeInTheDocument()
    expect(screen.queryByText('Important context from the author.')).not.toBeInTheDocument()

    rerender(
      <StreamList
        {...baseProps([clusterWithVoices], {
          defaultSourcesCollapsed: true,
          expandedClusters: new Set([500]),
          onToggleSubArticles,
          onLoadAllVoices,
          onMuteSocialAccount,
        })}
      />,
    )
    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('Techmeme report')).toBeInTheDocument()
    expect(screen.getByText('Important context from the author.')).toBeInTheDocument()
  })

  it('TestStandaloneArticleSocialPanelUsesSocialHeaderAndDefaultSourcesCollapsed', () => {
    const standaloneWithSocial = makeItem({
      id: 701,
      headline: 'Standalone with social',
      voices: {
        total_voices: 1,
        followed_count: 1,
        inline_voices: [
          {
            post_id: 903,
            account_id: 504,
            platform: 'bluesky',
            remote_id: 'at://did:plc:u4/app.bsky.feed.post/3',
            post_url: 'https://bsky.app/profile/dana.bsky.social/post/3',
            handle: 'dana.bsky.social',
            display_name: 'Dana',
            is_followed: true,
            text: 'Standalone social insight.',
            match_kind: 'link',
            like_count: 3,
            repost_count: 0,
            reply_count: 0,
            quote_count: 0,
            posted_at: hoursAgo(1),
          },
        ],
      },
    })

    const { rerender } = render(
      <StreamList
        {...baseProps([standaloneWithSocial], {
          defaultSourcesCollapsed: false,
        })}
      />,
    )

    const toggle = screen.getByTestId('story-context-toggle')
    expect(toggle).toHaveTextContent('Social')
    expect(toggle).not.toHaveTextContent('Articles')
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    const tray = screen.getByTestId('story-context-tray')
    expect(within(tray).queryByRole('heading')).not.toBeInTheDocument()
    expect(within(tray).getByText('Standalone social insight.')).toBeInTheDocument()

    rerender(
      <StreamList
        {...baseProps([standaloneWithSocial], {
          defaultSourcesCollapsed: true,
        })}
      />,
    )
    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()
  })

  it('TestExpandedArticleRendersVoicesOnlyWhenNotEmbedded', async () => {
    vi.useRealTimers()
    const article = makeArticle({ id: 601, title: 'Standalone with voices' })
    const voices: StoryVoicesSummary = {
      total_voices: 1,
      followed_count: 1,
      inline_voices: [
        {
          post_id: 902,
          account_id: 503,
          platform: 'bluesky',
          remote_id: 'at://did:plc:u3/app.bsky.feed.post/2',
          post_url: 'https://bsky.app/profile/carol.bsky.social/post/2',
          handle: 'carol.bsky.social',
          display_name: 'Carol',
          is_followed: true,
          text: 'Standalone commentary.',
          match_kind: 'link',
          like_count: 2,
          repost_count: 0,
          reply_count: 0,
          quote_count: 0,
          posted_at: hoursAgo(1),
        },
      ],
    }

    const onUnmuteSocialAccount = vi.fn()
    const { rerender } = render(
      <ExpandedArticle
        article={article}
        voices={voices}
        onToggleRead={vi.fn()}
        onToggleSave={vi.fn()}
        onFeedback={vi.fn()}
        onMuteSocialAccount={vi.fn()}
        onUnmuteSocialAccount={onUnmuteSocialAccount}
      />,
    )
    const standaloneToggle = screen.getByTestId('story-context-toggle')
    expect(standaloneToggle).toHaveTextContent('Social')
    expect(standaloneToggle).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByTestId('story-context-tray')).toHaveTextContent('Standalone commentary.')
    fireEvent.click(screen.getByRole('button', { name: 'Mute @carol.bsky.social' }))
    rerender(
      <ExpandedArticle
        article={article}
        voices={{ total_voices: 0, followed_count: 0, inline_voices: [], also_voices: [] }}
        onToggleRead={vi.fn()}
        onToggleSave={vi.fn()}
        onFeedback={vi.fn()}
        onMuteSocialAccount={vi.fn()}
        onUnmuteSocialAccount={onUnmuteSocialAccount}
      />,
    )
    expect(screen.getByText("Muted Carol. Their posts won't appear on stories.")).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(onUnmuteSocialAccount).toHaveBeenCalledWith(503))

    rerender(
      <ExpandedArticle
        article={article}
        voices={voices}
        defaultSourcesCollapsed
        onToggleRead={vi.fn()}
        onToggleSave={vi.fn()}
        onFeedback={vi.fn()}
      />,
    )
    expect(screen.getByTestId('story-context-toggle')).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByTestId('story-context-tray')).not.toBeInTheDocument()

    rerender(
      <ExpandedArticle
        article={article}
        voices={voices}
        embedded
        onToggleRead={vi.fn()}
        onToggleSave={vi.fn()}
        onFeedback={vi.fn()}
      />,
    )
    expect(screen.queryByTestId('story-context-toggle')).not.toBeInTheDocument()

    const standaloneItem = makeItem({
      id: 601,
      headline: 'Standalone with voices',
      articles: [article],
      voices,
    })
    rerender(
      <StreamList
        {...baseProps([standaloneItem], {
          openArticles: new Set([601]),
          articlesById: { 601: article },
        })}
      />,
    )
    expect(screen.getAllByTestId('story-context-toggle')).toHaveLength(1)
  })
})

describe('formatAge', () => {
  it('formats compact deterministic relative buckets', () => {
    const msAgo = (milliseconds: number) =>
      new Date(BASE_NOW.getTime() - milliseconds).toISOString()

    expect(formatAge(BASE_NOW.toISOString())).toBe('now')
    expect(formatAge(msAgo(5 * 60_000))).toBe('5m')
    expect(formatAge(msAgo(4 * 60 * 60_000))).toBe('4h')
    expect(formatAge(msAgo(3 * 24 * 60 * 60_000))).toBe('3d')
    expect(formatAge(msAgo(14 * 24 * 60 * 60_000))).toBe('2w')
    expect(formatAge(msAgo(90 * 24 * 60 * 60_000))).toBe('3mo')
    expect(formatAge(msAgo(365 * 24 * 60 * 60_000))).toBe('1y')
  })
})
