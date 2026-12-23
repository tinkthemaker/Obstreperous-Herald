# Design Spec: Compare Coverage and Independent Source Counts

**Date:** 2026-12-21
**Status:** Revision 5. Phases 1 (independent source counts), 2 (compare panel with headlines), and 3 (AI comparison) are built. Ranking (phase 4) waits for the accuracy check in section 3.6.
**Scope:** Two additions to story clusters: a count of how many sources did their own reporting, and an on-demand panel that compares what those sources say.

### Changes in revision 2

- **Reprint test (section 3.2):** quoted passages are removed before comparing, so a column that quotes another article at length no longer counts as a copy. A shared byline or a byline crediting the other outlet now catches shortened syndicated copies that were published first.
- **Link posts (section 3.1):** a short post that mostly quotes and links to an article in the same cluster joins that article's group, as the review suggested.
- **Known limits (section 3.7):** listed in one place and stated in the interface.
- **Near misses (section 3.6):** logged and reported so the thresholds can be tuned.
- **Cost and model limits (section 4.6):** the number of AI calls per comparison is stated and capped, and a model with a small context window gets a clear error instead of a quietly wrong answer.
- **Tests (section 8):** both real-article cases from the review are covered.
- **Decisions (section 2):** resolved as the review recommended.
- **Dependencies (section 7):** the job queue fixes and shared rank formula have landed.

### Changes in revision 3

Made while building phase 1:

- **Measured (section 3.3):** both pairs from the review now group correctly.
- **Grouping is not fully transitive (section 3.1):** link posts and shared feeds no longer connect two outlets' separate reports.
- **Link posts count only the post's words (section 3.1):** the extracted text of a short post comes from the page it links to.
- **Clearing and sweeping (section 3.5):** a periodic sweep replaces the one-time backfill, so it also covers edited feed text and earlier failures.
- **Migrations:** `011_source_groups.sql` holds only the phase 1 columns. The comparison table gets its own migration in phase 3.

### Changes in revision 4

Made while building phase 2:

- **Headlines come from the story itself (section 4.1):** the panel builds them from data the reader already has, so they appear at once and offline. The `GET` response adds only which text was partial, and the grouping for stories cached without one.
- **Order (section 4.1):** earliest report first.
- **Several articles from one feed (section 4.7):** `same_feed_ids` lists them, because they are neither copies nor link posts.
- **One group that is not all copies (section 4.1):** when link posts or further articles from the same feed are included, the panel says every other source repeats or links to one report, not that all carry the same text.
- **Partial text (section 4.3):** a group is partial when no article in it other than a link post has enough feed text to read on its own or its own page's text. For a post with links, Edition fetches the page it links to, so that text does not count. Known limit: Edition does not record which page the text came from, so a feed post with links that was saved by URL is still called a summary after its own page has been fetched.
- **Social feeds (section 4.7):** unrelated links from one social feed are listed together, because they count as one source.
- **Action row (section 6):** labels follow the card's width instead of the window's, because the row already overflowed at 768px with the sidebar open.
- **Response fields (section 4.7):** `GET` returns only what phase 2 can fill in. Phase 3 adds the fields that describe a stored comparison.

### Changes in revision 5

Made while building phase 3:

