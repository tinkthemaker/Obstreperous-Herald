import type { Article, StreamItem } from '../api/types'

export const INDEPENDENT_SOURCES_HELP =
  'Sources that carry the same text are counted once. Rewritten copies can still count as independent.'

/**
 * Returns how many of a story's sources are independent, or null when that is
 * not known yet or every source is.
 */
export function fewerIndependentSources(item: StreamItem): number | null {
  const count = item.independent_source_count
  if (count == null || count < 1 || count >= item.distinct_feed_count) return null
  return count
}

/**
 * Describes how an article repeats another source in the same story, or
 * returns null when it is original or nothing is known.
 */
export function sourceGroupNote(article: Article, members: Article[]): string | null {
  if (!article.source_group_reason || article.source_group_id == null) return null
  const original = members.find((member) => member.id === article.source_group_id)
  if (!original || original.id === article.id || !original.feed_title) return null
  switch (article.source_group_reason) {
    case 'reprint':
      return `Same text as ${original.feed_title}`
    case 'canonical_url':
      return `Same article as ${original.feed_title}`
    case 'link_post':
      return `Links to ${original.feed_title}`
    default:
      return null
  }
}
