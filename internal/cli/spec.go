package cli

import (
	"fmt"
	"io"
	"strings"
)

// cmdSpec drives parsing, help, and the machine-readable schema.
type cmdSpec struct {
	Name        string
	Summary     string
	Usage       string
	Flags       []flagDef
	Examples    []string
	Subcommands []*cmdSpec
	DefaultSub  string
}

func (s *cmdSpec) subcommand(name string) *cmdSpec {
	for _, sub := range s.Subcommands {
		if sub.Name == name {
			return sub
		}
	}
	return nil
}

var rootCommands = []*cmdSpec{
	{
		Name:       "auth",
		Summary:    "Configure server URL/token, inspect auth status, or run RFC 8628 device login.",
		Usage:      "edition auth [status|configure|login] [flags]",
		DefaultSub: "status",
		Examples: []string{
			"edition auth configure --url http://127.0.0.1:8080 --token ed_app_...",
			"edition auth status --json",
			"edition auth login --client-name my-laptop",
		},
		Subcommands: []*cmdSpec{
			{
				Name:    "status",
				Summary: "Show the configured server URL, whether a token is stored, and GET /api/auth/status.",
				Usage:   "edition auth status [flags]",
				Examples: []string{
					"edition auth status",
					"edition auth status --json",
				},
			},
			{
				Name:    "configure",
				Summary: "Write url and token to the CLI config file (~/.config/edition/config.json, mode 0600).",
				Usage:   "edition auth configure --url <url> --token <token> [--config <path>]",
				Examples: []string{
					"edition auth configure --url http://127.0.0.1:8080 --token ed_app_example",
				},
			},
			{
				Name:    "login",
				Summary: "Start device authorization, print the verification URL and user code, poll for approval, and save the issued token.",
				Usage:   "edition auth login [--client-name <name>] [flags]",
				Flags: []flagDef{
					{key: "client-name", token: "--client-name", kind: flagString, valueName: "NAME", usage: "Token name shown in the approval UI (default edition-cli)"},
				},
				Examples: []string{
					"edition auth login --url http://127.0.0.1:8080",
					"edition auth login --client-name laptop --url http://127.0.0.1:8080",
				},
			},
		},
	},
	{
		Name:    "health",
		Summary: "Fetch server, database, and pipeline health from GET /api/health.",
		Usage:   "edition health [flags]",
		Examples: []string{
			"edition health --url http://127.0.0.1:8080",
			"edition health --json",
		},
	},
	{
		Name:    "save",
		Summary: "Save a URL to the read-it-later queue via POST /api/saved with saved_via=cli.",
		Usage:   "edition save <url> [--title <title>] [--note <note>] [--tags a,b] [--html-file <path|->] [--no-wait] [flags]",
		Flags: []flagDef{
			{key: "title", token: "--title", kind: flagString, valueName: "TITLE", usage: "Bookmark title"},
			{key: "note", token: "--note", kind: flagString, valueName: "NOTE", usage: "Bookmark note"},
			{key: "tags", token: "--tags", kind: flagString, valueName: "a,b", usage: "Comma-separated tags"},
			{key: "html-file", token: "--html-file", kind: flagString, valueName: "PATH", usage: "Read page HTML/Markdown from a file, or - for stdin"},
			{key: "no-wait", token: "--no-wait", kind: flagBool, usage: "Skip inline page extraction and hydrate in the background"},
		},
		Examples: []string{
			"edition save https://example.com/article --title 'Article title' --tags reading,tech",
			"cat page.html | edition save https://example.com/article --html-file -",
		},
	},
	{
		Name:       "saved",
		Summary:    "List, update, archive, delete, or refetch saved bookmarks.",
		Usage:      "edition saved [list|update|archive|delete|refetch] [flags]",
		DefaultSub: "list",
		Examples: []string{
			"edition saved",
			"edition saved update 42 --note 'revisit this'",
			"edition saved archive 42 43",
		},
		Subcommands: []*cmdSpec{
			{
				Name:    "list",
				Summary: "List saved bookmarks from GET /api/stream?scope=saved.",
				Usage:   "edition saved [list] [--filter unread|all] [--sort ranked|chrono] [--limit N] [--cursor C] [flags]",
				Flags: []flagDef{
					{key: "filter", token: "--filter", kind: flagString, valueName: "unread|all", usage: "Read-state filter"},
					{key: "sort", token: "--sort", kind: flagString, valueName: "ranked|chrono", usage: "Stream ordering"},
					{key: "limit", token: "--limit", kind: flagInt, valueName: "N", usage: "Maximum items"},
					{key: "cursor", token: "--cursor", kind: flagString, valueName: "CURSOR", usage: "Pagination cursor"},
				},
				Examples: []string{
					"edition saved --filter unread --limit 20",
					"edition saved list --sort chrono --ndjson",
				},
			},
			{
				Name:    "update",
				Summary: "Edit a saved bookmark's title and/or note via PATCH /api/saved/{id}.",
				Usage:   "edition saved update <id> [--title <title>] [--note <note>] [flags]",
				Flags: []flagDef{
					{key: "title", token: "--title", kind: flagString, valueName: "TITLE", usage: "New title"},
					{key: "note", token: "--note", kind: flagString, valueName: "NOTE", usage: "New note"},
				},
				Examples: []string{
					"edition saved update 42 --title 'Better title' --note 'follow up Friday'",
				},
			},
			{
				Name:    "archive",
				Summary: "Mark one or more saved articles read (IDs as args, or - / piped stdin).",
				Usage:   "edition saved archive <id...> [flags]",
				Examples: []string{
					"edition saved archive 42 43",
					"printf '42\\n43\\n' | edition saved archive -",
				},
			},
			{
				Name:    "delete",
				Summary: "Delete saved bookmarks; --dry-run reports the planned deletions without calling DELETE.",
				Usage:   "edition saved delete <id...> [--dry-run] [flags]",
				Flags: []flagDef{
					{key: "dry-run", token: "--dry-run", kind: flagBool, usage: "Report planned deletions without calling DELETE"},
				},
				Examples: []string{
					"edition saved delete 42 --dry-run",
					"edition saved delete 42 43",
				},
			},
			{
				Name:    "refetch",
				Summary: "Re-download and re-extract a saved bookmark via POST /api/saved/{id}/refetch.",
				Usage:   "edition saved refetch <id> [flags]",
				Examples: []string{
					"edition saved refetch 42",
				},
			},
		},
	},
	{
		Name:       "edition",
		Summary:    "Read or refresh dated Editions (latest, list, show, refresh).",
		Usage:      "edition edition [latest|list|show <id>|refresh] [flags]",
		DefaultSub: "latest",
		Examples: []string{
			"edition edition latest",
			"edition edition list",
			"edition edition show 3",
		},
		Subcommands: []*cmdSpec{
			{
				Name:     "latest",
				Summary:  "Get the latest Edition envelope from GET /api/editions/latest.",
				Usage:    "edition edition [latest] [flags]",
				Examples: []string{"edition edition latest --json"},
			},
			{
				Name:     "list",
				Summary:  "List Edition summaries from GET /api/editions.",
				Usage:    "edition edition list [flags]",
				Examples: []string{"edition edition list --fields id,title,period_start"},
			},
			{
				Name:     "show",
				Summary:  "Show one Edition by ID via GET /api/editions/{id}.",
				Usage:    "edition edition show <id> [flags]",
				Examples: []string{"edition edition show 3"},
			},
			{
				Name:     "refresh",
				Summary:  "Request a fresh Edition generation via POST /api/editions/refresh.",
				Usage:    "edition edition refresh [flags]",
				Examples: []string{"edition edition refresh"},
			},
		},
	},
	{
		Name:     "latest",
		Summary:  "Alias for 'edition edition latest' (GET /api/editions/latest).",
		Usage:    "edition latest [flags]",
		Examples: []string{"edition latest --json"},
	},
	{
		Name:    "stream",
		Summary: "Read a cursor-paginated reading stream or mark a stream read.",
		Usage:   "edition stream [--scope all|topic|feed|saved|social] [--id N] [flags]  |  edition stream mark-all-read [flags]",
		Flags: []flagDef{
			{key: "scope", token: "--scope", kind: flagString, valueName: "all|topic|feed|saved|social", usage: "Stream scope (default all)"},
			{key: "id", token: "--id", kind: flagInt, valueName: "N", usage: "Topic or feed ID for topic/feed scope"},
			{key: "filter", token: "--filter", kind: flagString, valueName: "unread|all", usage: "Read-state filter"},
			{key: "sort", token: "--sort", kind: flagString, valueName: "ranked|chrono", usage: "Stream ordering"},
			{key: "q", token: "--q", kind: flagString, valueName: "QUERY", usage: "Full-text query"},
			{key: "limit", token: "--limit", kind: flagInt, valueName: "N", usage: "Maximum items"},
			{key: "cursor", token: "--cursor", kind: flagString, valueName: "CURSOR", usage: "Pagination cursor"},
		},
		Examples: []string{
			"edition stream --scope all --filter unread --limit 20",
			"edition stream --scope topic --id 2 --sort chrono",
			"edition stream mark-all-read --scope feed --id 4 --dry-run",
		},
		Subcommands: []*cmdSpec{
			{
				Name:    "mark-all-read",
				Summary: "Mark a stream read via POST /api/stream/mark-all-read; --dry-run previews sidebar state without POST.",
				Usage:   "edition stream mark-all-read [--scope all|topic|feed|social] [--id N] [--before RFC3339] [--all] [--dry-run] [flags]",
				Flags: []flagDef{
					{key: "scope", token: "--scope", kind: flagString, valueName: "all|topic|feed|social", usage: "Stream scope (default all)"},
					{key: "id", token: "--id", kind: flagInt, valueName: "N", usage: "Topic or feed ID"},
					{key: "before", token: "--before", kind: flagString, valueName: "RFC3339", usage: "Only mark items published before this timestamp"},
					{key: "all", token: "--all", kind: flagBool, usage: "Ignore the timestamp cutoff and include future-dated items"},
					{key: "dry-run", token: "--dry-run", kind: flagBool, usage: "Fetch sidebar preview and report planned scope without POST"},
				},
				Examples: []string{
					"edition stream mark-all-read --scope all --all",
					"edition stream mark-all-read --scope feed --id 4 --before 2026-12-19T00:00:00Z",
					"edition stream mark-all-read --scope topic --id 2 --dry-run",
				},
			},
		},
	},
	{
		Name:    "search",
		Summary: "Search articles with FTS5, semantic vectors, or hybrid RRF via GET /api/search.",
		Usage:   "edition search <query> [--mode fts|semantic|hybrid] [--scope all|topic|feed|saved|social] [--id N] [--filter all|unread] [--limit N] [flags]",
		Flags: []flagDef{
			{key: "mode", token: "--mode", kind: flagString, valueName: "fts|semantic|hybrid", usage: "Search mode (default hybrid)"},
			{key: "scope", token: "--scope", kind: flagString, valueName: "all|topic|feed|saved|social", usage: "Search scope (default all)"},
			{key: "id", token: "--id", kind: flagInt, valueName: "N", usage: "Topic or feed ID for topic/feed scope"},
			{key: "filter", token: "--filter", kind: flagString, valueName: "all|unread", usage: "Read-state filter (default all)"},
			{key: "limit", token: "--limit", kind: flagInt, valueName: "N", usage: "Maximum hits (default 20, max 100)"},
		},
		Examples: []string{
			"edition search 'sqlite wal' --mode fts",
			"edition search 'local models' --mode hybrid --scope saved --limit 10",
			"edition search rust --scope feed --id 3 --fields 'article.id,article.title,score,match_type'",
		},
	},
	{
		Name:    "article",
		Summary: "Fetch an article in a chosen format or change read/saved state.",
		Usage:   "edition article <get|read|unread|save|unsave> ... [flags]",
		Examples: []string{
			"edition article get 42 --format markdown",
			"edition article read 42 43",
		},
		Subcommands: []*cmdSpec{
			{
				Name:    "get",
				Summary: "Fetch one article via GET /api/articles/{id}; render markdown, text, html, or json.",
				Usage:   "edition article get <id> [--format markdown|text|html|json] [flags]",
				Flags: []flagDef{
					{key: "format", token: "--format", kind: flagString, valueName: "markdown|text|html|json", usage: "Output format (default markdown on TTY, full JSON otherwise)"},
				},
				Examples: []string{
					"edition article get 42 --format markdown",
					"edition article get 42 --format text",
					"edition article get 42 --format html",
					"edition article get 42 --format json --fields id,title,url,published_at",
				},
			},
			{
				Name:    "read",
				Summary: "Mark articles read; one ID uses /api/articles/{id}/read, many use read-bulk.",
				Usage:   "edition article read [<id...> | -] [flags]",
				Examples: []string{
					"edition article read 42",
					"edition article read 42 43 44",
					"printf '42\\n43\\n' | edition article read -",
				},
			},
			{
				Name:    "unread",
				Summary: "Mark articles unread; one ID uses /api/articles/{id}/read, many use read-bulk.",
				Usage:   "edition article unread [<id...> | -] [flags]",
				Examples: []string{
					"edition article unread 42",
					"printf '42\\n43\\n' | edition article unread -",
				},
			},
			{
				Name:    "save",
				Summary: "Mark articles saved via /api/articles/{id}/save.",
				Usage:   "edition article save [<id...> | -] [flags]",
				Examples: []string{
					"edition article save 42",
					"edition article save 42 43",
				},
			},
			{
				Name:    "unsave",
				Summary: "Remove articles from saved via /api/articles/{id}/save.",
				Usage:   "edition article unsave [<id...> | -] [flags]",
				Examples: []string{
					"edition article unsave 42",
				},
			},
		},
	},
	{
		Name:    "cluster",
		Summary: "Mark a story cluster read or unread.",
		Usage:   "edition cluster <read|unread> <id> [flags]",
		Examples: []string{
			"edition cluster read 7",
			"edition cluster unread 7",
		},
		Subcommands: []*cmdSpec{
			{
				Name:     "read",
				Summary:  "Mark every member of a story cluster read via POST /api/clusters/{id}/read.",
				Usage:    "edition cluster read <id> [flags]",
				Examples: []string{"edition cluster read 7"},
			},
			{
				Name:     "unread",
				Summary:  "Mark every member of a story cluster unread via POST /api/clusters/{id}/read.",
				Usage:    "edition cluster unread <id> [flags]",
				Examples: []string{"edition cluster unread 7"},
			},
		},
	},
	{
		Name:    "feedback",
		Summary: "Record up/down/clear feedback on an article, cluster, or topic via POST /api/feedback.",
		Usage:   "edition feedback <article|cluster|topic> <id> <up|down|clear> [flags]",
		Examples: []string{
			"edition feedback article 42 up",
			"edition feedback topic 2 down",
			"edition feedback cluster 7 clear",
		},
	},
	{
		Name:    "coverage",
		Summary: "Fetch earlier coverage for an article or story cluster.",
		Usage:   "edition coverage <article|cluster> <id> [--refresh] [flags]",
		Examples: []string{
			"edition coverage article 42",
			"edition coverage cluster 7 --refresh",
		},
		Subcommands: []*cmdSpec{
			{
				Name:    "article",
				Summary: "Get previous coverage for an article via GET /api/articles/{id}/previous-coverage.",
				Usage:   "edition coverage article <id> [--refresh] [flags]",
				Flags: []flagDef{
					{key: "refresh", token: "--refresh", kind: flagBool, usage: "Bypass the 24-hour coverage cache"},
				},
				Examples: []string{"edition coverage article 42 --refresh"},
			},
			{
				Name:    "cluster",
				Summary: "Get previous coverage for a story cluster via GET /api/clusters/{id}/previous-coverage.",
				Usage:   "edition coverage cluster <id> [--refresh] [flags]",
				Flags: []flagDef{
					{key: "refresh", token: "--refresh", kind: flagBool, usage: "Bypass the 24-hour coverage cache"},
				},
				Examples: []string{"edition coverage cluster 7 --refresh"},
			},
		},
	},
	{
		Name:    "compare",
		Summary: "Show how a story cluster's sources compare via GET /api/clusters/{id}/comparison. With --generate, compare their facts with AI via POST.",
		Usage:   "edition compare <cluster-id> [--generate] [flags]",
		Flags: []flagDef{
			{key: "generate", token: "--generate", kind: flagBool, usage: "Ask the AI models for a new comparison (1 to 9 requests; waits up to 200s unless --timeout is set)"},
		},
		Examples: []string{
			"edition compare 7",
			"edition compare 7 --generate",
		},
	},
	{
		Name:       "feeds",
		Summary:    "List, discover, add, update, delete, and import/export feeds.",
		Usage:      "edition feeds [list|discover|add|update|delete|opml-export|opml-import] [flags]",
		DefaultSub: "list",
		Examples: []string{
			"edition feeds list",
			"edition feeds add https://example.com/feed.xml --title 'Example'",
			"edition feeds opml-export --out feeds.opml",
		},
		Subcommands: []*cmdSpec{
			{
				Name:     "list",
				Summary:  "List subscribed feeds via GET /api/feeds.",
				Usage:    "edition feeds [list] [flags]",
				Examples: []string{"edition feeds list --fields id,title,url,unread_count"},
			},
			{
				Name:     "discover",
				Summary:  "Discover feed URLs for a site via POST /api/feeds/discover.",
				Usage:    "edition feeds discover <url> [flags]",
				Examples: []string{"edition feeds discover https://example.com/"},
			},
			{
				Name:    "add",
				Summary: "Subscribe to a feed URL via POST /api/feeds.",
				Usage:   "edition feeds add <url> [--title <title>] [--category-id N] [flags]",
				Flags: []flagDef{
					{key: "title", token: "--title", kind: flagString, valueName: "TITLE", usage: "Feed title"},
					{key: "category-id", token: "--category-id", kind: flagInt, valueName: "N", usage: "Category ID"},
				},
				Examples: []string{
					"edition feeds add https://example.com/feed.xml --title 'Example Feed'",
					"edition feeds add https://example.com/feed.xml --category-id 2",
				},
			},
			{
				Name:    "update",
				Summary: "Apply feed changes via PATCH /api/feeds/{id}.",
				Usage:   "edition feeds update <id> [--title <t>] [--url <feed-url>] [--category-id N] [--category-name <name>] [--clear-category] [--paused true|false] [flags]",
				Flags: []flagDef{
					{key: "title", token: "--title", kind: flagString, valueName: "TITLE", usage: "New feed title"},
					{key: "feed-url", token: "--url", kind: flagString, valueName: "FEED_URL", usage: "New feed URL (server URL can be set before the command or via EDITION_URL/config)"},
					{key: "category-id", token: "--category-id", kind: flagInt, valueName: "N", usage: "Category ID"},
					{key: "category-name", token: "--category-name", kind: flagString, valueName: "NAME", usage: "Category name (created if missing)"},
					{key: "clear-category", token: "--clear-category", kind: flagBool, usage: "Remove the feed from its category"},
					{key: "paused", token: "--paused", kind: flagString, valueName: "true|false", usage: "Pause or resume polling"},
				},
				Examples: []string{
					"edition feeds update 4 --title 'Renamed' --paused true",
					"edition --url http://127.0.0.1:8080 feeds update 4 --url https://example.com/new.xml",
					"edition feeds update 4 --category-name 'News'",
				},
			},
			{
				Name:    "delete",
				Summary: "Unsubscribe a feed via DELETE /api/feeds/{id}; --dry-run reports without calling DELETE.",
				Usage:   "edition feeds delete <id> [--dry-run] [flags]",
				Flags: []flagDef{
					{key: "dry-run", token: "--dry-run", kind: flagBool, usage: "Report planned deletion without calling DELETE"},
				},
				Examples: []string{
					"edition feeds delete 4 --dry-run",
					"edition feeds delete 4",
				},
			},
			{
				Name:    "opml-export",
				Summary: "Export subscriptions as OPML via GET /api/feeds/opml.",
				Usage:   "edition feeds opml-export [--out <path>] [flags]",
				Flags: []flagDef{
					{key: "out", token: "--out", kind: flagString, valueName: "PATH", usage: "Write OPML to this file instead of stdout"},
				},
				Examples: []string{
					"edition feeds opml-export > feeds.opml",
					"edition feeds opml-export --out feeds.opml",
				},
			},
			{
				Name:    "opml-import",
				Summary: "Import feeds from OPML via POST /api/feeds/opml (raw OPML body).",
				Usage:   "edition feeds opml-import [<file>|-] [flags]",
				Examples: []string{
					"edition feeds opml-import feeds.opml",
					"cat feeds.opml | edition feeds opml-import -",
				},
			},
		},
	},
	{
		Name:       "topics",
		Summary:    "List, create, preview, update, or delete custom topics.",
		Usage:      "edition topics [list|create|preview|update|delete] [flags]",
		DefaultSub: "list",
		Examples: []string{
			"edition topics list",
			"edition topics create --name 'Databases' --prompt 'Track database articles'",
		},
		Subcommands: []*cmdSpec{
			{
				Name:     "list",
				Summary:  "List active topics via GET /api/topics.",
				Usage:    "edition topics [list] [flags]",
				Examples: []string{"edition topics list --fields id,name,prompt"},
			},
			{
				Name:    "create",
				Summary: "Create a custom topic via POST /api/topics.",
				Usage:   "edition topics create --name <name> --prompt <prompt> [flags]",
				Flags: []flagDef{
					{key: "name", token: "--name", kind: flagString, valueName: "NAME", usage: "Topic name"},
					{key: "prompt", token: "--prompt", kind: flagString, valueName: "PROMPT", usage: "Topic prompt"},
				},
				Examples: []string{"edition topics create --name 'Databases' --prompt 'Track database articles'"},
			},
			{
				Name:    "preview",
				Summary: "Preview which recent articles match a draft topic via POST /api/topics/preview.",
				Usage:   "edition topics preview --name <name> --prompt <prompt> [flags]",
				Flags: []flagDef{
					{key: "name", token: "--name", kind: flagString, valueName: "NAME", usage: "Draft topic name"},
					{key: "prompt", token: "--prompt", kind: flagString, valueName: "PROMPT", usage: "Draft topic prompt"},
				},
				Examples: []string{"edition topics preview --name 'Databases' --prompt 'Track database articles'"},
			},
			{
				Name:    "update",
				Summary: "Update a custom topic via PATCH /api/topics/{id}.",
				Usage:   "edition topics update <id> [--name <name>] [--prompt <prompt>] [flags]",
				Flags: []flagDef{
					{key: "name", token: "--name", kind: flagString, valueName: "NAME", usage: "New topic name"},
					{key: "prompt", token: "--prompt", kind: flagString, valueName: "PROMPT", usage: "New topic prompt"},
				},
				Examples: []string{"edition topics update 5 --name 'DBs' --prompt 'Track database news'"},
			},
			{
				Name:    "delete",
				Summary: "Delete a custom topic via DELETE /api/topics/{id}; --dry-run reports without calling DELETE.",
				Usage:   "edition topics delete <id> [--dry-run] [flags]",
				Flags: []flagDef{
					{key: "dry-run", token: "--dry-run", kind: flagBool, usage: "Report planned deletion without calling DELETE"},
				},
				Examples: []string{
					"edition topics delete 5 --dry-run",
					"edition topics delete 5",
				},
			},
		},
	},
	{
		Name:       "prompts",
		Summary:    "List, read, override, or reset editable LLM prompts.",
		Usage:      "edition prompts [list|get|set|reset] [flags]",
		DefaultSub: "list",
		Examples: []string{
			"edition prompts list",
			"edition prompts get story_overview",
		},
		Subcommands: []*cmdSpec{
			{
				Name:     "list",
				Summary:  "List every editable prompt with its effective text via GET /api/settings/prompts.",
				Usage:    "edition prompts [list] [flags]",
				Examples: []string{"edition prompts list --fields key,title,is_custom"},
			},
			{
				Name:     "get",
				Summary:  "Fetch one prompt by key (selected from GET /api/settings/prompts).",
				Usage:    "edition prompts get <key> [flags]",
				Examples: []string{"edition prompts get story_overview"},
			},
			{
				Name:    "set",
				Summary: "Store a prompt override via PUT /api/settings/prompts/{key} from --prompt or --file.",
				Usage:   "edition prompts set <key> (--prompt <text> | --file <path|->) [flags]",
				Flags: []flagDef{
					{key: "prompt", token: "--prompt", kind: flagString, valueName: "TEXT", usage: "Prompt override text"},
					{key: "file", token: "--file", kind: flagString, valueName: "PATH", usage: "Read prompt text from a file, or - for stdin"},
				},
				Examples: []string{
					"edition prompts set story_overview --prompt 'Summarize neutrally.'",
					"edition prompts set story_overview --file prompt.txt",
					"cat prompt.txt | edition prompts set story_overview --file -",
				},
			},
			{
				Name:     "reset",
				Summary:  "Delete a prompt override and return the built-in default via DELETE /api/settings/prompts/{key}.",
				Usage:    "edition prompts reset <key> [flags]",
				Examples: []string{"edition prompts reset story_overview"},
			},
		},
	},
	{
		Name:    "schema",
		Summary: "Emit structured JSON describing every command, flag, exit code, and output convention.",
		Usage:   "edition schema",
		Examples: []string{
			"edition schema",
			"edition schema | jq '.exit_codes'",
		},
	},
	{
		Name:     "agent-guide",
		Summary:  "Print a concise guide for an LLM agent driving Edition through this CLI.",
		Usage:    "edition agent-guide",
		Examples: []string{"edition agent-guide"},
	},
}

