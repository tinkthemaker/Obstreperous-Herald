import { describe, expect, it } from 'vitest'
import type { Article, StreamItem } from '../api/types'
import { fewerIndependentSources, sourceGroupNote } from './sourceGroups'

function story(sources: number, independent?: number | null): StreamItem {
  return { distinct_feed_count: sources, independent_source_count: independent } as StreamItem
}

function article(id: number, feed: string, group?: number, reason?: string): Article {
  return {
    id,
    feed_id: feed.length,
    feed_title: feed,
    source_group_id: group,
    source_group_reason: reason,
  } as Article
}

describe('fewerIndependentSources', () => {
  it('returns the count only when it is known and lower than the sources', () => {
    expect(fewerIndependentSources(story(6, 2))).toBe(2)
    expect(fewerIndependentSources(story(6, 6))).toBeNull()
    expect(fewerIndependentSources(story(6))).toBeNull()
    expect(fewerIndependentSources(story(6, null))).toBeNull()
    expect(fewerIndependentSources(story(1, 1))).toBeNull()
  })
})

describe('sourceGroupNote', () => {
  const reuters = article(1, 'Reuters', 1)

  it('names the original source for each kind of match', () => {
    const note = (reason: string) => {
      const copy = article(2, 'Yahoo', 1, reason)
      return sourceGroupNote(copy, [reuters, copy])
    }
    expect(note('reprint')).toBe('Same text as Reuters')
    expect(note('canonical_url')).toBe('Same article as Reuters')
    expect(note('link_post')).toBe('Links to Reuters')
    expect(note('same_feed')).toBeNull()
    expect(note('something_new')).toBeNull()
  })

  it('says nothing about originals, unknown groups, or a missing original', () => {
    expect(sourceGroupNote(reuters, [reuters])).toBeNull()
    expect(sourceGroupNote(article(2, 'Yahoo'), [reuters])).toBeNull()
    expect(sourceGroupNote(article(2, 'Yahoo', 1, 'reprint'), [])).toBeNull()
  })
})
