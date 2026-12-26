# Changelog

All notable user-facing changes to Edition are documented here. **Settings -> Releases** renders these release notes directly from this file, including offline.

## 2026-12-26: Independent-Source Ranking, Schedules, AI Usage Ledger, Backup, Rules, Feed Health, Webhooks, Outfeeds, Ask, MCP, and HN/Lobsters

### Added
- **Ask My Archive (`POST /api/search/ask`):** Combines hybrid archive search with strict verbatim quote verification (reusing **Compare facts** quote checking) and drops any claim whose quotes are not present in the retrieved articles.
- **Built-in MCP stdio server (`edition mcp`):** Exposes `edition_latest`, `edition_search`, `edition_ask`, `edition_stream`, `edition_article`, `edition_compare`, and `edition_save_url` over JSON-RPC 2.0 stdio with zero external dependencies.
- **Hacker News and Lobsters discussion connectors:** Public backlink connectors (`POST /api/social/sources/discussions` with `platform: "hn" | "lobsters"`) plug directly into Edition's **Articles & social** drawer with canonical URL matching.
- **Outbound signed webhooks:** Migration `015_webhooks.sql` adds encrypted-secret HMAC-SHA256 webhooks (`X-Edition-Signature: sha256=...`) delivered through the SSRF-safe HTTP client and durable job queue (`edition.generated`, `story.breaking`, `topic.matched`, `article.saved`, `feed.failing`). Manage via session-authenticated `/api/webhooks` and `POST /api/webhooks/{id}/test`.
- **Saved-to-Markdown export:** `GET /api/saved/{id}/markdown` exports a saved article with valid YAML frontmatter, personal notes, topics, and clean readable body text.
- **Outbound Atom 1.0 feeds:** Authenticated `/feeds/out/editions.xml`, `/feeds/out/saved.xml`, and `/feeds/out/topic/{slug}.xml` expose Edition's digests, bookmarks, and topic streams as standards-compliant Atom feeds.
- **Pre-AI filter and routing rules:** Added deterministic `feed_rules` (`title_regex`, `url_regex`, `author_regex`, `min_words`, `max_words`) with actions `drop_before_embed`, `auto_mark_read`, `auto_save`, and `assign_topic`, applied in the poller before hydration/embedding. Manage and dry-run them via `/api/rules` and `POST /api/rules/preview`.
- **Feed health diagnostics and self-healing:** Added `GET /api/feeds/health?stale_days=90` classifying subscribed feeds as `healthy`, `failing`, `stale`, or `paused`. The poller now auto-updates `feeds.url` on permanent `301`/`308` redirects (preserving SSRF guards) and attempts unambiguous RSS rediscovery on the 3rd consecutive `404`.
- **Wall-clock edition schedules and weekly cadence:** Configure `EDITION_SCHEDULE` (comma-separated `HH:MM` in `EDITION_TIMEZONE`) for predictable daily editions, `EDITION_WEEKLY_SCHEDULE` (for example `sun 08:00`) for a 7-day weekly digest (`?cadence=weekly` on `/api/editions`, `/api/editions/latest`, and `/api/editions/refresh`), and `EDITION_LLM_CONCURRENCY` to cap concurrent topic brief and LLM calls.
- **AI usage ledger and daily token budget guard:** Added `ai_usage_daily` telemetry recording per-role, provider, and model requests, errors, HTTP `402`/`429` counts, input/output tokens, and latency, exposed via `GET /api/stats/ai`. Setting `EDITION_AI_DAILY_TOKEN_BUDGET` pauses further AI requests as transient retries once today's UTC token budget is reached.
- **`edition backup`:** Added atomic online SQLite backups via `VACUUM INTO` (`edition backup [--overwrite] [--json] <dest-path>`).

### Changed
- **Independent-source ranking:** Ranked streams, Front Page candidate selection, and offline PWA ranking now corroborate story clusters by `independent_source_count`, falling back to `distinct_feed_count` until counted.

## 2026-12-23: Clearer Comparison Errors