- **Grouping first (section 4.7):** `POST` groups any ungrouped sources before comparing, because two ungrouped copies would count as sources that agree. If they turn out to be one source, no AI call is made.
- **Whose text (section 4.3):** the text of a page that a post links to is never sent as that post's own text.
- **Conflicts (section 4.5):** a source quoted for more than one position reports them all, so it is not counted for any of them.
- **Statements (section 4.5):** a statement with a link or markup is dropped, and so is one over 200 characters. The prompt asks for 160 to leave room.
- **Quotes (section 4.5):** a quote must start and end between words, so "legal to sell" does not match "illegal to sell". In scripts written without spaces, two characters count as a word.
- **Reading a stored comparison (section 4.8):** the support rules are reapplied with the current source groups, so two sources that turn out to be copies no longer count as agreeing.
- **Single-source check (section 4.7):** `single_source_skipped` says whether the check was `off` or `unavailable`. Turning the setting on marks a comparison made without it outdated. Turning it off hides the section at once.
- **Compared sources (section 4.7):** `comparison.sources` lists the compared articles and whether each text was a summary or cut short.
- **Text limit (section 4.6):** the maximum is 32,000, because 8 sources of 4,000 characters cannot use more. Changing the limit marks a comparison outdated only when different text would be sent.
- **Silently cut input (section 4.6):** current Ollama versions cut long input to about half the context window, which the 6-characters rule catches. Older ones cut it to exactly the window, so a reported count of 2,048 or more that is a multiple of 1,024 and below 1 token per 4 characters also counts as cut.
- **Lost connections (section 4.7):** when a proxy or the network gives up first, the next attempt looks for a finished comparison before asking for a new one. Stopping the server stops comparisons in progress.
- **Service worker (section 4.9):** comparisons are not kept in the API cache, because an older cached reply could replace a newer comparison.
- **Errors (section 4.7):** 422 when the text does not fit the model, 502 when the provider fails or replies with something unusable, and 504 after 3 minutes. An earlier comparison is kept in every case.
- **Nothing verified (section 4.5):** when nothing is left to show and at least one of the model's statements failed the quote and support checks, the panel says that nothing could be confirmed. It does not say that no differences were found, and nothing is stored. A section the reader turned off and entries without text do not count. An empty comparison stored before this rule is treated as never made.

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

## 2. Decisions

Resolved in review:

1. **On demand.** A comparison is generated only when the reader asks. Automatic generation would cost AI calls for stories nobody compares.
2. **Ranking waits for the accuracy check.** The independent count ships as a label first. Ranking uses it only after at least 48 of 50 reviewed merges are true reprints (section 3.6). Near misses are logged so the thresholds can be tuned.
3. **Link posts.** A link post counts as non-independent only when the article it links to is already in the cluster, and only when the post is mostly quotation (section 3.1, rule 4).

Still open:

4. **Byline signal.** Section 3.2 treats a shared byline as evidence of syndication when the text also matches. This means one writer's story published by two outlets counts once. Is that the right call for the feeds you read?
5. **Link post size.** Rule 4 uses 150 words of the post's own text as the limit. The report command shows the posts near that limit so it can be adjusted.

## 3. Independent source count

### 3.1 Grouping rule

Every article in a cluster belongs to one **source group**. Two articles in the same cluster share a group when any of these is true:

1. They have the same canonical URL.
2. They come from the same feed.
3. One is a reprint of the other, as defined in section 3.2.
4. One is a **link post** of the other: A's `linked_urls` include B's URL or canonical URL, and A's feed content has fewer than 150 words after quotations are removed. Extracted text is not counted, because for a short post it comes from the page it links to.

Matches under rules 1 and 3 are transitive: if A matches B and B matches C, all three are one group. The earliest article represents the group, with ties broken by the lowest article ID. Rules 2 and 4 are limited, because a linkblog that covers two outlets' separate reports would otherwise make them look like one source:

- A feed joins two groups only when it published the representative of both. Social link feeds never join groups, because each collects links to many outlets. Groups found only through one social feed add one to the independent count, matching how `distinct_feed_count` treats that feed.
- A link post joins the group of the earliest article it links to and connects it to nothing else. It never represents a group it joined this way.

Rules 1 and 4 ignore home pages and other addresses that are not a specific story.

**When unsure, count sources as independent.** Calling original reporting a copy is worse than missing a reprint.

Rule 4 only applies inside a cluster, so a link post whose target was never fetched stays independent. A long column that quotes and links to the article it discusses keeps its own group because it has far more than 150 words of its own text.

### 3.2 Reprint test

**Step 1: prepare the text.** Choose the HTML the same way `storyBestBody` chooses text: `content_html` when its text is long enough, otherwise `content_html` followed by `extracted_html`. The one difference is that `extracted_html` is ignored for an article with `linked_urls`, because Edition fetches the first linked page for those. Two outlets that cite the same press release would otherwise look like copies of each other. Then:

1. Remove `<blockquote>` and `<q>` elements together with their contents.
2. Convert the rest to plain text with the existing sanitizer helper (`plainTextFromHTML` in `internal/feeds/sanitize.go`, exported or moved as needed).
3. Lowercase the text and split it into words. This is the article's **own text**.

`storyBestBody` cannot be used directly because it returns plain text, and quotation markup is gone by then.

**Step 2: measure containment.** Hash every run of 3 consecutive words in each article's own text. **Containment** of A in B is the share of A's word runs that also appear in B.

