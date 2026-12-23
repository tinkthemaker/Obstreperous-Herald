import type {
  Article,
  ClusterComparison,
  ComparisonResult,
  ComparisonStatement,
  StreamItem,
} from '../api/types'

/** One source group: the article that stands for it and those that repeat it. */
export interface HeadlineGroup {
  article: Article
  sameText: Article[]
  sameFeed: Article[]
  linkPosts: Article[]
  /** Edition only has a summary. False when that is not known. */
  partial: boolean
}

export interface HeadlineGroups {
  groups: HeadlineGroup[]
  /** Null while any source is not grouped yet. */
  independentSources: number | null
}

interface GroupIds {
  article_id: number
  reprint_ids: number[]
  same_feed_ids: number[]
  link_post_ids: number[]
}

/** A story can be compared once at least two sources cover it. */
export function canCompare(item: StreamItem): boolean {
  return item.kind === 'cluster' && item.distinct_feed_count >= 2
}

function groupIdsFromArticles(articles: Article[]): GroupIds[] | null {
  const byGroup = new Map<number, GroupIds>()
  const present = new Set(articles.map((article) => article.id))
  for (const article of articles) {
    const groupId = article.source_group_id
    if (groupId == null) return null
    let group = byGroup.get(groupId)
    if (!group) {
      group = {
        article_id: present.has(groupId) ? groupId : article.id,
        reprint_ids: [],
        same_feed_ids: [],
        link_post_ids: [],
      }
      byGroup.set(groupId, group)
    }
    if (article.id === group.article_id) continue
    if (article.source_group_reason === 'link_post') group.link_post_ids.push(article.id)
    else if (article.source_group_reason === 'same_feed') group.same_feed_ids.push(article.id)
    else group.reprint_ids.push(article.id)
  }
  return mergeSharedFeedGroups([...byGroup.values()], articles)
}

/**
 * Joins groups whose articles all come from the same feed. Grouping keeps
 * unrelated links from one social feed apart but counts them as one source,
 * and the list has to agree with that count.
 */
function mergeSharedFeedGroups(groups: GroupIds[], articles: Article[]): GroupIds[] {
  const feedOf = new Map(articles.map((article) => [article.id, article.feed_id]))
  const byFeed = new Map<number, GroupIds>()
  const merged: GroupIds[] = []
  for (const group of groups) {
    const feedId = feedOf.get(group.article_id)
    const related = [...group.reprint_ids, ...group.same_feed_ids, ...group.link_post_ids]
    if (feedId === undefined || related.some((id) => feedOf.get(id) !== feedId)) {
      merged.push(group)
      continue
    }
    const first = byFeed.get(feedId)
    if (first) {
      first.same_feed_ids.push(group.article_id, ...related)
    } else {
      byFeed.set(feedId, group)
      merged.push(group)
    }
  }
  return merged
}

/** False when a comparison was made before the story's articles changed. */
export function coversSameArticles(groups: GroupIds[], articles: Article[]): boolean {
  const ids = new Set(
    groups.flatMap((group) => [
      group.article_id,
      ...group.reprint_ids,
      ...group.same_feed_ids,
      ...group.link_post_ids,
    ]),
  )
  return ids.size === articles.length && articles.every((article) => ids.has(article.id))
}

function byPublished(a: Article, b: Article): number {
  return Date.parse(a.published_at) - Date.parse(b.published_at) || a.id - b.id
}

/**
 * Builds the headline list from the story itself, so it needs no request. The
 * server's grouping fills in only when the story was cached without one.
 */