### Fixed
- **"No clear differences" when nothing could be checked:** If an AI model returned statements for **Compare facts** but none of them passed the checks against the articles, the panel said the sources had no clear differences. It now says that nothing could be confirmed, keeps any earlier comparison, and lets you try again. Empty comparisons made before this update are no longer shown, so you can run them again.

## 2026-12-22: Independent Source Counts and Compare

### Added
- **Compare facts:** With AI set up, the **Compare** panel has a **Compare facts** button. It lists what the sources agree on, what only one of them reports, and where they disagree, each with the sources behind it. Select a statement to see the exact passages it rests on. Edition drops any statement whose quotes are not in the articles, and checks "only one reports" claims against the other sources. It runs only when you ask, results are saved for offline reading, and **Update** appears when the story gains sources.
- **AI settings:** **Settings -> AI** has two choices for comparisons: whether to check "only one reports" claims, which adds up to 8 small requests, and how much article text to send. Lower the text limit for a local model with a small context window. The comparison prompt is editable under **Prompts**.
- **`edition compare`:** Prints how a story's sources compare. Add `--generate` to ask the AI for a new comparison.
- **Compare coverage:** Stories with at least two sources have a **Compare** button. It lists each independent source's headline, earliest first, with the outlets that carry the same text or only link to it underneath. Select a source to open its article in the list below. The panel also says which sources provided only a summary. The headlines need no AI and work offline, and the panel opens with `c` on the focused story.
- **Independent source counts:** When several sources in a story carry the same text, Edition now shows, for example, "6 sources, 2 independent". Select the label to see what that means. In the article list, copies are marked "Same text as Reuters", and short posts that only point to another article are marked "Links to Reuters". Copies are never hidden, and story ranking has not changed. Stories from the last 30 days are counted after you upgrade, without using AI.
- **`edition source-groups`:** Writes a side-by-side report of the articles Edition treats as copies and the ones it nearly did, so you can check the counts against your own feeds.

### Fixed
- **Story buttons cut off on tablets:** The row of buttons under a story ran past the edge of the card when the sidebar left little room. It now switches to shorter labels and a **Tune** button when the card is narrow.

## 2026-12-21: Background Work Survives AI Outages

### Added
- **Use almost any AI service:** Set a role's provider to `openai` to use any service or local server that offers `/chat/completions`, such as OpenRouter, OpenAI, LM Studio, or llama.cpp. It works for story decisions, summaries, and embeddings, and each role can use a different one. See `docs/ai-providers.md` for setup and how chat models compare with a dedicated decision model.
- **`edition retry-jobs`:** Gives background jobs that failed for good a fresh start, so articles left ungrouped by an earlier AI outage can be grouped. Use `--kind` to pick one kind of job and `--dry-run` to only count them.
- **Content-Security-Policy headers:** Edition now sends a `Content-Security-Policy` header on the app shell (`index.html`, `/`, and client-side routes) and on the service worker (`/sw.js`). Inline scripts are blocked except for the SHA-256 hash of Edition's own pre-paint theme script, computed from the served `index.html` at startup, while keeping Google Fonts, feed images, and offline sync working.
- **Failed and delayed job health counts:** `/api/health` now reports `failed_jobs` and `delayed_jobs` counts alongside `pending_jobs` without exposing error text, URLs, or payloads.

### Changed
- **Consistent story ranking everywhere:** The reading stream, Front Page candidate selection, and offline reading now share one ranking formula, including the boost from followed, unmuted social accounts.
- **Offline social boost syncing:** Synced articles and story clusters now include `followed_sharer_count`, existing offline caches run one automatic full sync on upgrade to backfill it (defaulting to 0 until that finishes), and delta sync updates stories when backlink, semantic, or direct cluster attachments and author follow or mute states change.
- **Lazy-loaded Settings and topic manager:** **Settings** (including release notes) and **Manage topics** now load on demand instead of slowing down initial startup, and their split chunks are still precached for offline use.
- **Automatic finished job cleanup:** Edition now deletes `done` jobs after 7 days and `failed` jobs after 30 days at startup and daily in batches of 1,000, even when article retention is disabled, without deleting articles. `edition prune` uses the same limits.