**Step 3: decide.** A is a reprint of B when containment of A in B is at least **0.6**, both have at least 60 words of own text, and any of these is true:

- **(a) Similar length:** A has at least half as many words as B.
- **(b) Later copy:** A was published after B.
- **(c) Shared byline:** A and B share a byline, or one byline credits the other's outlet (defined below).

Without (a), (b), or (c), a high containment is not enough. This keeps a short wire story quoted in full inside a later, longer analysis independent: the wire story is completely contained in the analysis, but both are original, and the analysis has its own writer.

**Byline matching.** Split `articles.author` on commas, semicolons, `&`, and the words "and", "with", and "for". Drop a leading "by", lowercase each name, and collapse punctuation and spaces. Then:

- **Shared name:** the same name appears in both bylines. The name must have at least 2 words or at least 6 letters, and must not be a generic label (staff, editors, editorial team, newsroom, news desk, admin, guest author, contributor, unknown).
- **Outlet credit:** a name in one byline equals the other article's feed title, after lowercasing, removing a leading "the", and removing anything after " - ", " | ", or ":". For example, "Ars Technica - All content" becomes "ars technica".

A byline alone never groups articles. One writer often files several separate stories about the same event, and those stay independent unless their text also matches.

Edition stores only the first author an item lists (`pollerAuthorName`). A feed that lists the writer and the outlet as separate authors can therefore lose the outlet credit. The shared name usually still matches.

### 3.3 Cases from review

The reviewer ran the first version of the rule on real articles. It got both of these wrong:

| Pair | First version | Revised rule | Why |
|---|---|---|---|
| MacStories, "Rethinking iOS for Agents" (1,405 words), and Six Colors, "Apple, apps, iOS, and the agentic AI threat" (2,408 words) | Reprint (containment 0.67) | Independent (containment 0.01) | The shared text is Six Colors quoting MacStories. Both articles use blockquotes, so step 1 removes nearly all of the shared runs. |
| Ars Technica (199 words in the feed) and Wired (785 words), both by Dan Goodin, on card skimmers | Independent (containment 0.90) | Reprint, represented by Ars Technica | Wired's byline is "Dan Goodin, Ars Technica", which gives both a shared name and an outlet credit (condition c). |

The revised results were measured on 2026-12-22 with the phase 1 code, on the text in each outlet's feed and, for Wired, the page Edition extracts. After quotations are removed, MacStories has 808 words and Six Colors 1,407. Ars Technica has 197 words and Wired 645. Two pairs do not show how accurate the rule is in general. That is what section 3.6 is for.

### 3.4 Prototype results

From 200 simulated 600-word articles per row, before quotation removal was added:

| Case | Containment | Result at 0.6 |
|---|---|---|
| Reprint with 5% of words changed | 0.80 lowest, 0.86 median | Reprint |
| Reprint with 10% changed | 0.67 lowest, 0.75 median | Reprint |
| Reprint with 15% changed | 0.56 lowest, 0.64 median | Usually a reprint |
| Reprint with 20% changed | 0.47 lowest, 0.55 median | Usually missed |
| Original article quoting 40% of another, without blockquote markup | 0.40 highest | Independent |

Runs of 5 words were also tested and were worse at recognizing edited copies, with a lowest score of 0.50 at 10% changed. Comparing every pair among 40 articles of 1,000 words took 25ms, so no approximate index is needed.

These articles were assembled from this repository's own documentation. The results show how the rule behaves, not how accurate it is on real news. The accuracy check in section 3.6 covers that.

### 3.5 Storage and updates

Migration `011_source_groups.sql` adds:

- `story_cluster_articles.source_group_id INTEGER`: the representative article's ID, or `NULL` if not yet computed.
- `story_cluster_articles.source_group_reason TEXT`: `canonical_url`, `same_feed`, `reprint`, `link_post`, or `NULL` for a representative. The interface and report use it.
- `story_clusters.independent_source_count INTEGER`: `NULL` if not yet computed.

Rules:

- Recompute the whole cluster after an article joins. Read text before opening the write transaction so the single write connection is not held during comparison.
- The count is derived data. If computing it fails, log the error and leave the value `NULL`. Clustering must still succeed.
- Recompute after retention removes a member and after a member's page is fetched. When a feed changes a member's text, or saving an article fetches its page, that member's group is cleared for the sweep to redo.
- A sweep at startup and every 10 minutes recomputes clusters from the last 30 days that have no count or have a member without a group. The first sweep after an upgrade is the backfill. Older clusters stay `NULL`. The sweep needs no AI provider.
- Update `story_clusters.updated_at` only when a group or the count changed, so an unchanged story is not synced again.
- Readers treat `NULL` as "unknown" and fall back to `distinct_feed_count`.

`distinct_feed_count` keeps its current meaning. It also decides which stories get social backlink lookups, and existing API clients read it.

### 3.6 Accuracy check before ranking changes

Add `edition source-groups --days 30 --out report.html`, a local command that lists the pairs it would merge and the near misses it would not, side by side. For each pair it shows own-text word counts, containment in both directions, the bylines, and which condition decided the result. A reviewer labels at least 50 merged pairs and 50 near misses from a real archive.

A **near miss** is a pair with containment from 0.45 to 0.6, or a pair at 0.6 or above that conditions (a) to (c) did not allow. The report also lists link posts between 100 and 200 words of their own text.

During normal grouping, log each near miss at debug level with the two article IDs, the containment, and the deciding condition. Do not log text or bylines. This gives data for tuning without running the report.

Ranking may switch to the independent count when **at least 48 of 50 merged pairs are true reprints**. Missed reprints do not block the change, but they should be recorded. If the check fails, adjust the threshold and repeat it with new pairs.

Once it passes, pass `COALESCE(independent_source_count, distinct_feed_count)` to the shared rank formula (`ranking.RankScore` and `RankScoreAt` in `internal/ranking/score.go`) wherever it is called. A story carried only by reprints then receives no corroboration boost.

### 3.7 Known limits

- **Heavily edited copies count as independent.** A reprint with 20% or more of its words changed is usually missed, so the independent count can be too high. That is the intended direction of error.
- **Inline quotation is not removed.** A column that quotes at length in quotation marks rather than blockquotes can still be merged with its source if it meets condition (a) or (b). Stripping all quoted text would also strip the spokesperson quotes that genuine reprints share, so it is deferred until the report shows how often this happens.
- **Bylines are often missing.** Many feeds send no author. Condition (c) then cannot help, and a shortened copy published first stays independent.
- **Feed excerpts are short.** A feed that sends under 60 words cannot be tested until its full text is fetched. An excerpt under 150 words that links to another article in the story is treated as a link post, even if the full article is original.
- **Languages written without spaces** are split only at punctuation, so articles in them rarely reach 60 words and usually count as independent.

### 3.8 Display

- When the count is known and lower than the number of sources, show **"6 sources, 2 independent"**. Otherwise keep the current label.
- The label is a button that shows or hides an explanation: **"Sources that carry the same text are counted once. Rewritten copies can still count as independent."**
- In the source list, mark each reprint with **"Same text as Reuters"**, each entry with the same canonical URL **"Same article as Reuters"**, and each link post **"Links to Reuters"**, naming the representative source.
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
- Each article gets an equal share of the **comparison text limit** (section 4.6), up to 4,000 characters. The existing overview uses 1,500, which would cut off many facts found lower in a story.
- Record whether each text was truncated or came only from a feed summary. This drives the note in section 4.2.

At the default limit, one comparison sends about 32,000 characters of article text.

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
4. **Really only one.** For each other compared source, make one decider request containing that source's text and every remaining single-source item not attributed to it, one question per item. Drop an item if any other source scores 0.5 or higher. Section 4.6 states the cost.

A matching quote proves the passage exists, not that the statement interprets it correctly. That is why the reader can always see the quote.

If the response is not valid JSON, report an error and store nothing. If the decider is unavailable or rejects its input, leave out the single-source section and say why, because an unverified "only one" claim is the most likely to be wrong.

### 4.6 Cost and model limits

**Calls per comparison.**

| Part | Requests |
|---|---|
| Comparison | 1 to the summary model |
| Single-source check | 0 to 8 to the decider: one per compared source, skipped when there are no single-source items to check against it. Each request asks at most 5 questions. |
| Total | 1 to 9. A story with 3 independent sources and some single-source items typically needs 4. |

The decider is the small yes/no model Edition already calls for topic and story decisions. State this cost in `docs/ai-providers.md` and in the description of the setting below.

