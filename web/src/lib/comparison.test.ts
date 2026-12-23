import { describe, expect, it } from 'vitest'
import type { Article, ClusterComparison, StreamItem } from '../api/types'
import { canCompare, headlineGroups, textBasisNote } from './comparison'

function article(id: number, feed: string, hour: number, group?: number | null, reason?: string): Article {
  return {
    id,
    feed_id: [...feed].reduce((sum, char) => sum * 31 + char.charCodeAt(0), 7),
    feed_title: feed,
    title: `${feed} story`,
    published_at: `2026-12-22T${String(hour).padStart(2, '0')}:00:00Z`,
    source_group_id: group,
    source_group_reason: reason,
  } as Article
}

function story(articles: Article[], independent?: number): StreamItem {
  return {
    kind: 'cluster',
    id: 7,
    distinct_feed_count: articles.length,
    independent_source_count: independent,
    articles,
  } as StreamItem
}

function shape(item: StreamItem, comparison: ClusterComparison | null = null) {
  const { groups, independentSources } = headlineGroups(item, comparison)
  return {
    independentSources,
    groups: groups.map((group) => ({
      id: group.article.id,
      sameText: group.sameText.map((a) => a.id),
      sameFeed: group.sameFeed.map((a) => a.id),
      linkPosts: group.linkPosts.map((a) => a.id),
    })),
  }
}

describe('headlineGroups', () => {
  it('groups the story by itself, earliest report first', () => {
    const item = story(
      [
        article(1, 'The Verge', 9, 1),
        article(2, 'MarketScreener', 7, 4, 'canonical_url'),
        article(3, 'Yahoo News', 6, 4, 'reprint'),
        article(4, 'Reuters', 5, 4),
        article(5, 'Link Blog', 10, 1, 'link_post'),
        article(6, 'Reuters', 8, 4, 'same_feed'),
      ],
      2,
    )
    expect(shape(item)).toEqual({
      independentSources: 2,
      groups: [
        { id: 4, sameText: [3, 2], sameFeed: [6], linkPosts: [] },
        { id: 1, sameText: [], sameFeed: [], linkPosts: [5] },
      ],
    })
  })

  it('lists every article when the grouping is unknown', () => {
    const item = story([article(1, 'A', 5), article(2, 'B', 6)], 1)
    expect(shape(item)).toEqual({
      independentSources: null,
      groups: [1, 2].map((id) => ({ id, sameText: [], sameFeed: [], linkPosts: [] })),
    })
  })

  it('uses the server grouping only when it covers the same articles', () => {
    const comparison: ClusterComparison = {
      cluster_id: 7,
      status: 'same_text',
      independent_source_count: 1,
      groups: [{ article_id: 1, reprint_ids: [2], link_post_ids: [], same_feed_ids: [], text: 'full' }],
    }
    const item = story([article(1, 'A', 5), article(2, 'B', 6)])
    expect(shape(item, comparison)).toEqual({
      independentSources: 1,
      groups: [{ id: 1, sameText: [2], sameFeed: [], linkPosts: [] }],
    })
    const grown = story([...item.articles, article(3, 'C', 7)])
    expect(shape(grown, comparison).groups.map((group) => group.id)).toEqual([1, 2, 3])
    expect(shape(grown, comparison).independentSources).toBeNull()
  })

  it('lists unrelated links from one shared feed as the one source they count as', () => {
    const item = story(
      [
        article(1, 'Links', 5, 1),
        article(2, 'Reuters', 6, 2),
        article(3, 'Links', 7, 3),
        article(4, 'Links', 8, 2, 'reprint'),
      ],
      2,
    )
    expect(shape(item).groups).toEqual([
      { id: 1, sameText: [], sameFeed: [3], linkPosts: [] },
      { id: 2, sameText: [4], sameFeed: [], linkPosts: [] },
    ])
  })

  it('keeps a group whose original is no longer in the story', () => {
    const item = story([article(2, 'B', 5, 99, 'reprint'), article(3, 'C', 6, 99, 'reprint')], 1)
    expect(shape(item).groups).toEqual([{ id: 2, sameText: [3], sameFeed: [], linkPosts: [] }])
  })
})

describe('textBasisNote', () => {
  const group = (feed: string, partial: boolean) => ({
    article: article(1, feed, 5),
    sameText: [],
    sameFeed: [],
    linkPosts: [],
    partial,
  })

  it('names only the sources whose text was partial', () => {
    expect(textBasisNote([group('A', false)])).toBe('Based on the text Edition has.')
    expect(textBasisNote([group('A', false), group('The Verge', true)])).toBe(
      'Based on the text Edition has. The Verge provided only a summary.',
    )
    expect(textBasisNote([group('A', true), group('B', true), group('B', true)])).toBe(
      'Based on the text Edition has. A and B provided only summaries.',
    )
  })
})

describe('canCompare', () => {
  it('needs a story with two sources', () => {
    expect(canCompare(story([article(1, 'A', 5), article(2, 'B', 6)]))).toBe(true)
    expect(canCompare(story([article(1, 'A', 5)]))).toBe(false)
    expect(canCompare({ kind: 'article', distinct_feed_count: 2 } as StreamItem)).toBe(false)
  })
})