### Fixed
- **Docker builds:** `docker compose up -d --build` works again. It had been failing because the image build was missing a file.
- **Lost work during AI outages:** Edition used to give up on an article after about 15 seconds of AI provider trouble and never grouped it into stories or topics. It now keeps trying for up to 7 days, including when a key is rejected or a quota runs out, and retries right away after a restart.
- **Recovery after server upgrades:** If a tab stays open across an Edition upgrade and tries to open a dialog whose script was replaced, Edition now shows a **Reload** prompt with a **Close** button instead of a blank screen.
- **Deleted saved articles lingering in background sync:** The service worker now builds from the shared offline sync modules instead of a hand-maintained copy, so background and periodic sync remove deleted saved articles from offline storage just like foreground sync does.
- **Contained background panics:** Unexpected panics in a background job handler or feed poll no longer crash the server. Affected jobs record a failure and stop after 5 attempts (including jobs interrupted by a process crash on restart), and panicking feeds back off normally while other feeds keep updating.
- **Background sync reporting success when it had not finished:** Since the service worker started using the shared offline code, a background sync that could not save to offline storage, or that ran while the device was offline, finished as a success, so the browser did not retry it and queued read or save changes waited until Edition was opened again. Those syncs now fail so the browser tries again. Offline storage also releases its connection when a newer version of Edition needs to upgrade it.
- **Duplicate or missing articles after the feed library update:** Some RSS entries with no ID or link of their own (only an `atom:link`) came back as new unread copies, losing their read and saved state. A new RSS entry whose ID differed from an older one only by URL escaping could also be skipped. Edition now matches each entry to its old ID only in the ways the previous feed library actually produced it.
- **Healthy jobs blamed for a crash:** When the server was killed outright (for example, out of memory), every background job that was running lost one of its 5 attempts, so a job that kept crashing the server could take healthy jobs down with it. Edition now charges a crash only to a job that was running alone, and after a crash it retries the interrupted jobs one at a time before starting other work, so a repeat crash points at the job that caused it.

## 2026-12-19: v2026.12.19 - Agent CLI, Hybrid Search, Retention Cleanup, OIDC, Pluggable AI, and Image Viewer

### Added
- **Agent-forward HTTP CLI and hybrid archive search:** Added `GET /api/search` (`fts`, `semantic`, and Reciprocal Rank Fusion `hybrid` modes across all archive scopes including story clusters and saved bookmarks) and a full HTTP-backed `edition` CLI (`auth`, `health`, `save`, `saved`, `edition`, `stream`, `search`, `article`, `cluster`, `feedback`, `coverage`, `feeds`, `topics`, `prompts`, `schema`, `agent-guide`) with auto-JSON/NDJSON, compact summaries, `--fields` projection, stdin batching, `--dry-run` safety previews, and deterministic exit codes.
- **Automatic retention cleanup and `edition prune`:** Added opt-in retention limits (`EDITION_RETENTION_DAYS`, `EDITION_UNREAD_RETENTION_DAYS`, `EDITION_SOCIAL_RETENTION_DAYS`, `EDITION_RETENTION_VACUUM`), a daily background pruning job, and the `edition prune` CLI command (`--dry-run`, `--vacuum`, `--json`) that removes old unsaved articles and unreferenced social posts while keeping FTS5, embeddings, live vector search, story clusters, and client sync state consistent. Saved items and manual bookmarks are never deleted.
- **OpenID Connect sign-in:** Configure `EDITION_OIDC_ISSUER`, a client ID, and `EDITION_OIDC_ALLOWED_USERS` to sign in through an identity provider (such as Kanidm, Authentik, or Keycloak) using the authorization code flow with PKCE. Email username claims require a verified email (`email_verified=true`), first sign-in bootstraps the owner account, and `EDITION_OIDC_ONLY=true` disables password and passkey sign-in and hides those controls in **Settings -> Account**.
- **Independent AI providers per role:** Choose LunaRoute or Ollama (local or hosted) separately for embeddings, story and topic decisions, and briefing generation via `EDITION_EMBED_PROVIDER`, `EDITION_DECIDER_PROVIDER`, and `EDITION_LLM_PROVIDER` (see `docs/ai-providers.md`). Ollama embeddings are stored under an `ollama/` namespace so existing vectors stay intact, and `OLLAMA_API_KEY` is only sent to `https://` endpoints.
- **Fullscreen article image viewer:** Click or tap article images to expand them fullscreen with pinch, wheel, double-click, and keyboard zoom and drag-to-pan, while leaving tiny icons, broken images, and non-image hyperlinks untouched.
- **Local OPML import before account setup:** Run `edition import-opml` with a file path or standard input (`-`) to preload subscriptions and folders into the local SQLite database while keeping first-run account setup available to the owner.