**Settings**, under Settings, then AI:

- **Check "only one reports" claims**, on by default. When off, the single-source section is hidden and a comparison costs 1 request.
- **Comparison text limit**, 32,000 characters by default, minimum 8,000, maximum 32,000. Lower it for models with a small context window.

**Models with a small context window.** About 32,000 characters is roughly 8,000 tokens before the prompt and output. Many local models run with less.

- **Rejected input:** when a provider rejects the request as too long (the errors `internal/lunaroute/embeddings.go` already recognizes, plus "context length" and "maximum context"), retry once with each article's share halved, and add **"Compared shortened text"** to the note. If that also fails, store nothing and say: **"This model's context window is too small to compare these sources. Lower the comparison text limit in Settings."**
- **Silently cut input:** Ollama drops prompt text that does not fit the model's context window without returning an error, and Edition does not set `num_ctx`. When a response reports input token usage and it is below 1 token for every 6 characters sent, treat the input as cut. Store nothing and show the same message. `docs/ai-providers.md` should tell Ollama users to set `OLLAMA_CONTEXT_LENGTH` to at least 16384 to use comparisons.
- **No usage reported:** when the provider reports no token usage, Edition cannot detect a silent cut. The quote check in section 4.5 still discards statements whose quotes are not in the supplied text, but a cut can hide shared facts. The note in section 4.2 stays visible in every case.