func findRootCommand(name string) *cmdSpec {
	for _, cmd := range rootCommands {
		if cmd.Name == name {
			return cmd
		}
	}
	return nil
}

func findHelpSpec(path []string) *cmdSpec {
	if len(path) == 0 {
		return nil
	}
	spec := findRootCommand(path[0])
	if spec == nil {
		return nil
	}
	for _, part := range path[1:] {
		next := spec.subcommand(part)
		if next == nil {
			return nil
		}
		spec = next
	}
	return spec
}

func printTopLevelUsage(w io.Writer) {
	fmt.Fprint(w, `Edition is a personal feed reader with AI-assisted triage, plus an agent-forward HTTP CLI.

Usage:
  edition [global flags] <command> [subcommand] [args] [flags]
  edition help [command [subcommand]]
  edition <local-command> [flags]

HTTP commands (run "edition <command> --help" for examples):
`)
	for _, cmd := range rootCommands {
		fmt.Fprintf(w, "  %-12s %s\n", cmd.Name, cmd.Summary)
	}
	fmt.Fprint(w, `
Local admin commands:
  edition serve
  edition import-opml [<file> | -]
  edition import-freshrss --db <snapshot.sqlite> [--cluster-days 30] [--batch-size 2000]
  edition cluster-eval --out <dir> [--days 7] [--embed models] [--deciders models] [--llm model] [--max-articles 0]
  edition recluster [--days 30] [--topics-only] [--run-now]
  edition embed-backfill [--batch-size 64] [--limit 0]
  edition source-groups --out <report.html> [--days 30]
  edition retry-jobs [--kind KIND] [--dry-run]
  edition prune [--days N] [--unread-days N] [--social-days N] [--dry-run] [--vacuum] [--json]
  edition reset-password [--username <name>] [--password-stdin]
  edition version
  edition help

Global flags:
  --url <URL>         Edition server URL (default http://127.0.0.1:8080)
  --token <TOKEN>     Bearer API token (or EDITION_API_TOKEN)
  --config <PATH>     Config file path (default ~/.config/edition/config.json)
  --timeout <DUR>     HTTP timeout (default 30s)
  --json              Force JSON output
  --ndjson            Emit one compact JSON object per line
  --full              Include bulky HTML/body fields
  --fields a,b,c      Project only these fields
  -h, --help          Show help
`)
}