### Changed
- **Docker Compose loopback default:** `compose.yaml` now binds Edition to `127.0.0.1:8080` by default. Set `EDITION_HOST_IP` to publish on another host interface and `EDITION_PORT` to choose a different host port.
- **Saved defaults to All:** Opening **Saved** now shows all saved articles by default (including articles saved while reading), while the **Unread** toggle still filters to unread saves.

### Fixed
- **Private link sharing:** The PWA share target now submits via `POST /share` and the updated bookmarklet uses a URL fragment with `noreferrer,noopener`, keeping shared URLs and titles out of HTTP request URLs, `Referer` headers, and Cache Storage. Copy the updated bookmarklet from **Settings -> Capture**.
- **Feed discovery log privacy:** Failed feed discovery lookups now log a safe failure category without recording private subscription URLs, credentials, or upstream redirect details.
- **Recluster topic assignment:** `edition recluster` now runs topic assignment after topic discovery in both full and `--topics-only` modes so freshly discovered topics populate `article_topics` before ranking and edition generation.
- **Tablet card footer and header layout:** The mobile-only **Tune** button now stays hidden on tablet and desktop widths, and the desktop header wraps cleanly at tablet widths so **Mark all as read**, search, and feed actions stay visible without clipping.

## 2026-12-10: Social Links Mark-All-Read

### Fixed
- **Mark all as read on Social Links:** Clicking **Mark all as read** in the combined **Social Links** view now marks all qualifying social articles and social story clusters read cleanly (with Undo support) while leaving unrelated RSS feeds, Saved articles, muted authors, and unfollowed backlinks untouched.

## 2026-12-09: Native Feedback Integration, Social Link Feeds, and Unified Settings

### Added
- **One-step Feedback connection:** Paste any Feedback feed, OPML, or base URL with feed token under **Settings -> Social** to auto-discover X, Threads, and LinkedIn sources, toggle individual sources, keep per-source conditional polling watermarks, and preserve follow-graph and reply/mention semantics.
- **First-class per-platform social link feeds:** Outbound web links shared on X, Threads, LinkedIn, and Bluesky surface as dedicated feeds (`X Links`, `Threads Links`, `LinkedIn Links`, `Bluesky Links`) under the **Social Links** category in the sidebar, supporting unread counts, mark-all-as-read, and offline PWA sync.
- **JSON Feed social sources:** Connect standalone JSON Feed 1.1 social feeds under **Settings -> Social** with AES-GCM encrypted feed URL storage, redacted URL display, conditional `ETag`/`Last-Modified` polling, author follow toggles, repost/reply filters, and `LinkedIn` and `JSON Feed` labels in **Articles & social**.
- **Atom related link extraction and in-place entry updates:** Atom feeds now extract `<link rel="related">` URLs ahead of inline links and update existing articles in place when `<updated>` advances while preserving read and saved state.

### Changed
- **Unified Settings workspace:** Merged **Manage feeds** (`Feeds` and `Social`) into a single responsive **Settings** dialog (`Feeds`, `Social`, `Reading`, `Prompts`, `Capture`, `Account`, `Releases`) with one **Settings** button in the sidebar footer, a quick **+** add-feed shortcut beside **Feeds**, and a **Social settings** header button on social link feeds.