export function headlineGroups(
  item: StreamItem,
  comparison: ClusterComparison | null,
): HeadlineGroups {
  const articles = [...item.articles].sort(byPublished)
  const byId = new Map(articles.map((article) => [article.id, article]))
  const pick = (ids: number[]): Article[] =>
    ids.flatMap((id) => byId.get(id) ?? []).sort(byPublished)

  let ids = groupIdsFromArticles(articles)
  let independentSources = ids ? (item.independent_source_count ?? null) : null
  if (!ids && comparison && coversSameArticles(comparison.groups, articles)) {
    ids = comparison.groups
    independentSources = comparison.independent_source_count
  }
  ids ??= articles.map((article) => ({
    article_id: article.id,
    reprint_ids: [],
    same_feed_ids: [],
    link_post_ids: [],
  }))

  const partialIds = new Set(
    comparison?.groups
      .filter((group) => group.text === 'partial')
      .map((group) => group.article_id),
  )
  const groups = ids
    .flatMap((group) => {
      const article = byId.get(group.article_id)
      if (!article) return []
      return {
        article,
        sameText: pick(group.reprint_ids),
        sameFeed: pick(group.same_feed_ids),
        linkPosts: pick(group.link_post_ids),
        partial: partialIds.has(article.id),
      }
    })
    .sort((a, b) => byPublished(a.article, b.article))
  return { groups, independentSources }
}

/**
 * Keeps what the loaded articles still support. The server can compare articles
 * that joined the story after this page loaded it.
 */
export function supportedByArticles(
  result: ComparisonResult,
  articles: Article[],
): { result: ComparisonResult; incomplete: boolean } {
  const known = new Set(articles.map((article) => article.id))
  let incomplete = false
  const keep = (statements: ComparisonStatement[], needed: number): ComparisonStatement[] =>
    statements.flatMap((statement) => {
      const evidence = statement.evidence.filter(({ article_id }) => known.has(article_id))
      if (evidence.length < statement.evidence.length) incomplete = true
      return evidence.length >= needed ? [{ ...statement, evidence }] : []
    })
  const supported: ComparisonResult = {
    ...result,
    shared: keep(result.shared, 2),
    single_source: keep(result.single_source, 1),
    conflicts: result.conflicts
      .map((conflict) => ({ ...conflict, positions: keep(conflict.positions, 1) }))
      .filter((conflict) => conflict.positions.length >= 2),
  }
  return { result: supported, incomplete }
}

const NAMES = new Intl.ListFormat('en', { style: 'long', type: 'conjunction' })

export function sourceName(article: Article): string {
  return article.feed_title || 'Source'
}

/**
 * Says what the grouping and any comparison are based on. Edition cannot know
 * what a source left out, so this only ever describes the text Edition has.
 */
export function textBasisNote(
  groups: HeadlineGroup[],
  comparison: ClusterComparison | null = null,
): string {
  return [sourceTextNote(groups), ...comparedTextNotes(groups, comparison)].join(' ')
}

/** Says how much of the available text a comparison used. */
function comparedTextNotes(
  groups: HeadlineGroup[],
  comparison: ClusterComparison | null,
): string[] {
  const result = comparison?.comparison
  if (!comparison || !result) return []
  const notes: string[] = []
  const compared = comparison.compared_source_count ?? 0
  if (comparison.status === 'ready' && compared < groups.length) {
    notes.push(`Compared the ${compared} sources with the most text, of ${groups.length}.`)
  }
  const cut = result.sources.filter((source) => source.truncated)
  if (cut.length > 0 && cut.length === result.sources.length) {
    notes.push('Only the first part of each source was compared.')
  } else if (cut.length > 0) {
    const names = new Map(
      groups
        .flatMap((group) => [group.article, ...group.sameText, ...group.sameFeed])
        .map((article) => [article.id, sourceName(article)]),
    )
    const known = [...new Set(cut.flatMap((source) => names.get(source.article_id) ?? []))]
    if (known.length > 0) {
      notes.push(`Only the first part of ${NAMES.format(known)} was compared.`)
    }
  }
  if (comparison.shortened) notes.push('Compared shortened text.')
  return notes
}

function sourceTextNote(groups: HeadlineGroup[]): string {
  const names = [
    ...new Set(groups.filter((group) => group.partial).map((group) => sourceName(group.article))),
  ]
  const basis = 'Based on the text Edition has.'
  if (names.length === 0) return basis
  return `${basis} ${NAMES.format(names)} provided only ${names.length === 1 ? 'a summary' : 'summaries'}.`
}