### 4.7 API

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
  "groups": [{ "article_id": 1, "reprint_ids": [5, 9], "link_post_ids": [12], "same_feed_ids": [], "text": "full | partial" }],
  "comparison": null,
  "shortened": false,
  "single_source_checked": true,
  "single_source_skipped": "off | unavailable, absent when checked",
  "new_source_count": 0,
  "generated_at": null
}
```

- `GET /api/settings/ai` returns `check_single_source` and `comparison_text_limit`. `PUT` changes the ones it is given.
- `independent_source_count` is null while any source in the story is waiting to be grouped.
- Both routes require authentication and send `Cache-Control: no-store`.
- `POST` returns 503 when AI is not configured and 404 for an unknown cluster.
- Two simultaneous requests for one cluster share one generation.
- Generation continues if the browser disconnects, with a 3-minute limit. A phone that locks mid-request finds the result on the next `GET`.
- Add `edition compare <cluster-id> [--generate]` to the CLI. Without `--generate`, it makes no AI call.

### 4.8 Storage and freshness

Phase 3 adds this table in its own migration.

```sql
CREATE TABLE story_comparisons (
	cluster_id INTEGER PRIMARY KEY REFERENCES story_clusters(id) ON DELETE CASCADE,
	input_hash TEXT NOT NULL,
	model TEXT NOT NULL,
	result_json TEXT NOT NULL,
	generated_at TEXT NOT NULL
);
```

`input_hash` covers the compared article IDs, the text sent for each, the prompt, and the model. If it no longer matches, the status is `outdated`. Keep showing the old comparison with **"2 new sources since this comparison"** and an **Update** button. Never regenerate automatically.

If retention deletes a cited article, drop its evidence when reading the comparison and reapply the support rules from section 4.5.

### 4.9 Offline

Save viewed comparisons in the existing `meta` store, as Previous Coverage does. This needs no IndexedDB version change. Offline, the panel shows headlines and any saved comparison, and disables **Compare facts** with a short explanation.

Add `independent_source_count` to synced clusters and `source_group_id` and `source_group_reason` to synced articles. Treat missing values as unknown, so older cached data keeps working.

## 5. Security and privacy

- Article text is untrusted and may contain instructions aimed at the model. The model has no tools, its output must match the fixed structure, and section 4.5 discards unsupported statements.
- Render all AI output as escaped plain text. Do not accept Markdown, HTML, or links. Build links only from stored article URLs.
- Article text goes to the AI provider already configured for summaries, but a comparison can send more of each article than a summary does. Say so in `docs/ai-providers.md`.
- Do not write article text, quotes, bylines, or prompts to logs.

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
| 1 (built) | Source groups, count, labels, sync fields, sweep, near-miss logging, and the report command | Nothing |
| 2 (built) | Compare panel with headlines and reprints, `GET` route, and offline support | Phase 1 |
| 3 (built) | AI comparison, output checks, cost and context handling, settings, `POST` route, prompt setting, and CLI command | Phase 2 |
| 4 | Ranking uses the independent count | Phase 1 and a passed accuracy check |

The job queue fixes this spec depended on have landed (`010_job_retries.sql`), so articles whose AI jobs fail during an outage are retried and grouped. The shared rank formula has also landed, so phase 4 changes one function's input.

## 8. Tests

Fixtures are synthetic text written for the tests. The real articles from section 3.3 are not committed, because their text is copyrighted and this repository is public. They are checked with the report command on a real archive instead.

**Source groups**

- Exact copies, light edits, truncated copies, and copies under 60 words.
- A short wire story quoted in full by a later analysis with a different byline stays independent.
- **Quoted at length (modeled on MacStories and Six Colors):** B is 2,400 words and quotes 60% of A, a 1,400-word article, inside `<blockquote>` elements, with its own commentary around the quotes. The two stay independent. The same quotes inside `<q>` elements also stay independent.
- **Shortened copy published first (modeled on Ars Technica and Wired):** A is a 200-word excerpt published first by "Dan Goodin". B is the 785-word full text published later with the byline "Dan Goodin, Ars Technica" from a feed titled "Wired". They are one group, represented by A. The same pair with only the shared name, or only the outlet credit, is also one group. The same pair with unrelated bylines stays independent.
- The same writer's two different stories about one event stay independent.
- Generic bylines such as "Staff" or "Editors" never count as a shared name.
- A 90-word post that quotes and links to an article in the cluster joins that article's group. A 2,000-word column that quotes and links to the same article stays independent. A short post linking to an article outside the cluster stays independent.
- Same canonical URL, same feed, and a chain where A matches B and B matches C.
- The result is the same regardless of the order in which articles arrive.
- Removing the representative picks a new one and updates the count.
- A failure while grouping does not fail clustering.
- Near misses are logged with IDs, containment, and reason, and never with text.

**Comparison**

- Drops unknown article IDs, invented quotes, single-source items supported by two sources, and conflicts with one position.
- Drops a single-source item when the decider finds it elsewhere, and hides that section when the decider fails or the setting is off.
- Makes at most one decider request per other compared source, never more than 8, and none when there are no single-source items.
- A provider "too long" error triggers one retry with halved text, then the context error.
- Reported input tokens below 1 per 6 characters sent store nothing and show the context error.
- An article containing instructions to the model cannot add an unsupported statement or a link.
- `GET` never calls the AI client. Two simultaneous `POST` requests make one generation.
- A changed article, prompt, or model, or a text limit that changes what is sent, marks the result outdated without regenerating it.

**Interface**

- Panel states: headlines only, loading, ready, outdated, same text, no differences, shortened text, context too small, error, no AI, and offline.
- The info text about independent counts is reachable by keyboard and screen reader.
- Keyboard toggle, focus return, dark mode audit, and layout at 466px.

## 9. Success criteria

1. Both pairs from section 3.3 are grouped as expected in the report from a real archive before phase 1 merges.
2. At least 48 of 50 reviewed merges are true reprints before ranking changes.
3. Opening the panel makes no AI request until the reader asks.
4. In a manual review of 20 real comparisons, every stored quote exists in its source, and at least 9 in 10 statements are fairly supported by their quotes.
5. On a model too small for the configured limit, a comparison shows the context error and stores nothing.
6. Stories without a computed count look and rank exactly as they do today.

## 10. Alternatives considered

- **Detect reprints with embeddings.** Rejected. Edition uses similar embeddings to find articles about the same event, so two original reports can score as high as a reprint.
- **Detect wire bylines such as "Reuters" or "AP".** Rejected as the main rule because many feeds omit them, and original reports often credit a wire service for one detail. Bylines are used only as a supporting condition when the text also matches.
- **Group by byline alone.** Rejected. One writer often files several separate stories about the same event.
- **Remove all text in quotation marks.** Deferred. Genuine reprints share the same spokesperson quotes, so removing them would miss more reprints. Revisit if the report shows inline quoting causing wrong merges.
- **Add comparisons to the existing summary.** Rejected. It would lengthen every summary, spend tokens on stories nobody compares, and mix coverage analysis into text meant to tell the story.
- **Generate from `GET`, as Previous Coverage does.** Rejected because a prefetch or retry could trigger a paid generation.