// PrintUsage writes the top-level Edition CLI help.
func PrintUsage(w io.Writer) {
	printTopLevelUsage(w)
}

func printCommandHelp(w io.Writer, spec *cmdSpec, path []string) {
	label := "edition " + strings.Join(path, " ")
	fmt.Fprintf(w, "Usage:\n  %s\n\n%s\n", spec.Usage, spec.Summary)
	if len(spec.Flags) > 0 {
		fmt.Fprintln(w, "\nFlags:")
		for _, flag := range spec.Flags {
			writeFlagHelp(w, flag)
		}
	}
	fmt.Fprintln(w, "\nGlobal flags:")
	for _, flag := range globalFlagDefs {
		if flag.token == "-h" {
			continue
		}
		writeFlagHelp(w, flag)
	}
	if len(spec.Subcommands) > 0 {
		fmt.Fprintln(w, "\nSubcommands:")
		for _, sub := range spec.Subcommands {
			fmt.Fprintf(w, "  %-14s %s\n", sub.Name, sub.Summary)
		}
	}
	fmt.Fprintf(w, "\nExamples:\n")
	for _, example := range spec.Examples {
		fmt.Fprintf(w, "  %s\n", example)
	}
	_ = label
}

func writeFlagHelp(w io.Writer, flag flagDef) {
	name := flag.token
	if flag.valueName != "" {
		name += " <" + flag.valueName + ">"
	}
	fmt.Fprintf(w, "  %-28s %s\n", name, flag.usage)
}

