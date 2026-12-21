# Design Spec: Compare Coverage and Independent Source Counts

**Date:** 2026-12-21
**Status:** Proposed, awaiting review. Nothing in this spec has been built.
**Scope:** Two additions to story clusters: a count of how many sources did their own reporting, and an on-demand panel that compares what those sources say.

## 1. Intent

Edition already groups overlapping articles and writes one neutral summary. That summary deliberately avoids discussing the coverage itself, which leaves two questions unanswered:

1. **How many of these sources are really separate?** Six outlets running the same wire story are shown as "6 sources", and the story ranks as if six newsrooms had confirmed it.
2. **How do the sources differ?** Today the reader has to open each article to learn what only one outlet reports or where they disagree.

### Goals

- Show "6 sources, 2 independent" when articles share the same text.
- Let the reader open a comparison showing each source's headline, the facts they share, the facts only one reports, and direct conflicts.
- Make every AI statement traceable to a passage in a named source.
- Spend AI tokens only when the reader asks for a comparison.

### Non-goals

- **Political bias or factuality ratings.** Media Bias/Fact Check's terms prohibit redistribution without permission, and Ad Fontes sells its data. Ratings also describe outlets rather than articles, on a US political scale that fits few personal feed lists.
- **Judging tone, framing, or motive.** The panel compares stated facts only.
- **Reader-defined source labels and coverage gaps.** Both may follow in a later spec.
- **Finding coverage outside the reader's feeds.** Edition can only compare what it has fetched.

## 2. Decisions needed from reviewers

1. **On demand or automatic?** This spec generates a comparison only when the reader asks. Automatic generation would make the panel open instantly but cost one AI call per growing story, most of which would never be read.
2. **When should ranking change?** This spec ships the independent count as a label first. Ranking uses it only after the accuracy check in section 3.4 passes. Is that check strict enough?
3. **Do link posts count as independent?** If a blog's feed item links straight to another outlet's article, this spec counts the two as one source, even if the blog adds a comment. Is that right for the feeds you read?

## 3. Independent source count

### 3.1 Grouping rule

Every article in a cluster belongs to one **source group**. Two articles share a group when any of these is true:

1. They have the same canonical URL.
2. They come from the same feed.
3. One is a reprint of the other, as defined below.

Groups are transitive: if A matches B and B matches C, all three are one group. The earliest article represents the group, with ties broken by the lowest article ID.

**When unsure, count sources as independent.** Calling original reporting a copy is worse than missing a reprint.

### 3.2 Reprint test

Compare the body text chosen by the existing `storyBestBody`, not the title:

1. Lowercase the text, split it into words, and hash every run of 3 consecutive words.
2. Measure **containment**: the share of article A's word runs that also appear in article B.
3. A is a reprint of B when containment is at least **0.6**, both have at least 60 words, and either:
   - A has at least half as many words as B, or
   - A was published after B.

The final condition covers a short wire story quoted in full inside a later, longer analysis. The wire story is completely contained in the analysis, but both are original. Without this condition they would be merged.

Prototype results, from 200 simulated 600-word articles per row:

| Case | Containment | Result at 0.6 |
|---|---|---|
| Reprint with 5% of words changed | 0.80 lowest, 0.86 median | Reprint |
| Reprint with 10% changed | 0.67 lowest, 0.75 median | Reprint |
| Reprint with 15% changed | 0.56 lowest, 0.64 median | Usually a reprint |
| Reprint with 20% changed | 0.47 lowest, 0.55 median | Usually missed |
| Original article quoting 40% of another | 0.40 highest | Independent |

Runs of 5 words were also tested and were worse at recognizing edited copies, with a lowest score of 0.50 at 10% changed. Comparing every pair among 40 articles of 1,000 words took 25ms, so no approximate index is needed.

These articles were assembled from this repository's own documentation. The results show how the rule behaves, not how accurate it is on real news. Section 3.4 covers that.

### 3.3 Storage and updates

Migration `011_source_groups_and_comparisons.sql` adds:

- `story_cluster_articles.source_group_id INTEGER`: the representative article's ID, or `NULL` if not yet computed.
- `story_clusters.independent_source_count INTEGER`: `NULL` if not yet computed.