## 2026-12-07: v2026.12.07 - Articles & Social, Shared Links, and Social Clustering

### Added
- **Versioned releases and CLI version command:** Added CalVer `v2026.12.07` builds for Linux and macOS (`amd64` and `arm64`), an `edition version` (`--version` / `-v`) CLI command, a `version` field on `/api/health`, and a release version badge inside **Settings -> Releases**.
- **Bluesky (ATProto) following links and social context:** Connect your Bluesky handle and an App Password under **Manage Feeds -> Social** (supporting both `bsky.social` and custom PDS hosts) to pull outbound links shared by people you follow, deduplicate them against RSS and Saved articles, boost multi-sharer stories in ranking, configure **Social scope**, and browse shared links in a dedicated **Social Links** view.
- **Unified collapsible Articles & social drawer beneath stories:** Stories show one collapsible **Articles & social** drawer (inspired by Nerdticker) directly below the action bar, combining member articles and social posts on one editorial timeline with followed and post counts, provenance verbs (`linked it`, `quoted it`, `discussing it`), an **Also passed along by** corroboration line for bare link shares, **Show all posts** expansion, reversible inline account muting with **Undo**, and a single **Collapse articles & social** option under **Settings -> Reading**.
- **Linkless social reaction clustering:** Substantive linkless Bluesky posts from people you follow are embedded and matched to related stories and topics using a customizable `social_story_match` prompt under **Settings -> Prompts**, appearing in the **Social** section with a `discussing it` label.
- **Provider-agnostic social ingestion API:** Added `POST /api/social/ingest` and provider-agnostic social tables so Mastodon, X, Threads, and other collectors can plug into the same **Articles & social** drawer and **Social Links** pipeline later.

## 2026-12-05: Release notes, Dark mode, and Passkey sign-in

### Added
- **Release notes in Settings:** Read Edition's changelog directly inside **Settings -> Releases**, bundled into the app so it works offline too.
- **Dark mode and Match-device mode:** Added a WCAG AA+ editorial dark palette, smoked Liquid Glass mobile chrome, zero-flash pre-paint boot, dynamic `<meta name="theme-color">` updates, and a **Theme** selector (`Match device`, `Light`, `Dark`) under **Settings -> Appearance**.

### Changed
- **Public site refresh:** Updated the Edition marketing site templates, bundled Inter typography, and refreshed live product captures.

### Fixed
- **Passkey sign-in on signed-out visits:** `GET /api/auth/status`, `/api/auth/logout`, and `/api/auth/logout-all` now report enrolled passkeys while signed out so **Sign in with Passkey** appears immediately on the login screen.

## 2026-12-01: First-run onboarding, Passkeys, Device Codes, and Tailscale HTTPS

### Added
- **First-run account onboarding:** Authentication is enabled by default (`EDITION_AUTH_DISABLED=true` opts out locally). New installs lock protected routes until an owner creates a username and password in the web UI, with persistent SQLite session signing secrets and `edition reset-password` CLI recovery.
- **WebAuthn passkeys:** Enroll Face ID, Touch ID, or password-manager passkeys right after any non-passkey login, sign in with one tap over HTTPS, and manage passkeys, passwords, or **Sign out everywhere** under **Settings -> Account**.
- **RFC 8628 device-code auth for API clients:** CLI tools and scripts can request a short code via `POST /api/auth/device/start`, send you to `/device?code=...` for browser approval, and receive a revocable Bearer API token without pasting passwords.
- **Per-IP rate limiting and privilege separation:** Added sliding-window rate limits on login, passkey, and device-code routes, and restricted account, token, and passkey management to browser sessions (`403` for Bearer tokens).
- **Tailscale HTTPS serving:** Added `EDITION_PUBLIC_URL` support so Edition runs cleanly behind `tailscale serve --https=443` with Secure Context WebAuthn origins and `Secure` session cookies.