func buildSchema() map[string]any {
	globalFlags := make([]any, 0, len(globalFlagDefs))
	seen := map[string]bool{}
	for _, flag := range globalFlagDefs {
		if seen[flag.token] {
			continue
		}
		seen[flag.token] = true
		globalFlags = append(globalFlags, flagSchema(flag))
	}
	commands := make([]any, 0, len(rootCommands))
	for _, cmd := range rootCommands {
		commands = append(commands, commandSchema(cmd))
	}
	return map[string]any{
		"name":        "edition",
		"description": "Agent-forward HTTP CLI for the Edition feed reader",
		"binary":      "edition",
		"exit_codes": map[string]string{
			"0": "ok",
			"1": "runtime error (HTTP 5xx, decode error, unexpected error)",
			"2": "usage error (bad flags, missing args, HTTP 400 or 409)",
			"3": "authentication or authorization error (HTTP 401 or 403)",
			"4": "not found (HTTP 404 or missing resource)",
			"5": "server unreachable (dial error, DNS failure, timeout, network error)",
		},
		"conventions": map[string]any{
			"config_priority":      "flags > EDITION_URL/EDITION_API_TOKEN > $XDG_CONFIG_HOME/edition/config.json (fallback ~/.config/edition/config.json) > http://127.0.0.1:8080",
			"config_file_shape":    `{"url":"http://127.0.0.1:8080","token":"ed_app_..."}`,
			"auth_header":          "Authorization: Bearer <token> when token is configured",
			"output":               "Auto-JSON when stdout is not a TTY; human aligned text on a TTY; --json forces JSON; --ndjson emits one compact object per line; errors go to stderr as one JSON line when structured.",
			"compact_default":      "Bulky fields are omitted unless --full is passed (article get keeps full JSON in JSON mode).",
			"bulky_fields_omitted": []string{"content_html", "extracted_html", "content_text", "extracted_text", "preview_html", "overview_html", "summary_html"},
			"field_projection":     "--fields a,b,c projects each item in items envelopes, top-level arrays, or single objects; dotted paths such as article.title work.",
			"stdin_markers":        "Commands that accept '-' read stdin only when explicitly requested; batch ID commands also read piped non-TTY stdin and fail fast with exit 2 when no IDs are available.",
			"format_exceptions":    []string{"article get --format markdown|text|html", "feeds opml-export", "agent-guide", "schema"},
			"local_commands":       []string{"serve", "import-opml", "import-freshrss", "cluster-eval", "recluster", "embed-backfill", "source-groups", "retry-jobs", "prune", "reset-password", "version", "help"},
		},
		"global_flags": globalFlags,
		"commands":     commands,
	}
}