The [component review plan](https://github.com/tinkthemaker/Obstreperous-Herald/pull/1) reserves migration 010. Whichever lands second takes the next free number.

Rules:

- Recompute the whole cluster after an article joins. Read text before opening the write transaction so the single write connection is not held during comparison.
- The count is derived data. If computing it fails, log the error and leave the value `NULL`. Clustering must still succeed.
- Recompute when retention removes a member, in `recomputeCluster`, and when a member's text is fetched again.
- Backfill clusters from the last 30 days once after upgrade, in small batches. Older clusters stay `NULL`.
- Readers treat `NULL` as "unknown" and fall back to `distinct_feed_count`.

`distinct_feed_count` keeps its current meaning. It also decides which stories get social backlink lookups, and existing API clients read it.

### 3.4 Accuracy check before ranking changes

Add `edition source-groups --days 30 --out report.html`, a local command that lists the pairs it would merge and the closest pairs it would not, side by side. A reviewer labels at least 50 merged pairs and 50 near misses from a real archive.

Ranking may switch to the independent count when **at least 48 of 50 merged pairs are true reprints**. Missed reprints do not block the change, but they should be recorded. If the check fails, adjust the threshold and repeat it with new pairs.

Once it passes, use `COALESCE(independent_source_count, distinct_feed_count)` in every copy of the rank formula. If the component review plan's shared formula lands first, that is one change. A story carried only by reprints then receives no corroboration boost.

### 3.5 Display

- When the count is known and lower than the number of sources, show **"6 sources, 2 independent"**. Otherwise keep the current label.
- In the source list, mark each reprint with **"Same text as Reuters"**, naming the representative source.
- Never hide or collapse a reprint. The reader may prefer or only have access to that outlet.

## 4. Compare coverage

### 4.1 What the reader sees

A **Compare** button appears on story clusters with at least two sources, next to **Previous coverage**. It opens a panel in the card:

```text
Compare coverage                         3 independent sources

HEADLINES
  Reuters         Regulator opens inquiry into chip merger     2h
                  Same text: Yahoo News, MarketScreener
  The Verge       The chip megadeal just hit a wall            1h
  Ars Technica    What the merger probe means for buyers      40m

ALL OR MOST REPORT
  The regulator opened a formal inquiry on Monday.
  Reuters, The Verge, Ars Technica

ONLY ONE REPORTS
  The companies offered to sell two factories.
  Reuters

SOURCES DISAGREE
  Deal value
    $14 billion      Reuters, Ars Technica
    $12.5 billion    The Verge

Based on the text Edition has. The Verge provided only a summary.
```

- **Headlines** need no AI. They appear immediately, including offline and on servers with no AI provider.
- The three AI sections appear after the reader selects **Compare facts**. While waiting, show progress in the panel and keep the headlines usable.
- Selecting a source name opens that article in the list below. Selecting a statement shows the supporting quote.
- Omit empty sections. If all three are empty, say **"No clear differences found in the text available."**
- If every article is in one source group, skip the AI call and say **"All 5 sources carry the same text."**

### 4.2 Wording rule

Edition often has only an excerpt, so it cannot know what an outlet left out. The interface and prompt must never say a source "omitted", "ignored", or "failed to mention" something. The heading is **Only one reports**, and the note about available text is always visible. Name the sources whose text was partial.

### 4.3 Input

- Use one article per source group: the one with the most text.
- Send at most 8 articles. When there are more, prefer the most text, then the newest, and state how many were compared.
- Send up to 4,000 characters per article. The existing overview uses 1,500, which would cut off many facts found lower in a story.
- Record whether each text was truncated or came only from a feed summary. This drives the note in section 4.2.

At the maximum, one comparison sends about 32,000 characters.

### 4.4 Output contract

A new editable prompt, `story_comparison`, returns:

```json
{
  "shared":        [{ "text": "...", "evidence": [{ "article_id": 1, "quote": "..." }] }],
  "single_source": [{ "text": "...", "evidence": [{ "article_id": 2, "quote": "..." }] }],
  "conflicts":     [{ "subject": "...", "positions": [{ "text": "...", "evidence": [{ "article_id": 1, "quote": "..." }] }] }]
}
```

Limits are 5 shared items, 5 single-source items, and 3 conflicts. Statements are plain text of at most 200 characters.

### 4.5 Checking the output

The server checks the response before storing it, regardless of how the prompt was edited:

1. **Known sources.** Drop evidence whose article ID was not in the input.
2. **Real quotes.** Drop evidence whose quote does not appear in that article's supplied text, after normalizing whitespace, case, and quotation marks. Quotes must be 4 to 40 words.
3. **Enough support.** A shared item needs evidence from at least 2 sources. A single-source item needs exactly 1. A conflict needs at least 2 positions from different sources. Drop anything else.
4. **Really only one.** For each remaining single-source item, ask the existing decider model whether each other source's text states the same fact. Send all items for a source in one request, so this adds at most 8 requests. Drop the item if any other source scores 0.5 or higher.

A matching quote proves the passage exists, not that the statement interprets it correctly. That is why the reader can always see the quote.

If the response is not valid JSON, report an error and store nothing. If the decider is unavailable, leave out the single-source section and say so, because an unverified "only one" claim is the most likely to be wrong.

### 4.6 API

| Request | Behavior |
|---|---|
| `GET /api/clusters/{id}/comparison` | Returns headlines, source groups, and any stored comparison. Never calls an AI model. |
| `POST /api/clusters/{id}/comparison` | Generates and stores a comparison, then returns the same shape. |

```json
{
  "cluster_id": 7,
  "status": "none | ready | outdated | same_text",
  "ai_available": true,
  "independent_source_count": 4,
  "compared_source_count": 4,
  "groups": [{ "article_id": 1, "reprint_ids": [5, 9], "text": "full | partial" }],
  "comparison": null,
  "new_source_count": 0,
  "generated_at": null
}
```

- Both routes require authentication and send `Cache-Control: no-store`.
- `POST` returns 503 when AI is not configured and 404 for an unknown cluster.
- Two simultaneous requests for one cluster share one generation.
- Generation continues if the browser disconnects, with a 3-minute limit. A phone that locks mid-request finds the result on the next `GET`.
- Add `edition compare <cluster-id> [--generate]` to the CLI. Without `--generate`, it makes no AI call.

### 4.7 Storage and freshness

```sql
CREATE TABLE story_comparisons (
	cluster_id INTEGER PRIMARY KEY REFERENCES story_clusters(id) ON DELETE CASCADE,
	input_hash TEXT NOT NULL,
	model TEXT NOT NULL,
	result_json TEXT NOT NULL,
	generated_at TEXT NOT NULL
);
```

`input_hash` covers the compared article IDs, their text, the prompt, and the model. If it no longer matches, the status is `outdated`. Keep showing the old comparison with **"2 new sources since this comparison"** and an **Update** button. Never regenerate automatically.

If retention deletes a cited article, drop its evidence when reading the comparison and reapply the support rules from section 4.5.

### 4.8 Offline

Save viewed comparisons in the existing `meta` store, as Previous Coverage does. This needs no IndexedDB version change. Offline, the panel shows headlines and any saved comparison, and disables **Compare facts** with a short explanation.

Add `independent_source_count` to synced clusters and `source_group_id` to synced articles. Treat missing values as unknown, so older cached data keeps working.

## 5. Security and privacy

- Article text is untrusted and may contain instructions aimed at the model. The model has no tools, its output must match the fixed structure, and section 4.5 discards unsupported statements.
- Render all AI output as escaped plain text. Do not accept Markdown, HTML, or links. Build links only from stored article URLs.
- Article text goes to the AI provider already configured for summaries, but a comparison can send more of each article than a summary does. Say so in `docs/ai-providers.md`.
- Do not write article text, quotes, or prompts to logs.

## 6. Interface requirements

- Follow `StoryCard` and `PreviousCoveragePanel` patterns for loading, errors, dark mode, and 44px touch targets on small screens.
- The action row must fit at 466px without wrapping or horizontal scrolling. If **Compare** does not fit, move it into the sources area rather than shrinking the targets.
- Do not use color alone to show agreement or conflict.
- Announce progress and completion to screen readers, and return focus to the button when the panel closes.
- Use `c` to toggle the panel on a focused story. The key is unused today. Add it to the shortcuts dialog and `README.md`.

## 7. Delivery

Each phase is useful on its own and ships as a separate PR.

| Phase | Contents | Depends on |
|---|---|---|
| 1 | Source groups, count, labels, sync fields, backfill, and the report command | Nothing |
| 2 | Compare panel with headlines and reprints, `GET` route, and offline support | Phase 1 |
| 3 | AI comparison, output checks, `POST` route, prompt setting, and CLI command | Phase 2 |
| 4 | Ranking uses the independent count | Phase 1 and a passed accuracy check |

The job queue fixes in the [component review plan](https://github.com/tinkthemaker/Obstreperous-Herald/pull/1) should land first. Today, articles whose AI jobs fail during an outage are never grouped, so they would be missing from both the count and the comparison.

## 8. Tests

**Source groups**

- Exact copies, light edits, truncated copies, and copies under 60 words.
- A short wire story quoted in full by a later analysis stays independent.
- Same canonical URL, same feed, and a chain where A matches B and B matches C.
- The result is the same regardless of the order in which articles arrive.
- Removing the representative picks a new one and updates the count.
- A failure while grouping does not fail clustering.

**Comparison**

- Drops unknown article IDs, invented quotes, single-source items supported by two sources, and conflicts with one position.
- Drops a single-source item when the decider finds it elsewhere, and hides that section when the decider fails.
- An article containing instructions to the model cannot add an unsupported statement or a link.
- `GET` never calls the AI client. Two simultaneous `POST` requests make one generation.
- A changed article, prompt, or model marks the result outdated without regenerating it.

**Interface**

- Panel states: headlines only, loading, ready, outdated, same text, no differences, error, no AI, and offline.
- Keyboard toggle, focus return, dark mode audit, and layout at 466px.

## 9. Success criteria

1. At least 48 of 50 reviewed merges are true reprints.
2. Opening the panel makes no AI request until the reader asks.
3. In a manual review of 20 real comparisons, every stored quote exists in its source, and at least 9 in 10 statements are fairly supported by their quotes.
4. Stories without a computed count look and rank exactly as they do today.

## 10. Alternatives considered

- **Detect reprints with embeddings.** Rejected. Edition uses similar embeddings to find articles about the same event, so two original reports can score as high as a reprint.
- **Detect wire bylines such as "Reuters" or "AP".** Rejected as the main rule because many feeds omit them, and original reports often credit a wire service for one detail.
- **Add comparisons to the existing summary.** Rejected. It would lengthen every summary, spend tokens on stories nobody compares, and mix coverage analysis into text meant to tell the story.
- **Generate from `GET`, as Previous Coverage does.** Rejected because a prefetch or retry could trigger a paid generation.