### Changed
- **Offline cache hygiene:** Bumped the Service Worker API cache to `v3`, excluded `/api/settings/` and `/device` navigations from caching, and made logout unconditionally clear IndexedDB, Cache Storage, and in-flight syncs even when offline.

## 2026-11-30: Read-It-Later Queue, API Tokens, and Non-Destructive Unsubscribe

### Added
- **Read-It-Later capture queue:** Save any web URL directly into Edition from the inline **Save URL** bar, Quick Switcher, Apple Shortcuts, PWA Share Target, browser bookmarklet, or `POST /api/saved`, with full Readability HTML extraction, personal notes, refetch, and an unread-first **Saved** view.
- **Personal API tokens:** Create, copy once, and revoke `ed_...` Bearer tokens under **Settings -> Capture** alongside ready-to-copy iOS Shortcut and bookmarklet snippets.

### Changed
- **Instant non-destructive unsubscribe:** Unsubscribing soft-marks a feed (`unsubscribed_at`) instead of deleting historical posts, keeps old saved and read stories intact, excludes unsubscribed feeds from future Front Page editions, and shows clear confirmation loading states.

## 2026-11-29: Pure-Go SQLite Migration, Front Page Editions, and iPhone Duo Polish

### Added
- **Front Page dated editions:** Replaced the horizontal topic bar with a dated Front Page briefing summarizing each topic cluster, paired with on-demand **Previous Coverage** timelines showing related earlier stories.
- **Editable AI prompts:** View, customize, and reset story overview, Front Page edition, and topic clustering prompts under **Settings -> Prompts**.
- **Mobile Liquid Glass and iPhone Duo cover-screen UX:** Added a beveled right/left cover-screen gutter dock, 44px touch targets, swipe-to-save and swipe-to-read trays, scroll auto-mark-read, compact 3-story density, and **Settings -> Reading** controls (including desktop/tablet compact view and configurable collapsed sources).
- **Automatic infinite scroll and full-stream Mark all as read:** Streams load the next page automatically as you scroll, and **Mark all as read** lets you clear either visible items or the entire feed/topic.

### Changed
- **Pure-Go SQLite single-container architecture:** Migrated Edition off PostgreSQL 17 and `pgvector` to a single pure-Go SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0`) container with WAL mode, FTS5 search, an in-memory int8 vector index with float32 rerank, and a `cmd/pg2sqlite` migration tool.
- **Topic streams default to Unread:** Opening a topic cluster now defaults to unread stories instead of showing all stories.

## 2026-11-28: Custom Prompt Topics, Offline-First PWA, and Mobile Redesign

### Added
- **Custom prompt-driven topic clusters:** Define your own topics with a name and natural-language prompt, and preview matching stories before saving.
- **Local-first offline PWA:** Added incremental `/api/sync` delta syncing, an IndexedDB local corpus and query engine, a background Web Worker sync coordinator, offline mutation queueing, and installable PWA icons and manifest.
- **iPhone Duo Safari and mobile/iPadOS layout:** Added safe-area support, hinge-aware two-pane fold/unfold behavior, native swipe action trays, and a condensed two-pane category workspace for **Manage Feeds** with URL editing and OPML import/export.
- **Project documentation and media:** Added MIT license, README, screenshots, and a 1080p promotional video.

### Changed
- **Story-first editorial reading:** Unified visual design with Newsreader and Inter typography, story-first cluster overviews, flush expandable sub-articles with readable text by default, preview thumbnails, keyboard navigation (`j`/`k`, arrows, `?`, `Cmd/Ctrl+K`), and desaturated styling for read stories.

## 2026-11-27: Initial Edition Architecture

### Added
- **Design and core architecture:** Specified Edition as a single-user editorial feed reader combining RSS/Atom ingestion, FreshRSS archive import, LunaRoute embeddings and decision models, automatic story clustering, topic ranking with per-story/per-topic thumbs-up and dimming feedback, and keyboard-first reading.