func commandSchema(spec *cmdSpec) map[string]any {
	out := map[string]any{
		"name":     spec.Name,
		"summary":  spec.Summary,
		"usage":    spec.Usage,
		"flags":    flagsSchema(spec.Flags),
		"examples": spec.Examples,
	}
	if len(spec.Subcommands) > 0 {
		subs := make([]any, 0, len(spec.Subcommands))
		for _, sub := range spec.Subcommands {
			subs = append(subs, commandSchema(sub))
		}
		out["subcommands"] = subs
	}
	if spec.DefaultSub != "" {
		out["default_subcommand"] = spec.DefaultSub
	}
	return out
}

func flagsSchema(flags []flagDef) []any {
	out := make([]any, 0, len(flags))
	seen := map[string]bool{}
	for _, flag := range flags {
		if seen[flag.token] {
			continue
		}
		seen[flag.token] = true
		out = append(out, flagSchema(flag))
	}
	return out
}

func flagSchema(flag flagDef) map[string]any {
	out := map[string]any{
		"flag":        flag.token,
		"description": flag.usage,
		"type":        "bool",
	}
	switch flag.kind {
	case flagString:
		out["type"] = "string"
	case flagInt:
		out["type"] = "integer"
	}
	if flag.valueName != "" {
		out["value"] = flag.valueName
	}
	return out
}

