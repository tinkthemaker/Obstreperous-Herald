# Edition

Edition is a fast, self-hosted, single-user RSS and Atom feed reader built to make heavy subscription lists calm and scannable. It turns overlapping coverage of the same event into one neutral, cited briefing, builds a dated Front Page across your topics, lets you tune what rises or stays quiet while keeping chronological history intact, and includes built-in Read It Later and full offline PWA sync.

Built as a single static Go binary with an embedded React and TypeScript web app, backed by pure-Go SQLite in WAL mode, FTS5 full-text search, and an in-process vector index.

[Tour Edition](https://obra.github.io/edition/) · [Set up Edition and read your first feed](docs/setup.md) · [Install with an agent](llms.txt)

![Edition Front Page dated briefing](docs/media/edition-front-page.png)

> **Promo video:** [`docs/media/edition-promo.mp4`](docs/media/edition-promo.mp4) (script in [`docs/promo/script.md`](docs/promo/script.md); regenerate with `scripts/build-promo-video.py`). It tours the dated Front Page, story briefings, topics, feed management, and mobile; it does not feature Read It Later.

## What Edition does

- **Dated Front Page editions:** Periodic morning, afternoon, and evening editions summarize what happened across your feeds, followed by sourced briefs for each active topic with inline links and a picker for past editions.
- **Multi-source story briefings with Previous Coverage:** Overlapping posts covering the same event collapse into one story card with a concise neutral summary, inline source links, a floated lead image, nested 3-line source briefs underneath, and an expandable **Previous coverage** panel that searches your archive semantically for earlier reporting on the same topic, company, or product.
- **Auto-discovered and custom prompt-driven topics:** Edition discovers recurring themes across your feeds automatically and lets you create custom topic streams with a **name** and a **clustering prompt**, including live **Preview matches** against recent posts before saving. All summarization and clustering prompts are editable in Settings.
- **Ranked streams with intact chronology:** Mark posts, stories, or topics **More** (`+`) or **Less** (`-`). Downvoted stories collapse to a quiet one-line muted strip without being marked read, and every stream switches between Ranked and Chronological order anytime.
- **Built-in Read It Later:** Paste any public article URL into **Saved** with an optional note, or capture links via the browser bookmarklet, iOS Share Sheet Shortcut, or API. Saved items stay isolated from your RSS firehose and **Mark all as read**, with **Unread** and **All** views and no AI key required.
- **Readability extraction:** Short or truncated RSS items and saved links are extracted into clean readable HTML so opening any source defaults to full-text prose (with one click back to raw feed HTML or the original publisher).
- **Offline-first PWA and fast keyboard navigation:** Desktop gives you Google Reader keyboard speed (`j`/`k` smart paging, `n`/`p` story jumping, `→`/`←` inline source expansion, `g t` quick switcher, `/` search). A background Web Worker syncs your Front Page, streams, hydrated articles, and saved queue into IndexedDB for instant offline reading on phones, tablets, and iPhone Duo, with configurable swipe gestures and no push notifications.
- **Category-organized feed management and FreshRSS migration:** Two-pane feed directory with drag-and-drop recategorization, inline name/URL/category editing, an **Issues** view for failing feeds, non-destructive unsubscribe, OPML 2.0 import and export, and full FreshRSS SQLite history import.
- **Passkeys, password onboarding, and device login:** First-run browser onboarding protects your instance by default, offers WebAuthn passkeys over HTTPS or `localhost`, and supports RFC 8628 device-code login (`/device`) plus hashed Bearer tokens for CLI tools and Shortcuts.
- **Bluesky, Feedback, and JSON Feed social context:** Connect your Bluesky handle and an App Password, paste one [Feedback](https://github.com/obra/feedback) connection URL (for X, Threads, and LinkedIn), or add another JSON Feed 1.1 source under **Settings -> Social**. Edition promotes shared links into first-class per-platform feeds (`X Links`, `Threads Links`, `LinkedIn Links`, `Bluesky Links`), deduplicates against RSS and Saved items, clusters substantive linkless commentary onto matching stories and topics, and surfaces member reporting alongside social commentary in a collapsible **Articles & social** drawer beneath each story with per-account mute and undo.

## Screenshots

<table>
  <tr>
    <td colspan="2">
      <img src="docs/media/edition-desktop.png" alt="Multi-source story briefing with inline source citations" />
      <br />
      <sub>Multi-source story briefing combining five overlapping reports into one cited summary.</sub>
    </td>
  </tr>
  <tr>
    <td width="68%">
      <img src="docs/media/edition-custom-topics.png" alt="Manage topics dialog with custom prompt and live preview matches" />
      <br />
      <sub>Define custom topic streams in plain English and preview matching posts before saving.</sub>
    </td>
    <td width="32%">
      <img src="docs/media/edition-mobile.png" alt="Edition mobile Front Page view" />
      <br />
      <sub>Mobile Front Page PWA with bottom tab navigation and offline sync.</sub>
    </td>
  </tr>
  <tr>
    <td colspan="2">
      <img src="docs/media/edition-manage-feeds.png" alt="Category-organized Manage Feeds directory" />
      <br />
      <sub>Two-pane category directory with drag-and-drop organization, inline URL editing, and broken-feed triage.</sub>
    </td>
  </tr>
</table>

## Architecture

Edition runs a SQLite-backed job queue inside the server process. A serialized single writer and concurrent readers share one WAL-mode database file. Incoming articles flow through readability extraction, embedding, event clustering, neutral briefing generation, topic classification, dated Front Page synthesis, and affinity ranking:

```mermaid
flowchart LR
  Feeds["RSS / Atom / JSON Feeds"] --> Poller["Feed Poller"]
  Poller --> Hydrator["Readability Hydrator"]
  Hydrator --> Embedder["Embedder, emb-qwen3"]
  Embedder --> Story["Story Clusterer, link + vector + System One"]
  Story --> Overview["Neutral Briefing LLM, deepseek-4.1-flash-background"]
  Embedder --> Topics["Topic Classifier, auto + custom prompts"]
  Story --> Editions["Dated Front Page Editions"]
  Topics --> Editions
  Story --> Ranker["Affinity Ranker & Soft Dimming"]
  Topics --> Ranker
  Ranker --> API["Go HTTP API & Embedded React PWA"]
  Editions --> API
```

- **Storage:** Pure-Go SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0`) in WAL mode with a serialized single writer and concurrent readers. FTS5 full-text search covers article search, and an in-process int8-quantized vector index with exact float32 reranking covers embedding similarity and archive Previous Coverage. Everything lives in one file, `edition.db`, with no external database server. Back up by stopping Edition and copying that file.
- **AI pipeline:** Uses LunaRoute (`https://gw.lunaroute.com/v1`) for embeddings (`/v1/embeddings`), fast calibrated yes/no decisions (`/v1/systemone`, e.g., `djev` or `pplx-decider-v1.3`), and structured JSON generation (`/v1/responses`, e.g., `deepseek-4.1-flash-background`). All models are runtime-configurable through environment variables, and AI stays paused when no key is set.

## Quick start (Docker Compose)

[Follow the setup tutorial](docs/setup.md) to start a local reader, check `/api/health`, create your account, and subscribe to your first feed. Compose publishes Edition on `127.0.0.1:8080` by default, with first-run account onboarding enabled and your database in the `edition_data` volume.

An agent can follow [`llms.txt`](llms.txt) on your behalf. Feed reading and Read It Later work without a LunaRoute key. Add one for Front Page editions, generated story briefings, topic discovery, and Previous Coverage.

### Connecting Feedback on the same Linux host with Tailscale Serve

If you run Edition and [Feedback](https://github.com/obra/feedback) on separate machines or behind a reverse proxy that binds `0.0.0.0:443` (such as Caddy or Nginx), paste Feedback's **Copy Connection URL** directly into **Settings -> Social -> Connect Feedback** with the stock `compose.yaml`.

If you run both containers on the **same Linux host** behind `tailscale serve`, `tailscaled` binds its Serve ports specifically to `tailscale0`, so default Docker bridge containers on that host receive `connection refused` when dialing `https://<your-host>.<your-tailnet>.ts.net:8444`. Set `EDITION_ALLOW_PRIVATE_FEEDS=true` in `.env` and add a local `compose.override.yaml` (gitignored) so Edition shares the host network on Linux:

```yaml
services:
  edition:
    network_mode: host
    ports: !reset []
```

Then run `docker compose up -d`. Keep the stock bridge `compose.yaml` on macOS and Windows Docker Desktop, where `network_mode: host` binds inside Docker's Linux VM.

## Configuration

See [`.env.example`](.env.example) for the complete list. Key environment variables:

| Variable | Default | Purpose |
| --- | --- | --- |
| `EDITION_DB_PATH` | `edition.db` | SQLite database file (`/data/edition.db` under Docker Compose) |
| `EDITION_ADDR` | `:8080` | HTTP listen address inside the container |
| `EDITION_HOST_IP` | `127.0.0.1` | Address on the Docker host where Compose publishes Edition. Set it to a specific interface IP for direct network access. |
| `EDITION_PORT` | `8080` | Host port exposed by `compose.yaml` |
| `EDITION_AUTH_DISABLED` | `false` | Disable login explicitly (local development or tests only) |
| `EDITION_PUBLIC_URL` | *(empty)* | Canonical external HTTPS origin for WebAuthn passkeys and device login URIs |
| `EDITION_RP_ID` / `EDITION_RP_ORIGINS` | *(derived from `EDITION_PUBLIC_URL`)* | Optional WebAuthn Relying Party overrides |
| `EDITION_OIDC_ISSUER` | *(empty)* | OpenID Connect issuer URL; setting it enables **Sign in with SSO** (authorization code + PKCE) |
| `EDITION_OIDC_CLIENT_ID` / `EDITION_OIDC_CLIENT_SECRET` | *(empty)* | OIDC client credentials; the ID is required with an issuer, the secret is optional for public clients |
| `EDITION_OIDC_REDIRECT_URL` | `$EDITION_PUBLIC_URL/api/auth/oidc/callback` | Callback registered with the provider |
| `EDITION_OIDC_ALLOWED_USERS` | *(required with an issuer)* | Comma-separated claim values allowed to sign in, matched case-insensitively |
| `EDITION_OIDC_USERNAME_CLAIM` | `preferred_username` | ID token (or UserInfo) claim matched against the allowlist |
| `EDITION_OIDC_SCOPES` | `openid,profile,email` | Comma-separated scopes to request |
| `EDITION_OIDC_PROVIDER_NAME` | `SSO` | Label on the login button (`Sign in with <name>`) |
| `EDITION_OIDC_ONLY` | `false` | Refuse password and passkey sign-in so OIDC is the only browser login (API tokens still work) |
| `EDITION_PASSWORD` / `EDITION_PASSWORD_HASH` | *(empty)* | Optional env-only password override (skipped when using first-run DB onboarding) |
| `EDITION_SESSION_SECRET` | *(auto-generated and stored in SQLite)* | Secret for signing session cookies |
| `EDITION_API_TOKEN` | *(empty)* | Optional static Bearer API token (in addition to tokens created in Settings) |
| `LUNAROUTE_BASE_URL` | `https://gw.lunaroute.com/v1` | AI gateway base URL |
| `LUNAROUTE_API_KEY` | *(empty)* | API key (AI jobs pause cleanly when unset) |
| `EDITION_EMBED_MODEL` | `emb-qwen3` | Embedding model for vectors |
| `EDITION_DECIDER_MODEL` | `pplx-decider-v1.3` | Decision model (`djev`, `pplx-decider-v1.3`, or `clairic-flash`) |
| `EDITION_LLM_MODEL` | `deepseek-4.1-flash-background` | Full LLM for briefings, editions, and topic naming |
| `EDITION_EMBED_PROVIDER` / `EDITION_DECIDER_PROVIDER` / `EDITION_LLM_PROVIDER` | `lunaroute` | Provider for each AI role: `lunaroute`, `ollama`, or `openai` (any service with `/chat/completions`). See [AI providers](docs/ai-providers.md) |
| `EDITION_{EMBED,DECIDER,LLM}_BASE_URL` / `_API_KEY` | *(LunaRoute values)* | Per-role endpoint and key. Ollama roles default to `http://localhost:11434/v1`; `OLLAMA_API_KEY` applies only to `https://` endpoints. `openai` roles need a base URL and take only their own key |
| `EDITION_ALLOW_PRIVATE_FEEDS` | `false` | Allow feed fetches that resolve to private or loopback IP addresses (local testing only) |
| `EDITION_POLLER_WORKERS` | `8` | Concurrent feed poll workers |
| `EDITION_CLUSTER_WINDOW_DAYS` | `30` | Lookback window in days for automatic topic discovery |
| `EDITION_STORY_SIM_THRESHOLD` | `0.72` | Cosine similarity floor for story cluster candidates |
| `EDITION_STORY_DECIDE_THRESHOLD` | `0.70` | Decision probability floor to merge into a story cluster |
| `EDITION_TOPIC_DECIDE_THRESHOLD` | `0.65` | Decision probability floor for topic assignment |
| `EDITION_DIM_THRESHOLD` | `-0.35` | Affinity score threshold below which items soft-dim |
| `EDITION_EMBED_BACKFILL` | `true` | Embed historical articles missing an embedding in the background |
| `EDITION_RETENTION_DAYS` | `0` (disabled) | Delete read, unsaved articles older than N days in a daily job (also sets the default social retention window unless overridden) |
| `EDITION_UNREAD_RETENTION_DAYS` | `0` (disabled) | Optional separate limit to prune unread, unsaved articles older than N days (saved items and manual bookmarks are never deleted) |
| `EDITION_SOCIAL_RETENTION_DAYS` | *(inherits `EDITION_RETENTION_DAYS`)* | Delete unattached social posts and embeddings older than N days; set `0` explicitly to disable social pruning |
| `EDITION_RETENTION_VACUUM` | `false` | Run SQLite `VACUUM` and WAL truncation after automatic retention deletes rows |
| `EDITION_TIMEZONE` | `UTC` | IANA timezone for edition titles and daypart labels |

## CLI commands

From a fresh checkout, run `npm --prefix web ci` and `make build`. Edition's single static binary exposes both an agent-forward HTTP CLI (talking to a running server via `EDITION_URL` + `EDITION_API_TOKEN` or `~/.config/edition/config.json`) and local SQLite admin commands:

```bash
# Agent-forward HTTP CLI (auto-JSON when piped; --json, --ndjson, --fields, --full)
./edition auth configure --url http://127.0.0.1:8080 --token "$EDITION_API_TOKEN"
./edition health
./edition stream --scope all --filter unread --limit 20
./edition search "sqlite wal" --mode hybrid --limit 10
./edition article get 42 --format markdown
./edition save https://example.com/post --note "Read tonight" --tags research
./edition edition latest
./edition coverage cluster 7
./edition compare 7 --generate
./edition schema
./edition agent-guide

# Local database & server commands
./edition serve
./edition import-opml subscriptions.opml
./edition import-freshrss --db /path/to/freshrss.sqlite --cluster-days 30
./edition recluster --days 30
./edition cluster-eval --out ./eval-report --days 7 --embed emb-qwen3 --deciders djev,pplx-decider-v1.3
./edition embed-backfill --batch-size 64
./edition source-groups --out ./source-groups.html --days 30
./edition retry-jobs --dry-run
./edition prune --days 30 --social-days 14 --dry-run
./edition reset-password
./edition version
```

- **HTTP commands** (`auth`, `health`, `save`, `saved`, `edition`, `stream`, `search`, `article`, `cluster`, `feedback`, `coverage`, `compare`, `feeds`, `topics`, `prompts`, `schema`, `agent-guide`): drive a running Edition server over HTTP with Bearer token auth or RFC 8628 device login (`edition auth login`), deterministic exit codes (`0` ok, `1` runtime, `2` usage, `3` auth, `4` not found, `5` unreachable), compact-by-default JSON/NDJSON output, `--fields` projection, stdin batch IDs, and `--dry-run` previews on destructive or bulk actions. Run `edition <command> --help` for examples.
- **`import-opml`**: reads subscriptions from a local file or standard input (`-`) into the configured Edition database. Its JSON count includes new and reactivated feeds.
- **`import-freshrss`**: Imports categories, feeds, articles, read state, and starred favorites from a FreshRSS SQLite database, then enqueues embedding and clustering jobs for recent entries.
- **`recluster`**: Re-runs story clustering and/or topic discovery across the specified lookback window.
- **`cluster-eval`**: Benchmarks embedding and decision model combinations against your real imported feeds and writes an HTML comparison report.
- **`embed-backfill`**: Embeds historical articles that are missing an embedding for the configured model, newest first.
- **`source-groups`**: Writes an HTML report of the articles Edition treats as copies of each other, and the ones it nearly did, side by side. Use it to check the "independent" source counts against your own feeds. It only reads, and the report contains article text, so keep it private.
- **`retry-jobs`**: Gives background jobs that failed for good a fresh start, for example to group articles that an AI outage left ungrouped. A running server picks them up right away. Use `--kind story_cluster` to pick one kind and `--dry-run` to only count them.
- **`prune`**: Deletes read/unread unsaved articles and unreferenced social posts older than the configured or flag-specified retention windows while keeping FTS5, embeddings, story clusters, and sync state consistent. Supports `--dry-run`, `--vacuum`, and `--json`.
- **`reset-password`**: Resets a database user's password locally and invalidates existing sessions.
- **`version`**: Prints the installed Edition release version (`--version` and `-v` also work).

### Migrating from PostgreSQL

An existing PostgreSQL Edition database can be copied into SQLite with `pg2sqlite`. The Postgres connection is read-only:

```bash
go run ./cmd/pg2sqlite --pg 'postgres://edition:edition@127.0.0.1:55432/edition?sslmode=disable' --sqlite edition.db
```

The migrator preserves primary keys, rebuilds FTS and vector statistics, verifies row counts and ID ranges, and removes the target on failure. Pass `--overwrite` to replace an existing non-empty target.

## Keyboard shortcuts

| Key | Action |
| --- | --- |
| `j` / `k` | Smart-page through tall cards, then advance or step back |
| `n` / `p` (`Shift+J` / `Shift+K`) | Jump story to story (marks skipped story read) |
| `→` / `←` | Open focused source or essay inline / collapse and step back |
| `o` / `Enter` | Toggle focused item or fold a cluster's sources list |
| `m` | Toggle read / unread |
| `s` | Save or unsave an article. Unsaving a manually captured page removes its local copy. |
| `+` / `-` | Mark "More like this" or softly dim ("Less like this") |
| `v` | Open original article in a new tab |
| `c` | Compare how a story's sources cover it |
| `r` | Toggle Ranked / Chronological order |
| `Shift+A` | Mark all read in All Unread, a feed, or a topic |
| `g h` / `g a` / `g s` | Jump to Front Page / All Unread / Saved |
| `g t` | Open quick topic and feed switcher |
| `/` | Focus search |
| `?` | Show keyboard shortcuts |
| `Esc` | Cancel edit or close modal |

## Development

Requires Go 1.26+ and Node.js 22+ only. No external database server is needed; backend tests create temporary SQLite files and clean up after themselves.

```bash
# Run backend tests against self-contained temporary SQLite files
go test -race -count=1 ./...

# Run frontend unit tests, typecheck, and production bundle
npm --prefix web test -- --run
npm --prefix web run typecheck
npm --prefix web run build

# Build standalone binary with embedded SPA
make build
```

With Docker Compose and jq installed, run `scripts/test-compose-ports.sh` to verify the default and custom host bindings without starting Edition.

### Marketing site

GitHub Actions rebuilds [the public site](https://obra.github.io/edition/) from `main` and deploys only `site/dist/` to GitHub Pages. To preview it on your own computer, run `make site` from the repository root, then:

```bash
python3 -m http.server 8417 --bind 127.0.0.1 --directory site/dist
```

Open `http://127.0.0.1:8417/`. The site builds `/setup/` from [`docs/setup.md`](docs/setup.md) and copies [`llms.txt`](llms.txt) to the site root. It does not replace the reader or require a running Edition instance.

## Credits

The idea of showing Bluesky commentary beneath news stories in Edition was inspired by [Nerdticker](https://nerdticker.com) (`@nerdticker.com`) and suggested by Mike Masnick (`@masnick.com`).

## License

MIT. The marketing site's [asset credits](site/static/CREDITS.md) list the licenses for the self-hosted typefaces and product captures.