// agentGuide is emitted by "edition agent-guide" even on non-TTY stdout.
const agentGuide = `Edition CLI agent guide
========================

Configure once:
  edition auth configure --url http://127.0.0.1:8080 --token ed_app_...
  # or interactive/device login:
  edition auth login --url http://127.0.0.1:8080 --client-name my-agent
  # env vars also work: EDITION_URL and EDITION_API_TOKEN

Machine-readable discovery:
  edition agent-guide     # this guide
  edition schema            # JSON catalog of commands, flags, exit codes, conventions
  edition <command> --help  # usage and examples for any command or subcommand

Output behavior:
  - Non-TTY stdout defaults to compact JSON, so piping/capturing is safe.
  - --full restores bulky HTML/body fields; --fields id,title,url projects fields.
  - --ndjson emits one JSON object per line (unwraps "items" or top-level arrays).
  - Errors are one JSON line on stderr: {"error":"...","code":N,"status":HTTP} .
  - Exit codes: 0 ok, 1 runtime/5xx, 2 usage/400/409, 3 auth, 4 not found, 5 unreachable/timeout.

Common flows:
  edition health
  edition stream --scope all --filter unread --limit 20 --fields id,headline,feed_title,url
  edition search 'sqlite wal' --mode hybrid --limit 10
  edition article get 42 --format markdown
  edition compare 7                       # add --generate to spend AI requests on a new comparison
  edition article read 42 43              # or: printf '42\n43\n' | edition article read -
  edition save https://example.com/post --title 'Post' --tags reading --html-file -
  edition stream mark-all-read --scope feed --id 3 --dry-run
  edition saved list --filter unread
  edition feeds list --fields id,title,url,unread_count
  edition prompts set story_overview --prompt 'Summarize neutrally.'

Safety:
  - --dry-run reports planned deletes/mark-all-read work without mutating state.
  - Batch commands fail fast (exit 2) when no IDs are given and stdin is a TTY or empty.
  - stdin is never read unless requested (- marker or piped IDs/OPML).
`
