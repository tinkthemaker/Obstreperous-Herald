// Command edition runs the Edition feed reader server and its maintenance
// subcommands.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/obra/edition/internal/app"
	"github.com/obra/edition/internal/cli"
	"github.com/obra/edition/internal/clustering"
	"github.com/obra/edition/internal/config"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/importer"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/mcp"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
	"github.com/obra/edition/internal/version"
)

// cliStdin and stdinIsTerminal are package variables so tests can supply
// input and pretend whether a terminal is attached. cliReadPassword reads a
// password without echo when a terminal is present.
var (
	cliStdin        io.Reader = os.Stdin
	stdinIsTerminal           = func() bool {
		info, err := os.Stdin.Stat()
		return err == nil && info.Mode()&os.ModeCharDevice != 0
	}
	cliReadPassword = term.ReadPassword
)

// main runs the CLI and exits with its status code.
func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

// runCLI dispatches one Edition subcommand and returns its exit code: 0 on
// success, 1 on a runtime error, and 2 on a usage error.
func runCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	switch args[0] {
	case "help", "-h", "--help":
		if args[0] == "help" && len(args) > 1 {
			return cli.Run(context.Background(), args, cliEnvFor(stdout, stderr))
		}
		printUsage(stdout)
		return 0
	case "version", "--version", "-v":
		if len(args) > 1 {
			fmt.Fprintf(stderr, "edition %s: unexpected argument %q\n", args[0], args[1])
			return 2
		}
		fmt.Fprintf(stdout, "edition %s\n", version.String())
		return 0
	case "serve":
		return runServe(args[1:], stderr)
	case "import-opml":
		return runImportOPML(args[1:], stdout, stderr)
	case "import-freshrss":
		return runImportFreshRSS(args[1:], stdout, stderr)
	case "cluster-eval":
		return runClusterEval(args[1:], stdout, stderr)
	case "recluster":
		return runRecluster(args[1:], stdout, stderr)
	case "embed-backfill":
		return runEmbedBackfill(args[1:], stdout, stderr)
	case "source-groups":
		return runSourceGroups(args[1:], stdout, stderr)
	case "retry-jobs":
		return runRetryJobs(args[1:], stdout, stderr)
	case "prune":
		return runPrune(args[1:], stdout, stderr)
	case "backup":
		return runBackup(args[1:], stdout, stderr)
	case "mcp":
		return runMCP(args[1:], stdout, stderr)
	case "reset-password":
		return runResetPassword(args[1:], stdout, stderr)
	default:
		return cli.Run(context.Background(), args, cliEnvFor(stdout, stderr))
	}
}

// cliEnvFor builds the HTTP CLI environment wired to the command's IO streams.
func cliEnvFor(stdout, stderr io.Writer) cli.Env {
	env := cli.DefaultEnv()
	env.Stdout = stdout
	env.Stderr = stderr
	env.Stdin = cliStdin
	env.StdoutTTY = func() bool { return writerIsTTY(stdout) }
	env.StderrTTY = func() bool { return writerIsTTY(stderr) }
	env.StdinTTY = stdinIsTerminal
	return env
}

func writerIsTTY(w io.Writer) bool {
	file, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// printUsage writes the top-level command help.
func printUsage(w io.Writer) {
	cli.PrintUsage(w)
}

// runResetPassword replaces one database user's password and invalidates every
// existing session of that user.
func runResetPassword(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reset-password", flag.ContinueOnError)
	username := fs.String("username", "", "database username (optional when one user exists)")
	passwordStdin := fs.Bool("password-stdin", false, "read the new password from standard input")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition reset-password: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if !*passwordStdin && !stdinIsTerminal() {
		fmt.Fprintln(stderr, "edition reset-password: refusing to read a password from a non-terminal; pass --password-stdin")
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition reset-password: load config: %v\n", err)
		return 1
	}
	ctx := context.Background()
	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition reset-password: open database: %v\n", err)
		return 1
	}
	defer d.Close()

	var password string
	if !*passwordStdin && stdinIsTerminal() {
		fmt.Fprint(stderr, "New password: ")
		raw, err := cliReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(stderr)
		if err != nil {
			fmt.Fprintf(stderr, "edition reset-password: read password: %v\n", err)
			return 1
		}
		password = strings.TrimRight(string(raw), "\r\n")
	} else {
		if !*passwordStdin {
			fmt.Fprint(stderr, "New password: ")
		}
		line, err := bufio.NewReader(cliStdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintf(stderr, "edition reset-password: read password: %v\n", err)
			return 1
		}
		password = strings.TrimRight(line, "\r\n")
	}

	user, err := service.NewAuthService(d).ResetPassword(ctx, *username, password)
	switch {
	case errors.Is(err, service.ErrAmbiguousUser):
		fmt.Fprintln(stderr, "edition reset-password: multiple users exist; pass --username <name>")
		return 2
	case errors.Is(err, service.ErrNotFound) && strings.TrimSpace(*username) != "":
		fmt.Fprintf(stderr, "edition reset-password: user %q not found\n", *username)
		return 1
	case errors.Is(err, service.ErrNotFound):
		fmt.Fprintln(stderr, "no database user exists; complete first-run setup in the web UI or set EDITION_PASSWORD")
		return 1
	case errors.Is(err, service.ErrInvalidInput):
		fmt.Fprintln(stderr, "edition reset-password: password must be between 8 and 72 bytes")
		return 2
	case err != nil:
		fmt.Fprintf(stderr, "edition reset-password: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Password updated for %s; existing sessions invalidated.\n", user.Username)
	return 0
}

// runPrune deletes old articles and social posts according to retention
// limits. Flags default to the loaded configuration, so environment settings
// drive the command when no flags are given.
func runPrune(args []string, stdout, stderr io.Writer) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition prune: load config: %v\n", err)
		return 1
	}

	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	days := fs.Int("days", cfg.RetentionDays, "delete read, unsaved articles older than N days (0 disables)")
	unreadDays := fs.Int("unread-days", cfg.UnreadRetentionDays, "delete unread, unsaved articles older than N days (0 disables)")
	socialDays := fs.Int("social-days", cfg.SocialRetentionDays, "delete unattached social posts older than N days (0 disables)")
	dryRun := fs.Bool("dry-run", false, "report what would be deleted without modifying the database")
	vacuum := fs.Bool("vacuum", false, "run VACUUM and truncate the WAL after pruning")
	jsonOut := fs.Bool("json", false, "print the prune result as JSON")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition prune: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *days < 0 || *unreadDays < 0 || *socialDays < 0 {
		fmt.Fprintln(stderr, "edition prune: retention day flags must not be negative")
		return 2
	}
	if *days == 0 && *unreadDays == 0 && *socialDays == 0 {
		fmt.Fprintln(stderr, "edition prune: no retention limits set; pass --days, --unread-days, or --social-days (or set EDITION_RETENTION_DAYS)")
		return 2
	}

	ctx := context.Background()
	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition prune: %v\n", err)
		return 1
	}
	defer d.Close()

	result, err := service.NewRetentionService(d).WithSourceGroups(clustering.NewSourceGrouper(d)).Prune(ctx, service.PruneOptions{
		ArticleDays:       *days,
		UnreadArticleDays: *unreadDays,
		SocialDays:        *socialDays,
		Vacuum:            *vacuum,
		DryRun:            *dryRun,
	})
	if err != nil {
		if errors.Is(err, service.ErrInvalidInput) {
			fmt.Fprintf(stderr, "edition prune: %v\n", err)
			return 2
		}
		fmt.Fprintf(stderr, "edition prune: %v\n", err)
		return 1
	}

	if *jsonOut {
		if err := json.NewEncoder(stdout).Encode(result); err != nil {
			fmt.Fprintf(stderr, "edition prune: write JSON result: %v\n", err)
			return 1
		}
		return 0
	}
	yesNo := func(value bool) string {
		if value {
			return "yes"
		}
		return "no"
	}
	fmt.Fprintf(stdout, "Dry run: %s\n", yesNo(result.DryRun))
	fmt.Fprintf(stdout, "Articles deleted: %d (read %d, unread %d)\n",
		result.ArticlesDeleted, result.ReadArticlesDeleted, result.UnreadArticlesDeleted)
	fmt.Fprintf(stdout, "Article embeddings deleted: %d\n", result.ArticleEmbeddingsDeleted)
	fmt.Fprintf(stdout, "Clusters deleted: %d, updated: %d\n",
		result.ClustersDeleted, result.ClustersUpdated)
	fmt.Fprintf(stdout, "Social posts deleted: %d, embeddings deleted: %d, accounts deleted: %d\n",
		result.SocialPostsDeleted, result.SocialEmbeddingsDeleted, result.SocialAccountsDeleted)
	fmt.Fprintf(stdout, "Backlink cache entries deleted: %d\n", result.BacklinkCacheDeleted)
	fmt.Fprintf(stdout, "Coverage cache entries deleted: %d\n", result.CoverageCacheDeleted)
	fmt.Fprintf(stdout, "Feedback rows deleted: %d\n", result.FeedbackDeleted)
	fmt.Fprintf(stdout, "Jobs deleted: %d\n", result.JobsDeleted)
	fmt.Fprintf(stdout, "Vacuumed: %s\n", yesNo(result.Vacuumed))
	return 0
}

// parseFlags parses args into fs. It reports the exit code to use and whether
// parsing succeeded; help requests return (0, false).
func parseFlags(fs *flag.FlagSet, args []string, stderr io.Writer) (int, bool) {
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, false
		}
		return 2, false
	}
	return 0, true
}

// openDatabase opens the configured database and applies migrations.
func openDatabase(ctx context.Context, cfg config.Config) (*db.DB, error) {
	d, err := db.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(ctx, d); err != nil {
		d.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	return d, nil
}

// runServe runs the HTTP server until SIGINT or SIGTERM.
func runServe(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition serve: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition serve: load config: %v\n", err)
		return 1
	}

	application, err := app.New(context.Background(), cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition serve: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := application.RunServer(ctx); err != nil {
		fmt.Fprintf(stderr, "edition serve: %v\n", err)
		return 1
	}
	return 0
}

// runImportOPML imports subscriptions directly into the configured local database.
func runImportOPML(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("import-opml", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: edition import-opml [<file> | -] (default: standard input)")
	}
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 1 || (fs.NArg() == 0 && stdinIsTerminal()) {
		fs.Usage()
		return 2
	}
	source := cliStdin
	if fs.NArg() == 1 && fs.Arg(0) != "-" {
		f, err := os.Open(fs.Arg(0))
		if err != nil {
			fmt.Fprintln(stderr, "edition import-opml: could not open input file")
			return 1
		}
		defer f.Close()
		source = f
	}

	// A decoder can finish after the first root element. Read one byte past
	// the limit before opening the database so trailing input counts too.
	document, err := io.ReadAll(io.LimitReader(source, model.MaxOPMLBytes+1))
	if err != nil {
		fmt.Fprintln(stderr, "edition import-opml: could not read input")
		return 1
	}
	if len(document) > model.MaxOPMLBytes {
		fmt.Fprintln(stderr, "edition import-opml: OPML exceeds the 2 MiB input limit")
		return 1
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(stderr, "edition import-opml: invalid Edition configuration")
		return 1
	}
	ctx := context.Background()
	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintln(stderr, "edition import-opml: could not open or migrate the Edition database")
		return 1
	}
	defer d.Close()

	imported, err := feeds.NewOPMLService(d).ImportOPML(ctx, bytes.NewReader(document))
	if err != nil {
		// Codec errors can include subscription URLs and folder names.
		fmt.Fprintln(stderr, "edition import-opml: import failed; check the OPML document and database write access")
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "{\"imported\":%d}\n", imported); err != nil {
		fmt.Fprintln(stderr, "edition import-opml: could not write import count")
		return 1
	}
	return 0
}

// importStats is the machine-readable import summary printed as the first
// stdout line.
type importStats struct {
	Categories      int `json:"categories"`
	Feeds           int `json:"feeds"`
	EntriesRead     int `json:"entries_read"`
	EntriesInserted int `json:"entries_inserted"`
	JobsEnqueued    int `json:"jobs_enqueued"`
}

// runImportFreshRSS imports a FreshRSS SQLite snapshot into Edition's SQLite
// database.
func runImportFreshRSS(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("import-freshrss", flag.ContinueOnError)
	dbPath := fs.String("db", "", "path to the FreshRSS SQLite database (required)")
	clusterDays := fs.Int("cluster-days", 30, "days of imported entries to enqueue background jobs for")
	batchSize := fs.Int("batch-size", 2000, "entries copied per batch")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition import-freshrss: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *dbPath == "" {
		fmt.Fprintln(stderr, "edition import-freshrss: --db is required")
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition import-freshrss: load config: %v\n", err)
		return 1
	}

	ctx := context.Background()
	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition import-freshrss: %v\n", err)
		return 1
	}
	defer d.Close()

	stats, err := importer.ImportFreshRSS(ctx, d, jobs.NewQueue(d), importer.FreshRSSOptions{
		DBPath:      *dbPath,
		ClusterDays: *clusterDays,
		BatchSize:   *batchSize,
	})
	if err != nil {
		fmt.Fprintf(stderr, "edition import-freshrss: %v\n", err)
		return 1
	}

	summary := importStats{
		Categories:      stats.Categories,
		Feeds:           stats.Feeds,
		EntriesRead:     stats.EntriesRead,
		EntriesInserted: stats.EntriesInserted,
		JobsEnqueued:    stats.JobsEnqueued,
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		fmt.Fprintf(stderr, "edition import-freshrss: encode stats: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, string(encoded))
	fmt.Fprintf(stdout,
		"Imported %d categories, %d feeds, %d entries (%d new), enqueued %d jobs.\n",
		stats.Categories, stats.Feeds, stats.EntriesRead, stats.EntriesInserted, stats.JobsEnqueued)
	return 0
}

// runClusterEval compares clustering models and writes Markdown and HTML
// reports.
func runClusterEval(args []string, stdout, stderr io.Writer) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition cluster-eval: load config: %v\n", err)
		return 1
	}

	fs := flag.NewFlagSet("cluster-eval", flag.ContinueOnError)
	days := fs.Int("days", 7, "article window in days")
	embedModels := fs.String("embed", cfg.EmbedModel, "comma-separated embedding models")
	deciderModels := fs.String("deciders", cfg.DeciderModel, "comma-separated decision models")
	outDir := fs.String("out", "", "report output directory (required)")
	maxArticles := fs.Int("max-articles", 0, "maximum articles to evaluate (0 means all)")
	llmModel := fs.String("llm", cfg.LLMModel, "language model used for overview samples")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition cluster-eval: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *outDir == "" {
		fmt.Fprintln(stderr, "edition cluster-eval: --out is required")
		return 2
	}
	if !cfg.AIReady() {
		fmt.Fprintf(stderr, "edition cluster-eval: LUNAROUTE_API_KEY or a provider is required for: %s\n",
			strings.Join(cfg.MissingAIRoles(), ", "))
		return 1
	}

	ctx := context.Background()
	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition cluster-eval: %v\n", err)
		return 1
	}
	defer d.Close()

	clients, _ := app.NewAIClientsWithDB(cfg, d, nil)
	summary, err := clustering.RunClusterEval(ctx, d, clients.Embedder, clients.Decider, clients.LLM, clustering.EvalOptions{
		Days:          *days,
		EmbedModels:   normalizeEmbedModels(cfg, splitCSV(*embedModels)),
		DeciderModels: splitCSV(*deciderModels),
		LLMModel:      *llmModel,
		OutDir:        *outDir,
		MaxArticles:   *maxArticles,
	})
	if err != nil {
		fmt.Fprintf(stderr, "edition cluster-eval: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Evaluated %d articles across %d runs.\n", summary.ArticleCount, len(summary.Runs))
	for _, run := range summary.Runs {
		fmt.Fprintf(stdout,
			"- embed=%s decider=%s clusters=%d largest=%d embed_calls=%d embed_ms=%d decide_calls=%d decide_ms=%d clustering_ms=%d\n",
			run.EmbedModel, run.DeciderModel, run.ClusterCount, run.LargestCluster,
			run.EmbedCalls, run.EmbeddingMs, run.DecideCalls, run.DecideLatencyMs, run.ClusteringMs)
	}
	agreementKeys := make([]string, 0, len(summary.PairwiseAgreement))
	for key := range summary.PairwiseAgreement {
		agreementKeys = append(agreementKeys, key)
	}
	sort.Strings(agreementKeys)
	for _, key := range agreementKeys {
		fmt.Fprintf(stdout, "- agreement %s: %.2f\n", key, summary.PairwiseAgreement[key])
	}
	fmt.Fprintf(stdout, "report: %s\n", summary.ReportMDPath)
	fmt.Fprintf(stdout, "html report: %s\n", summary.ReportHTMLPath)
	return 0
}

// runRetryJobs gives failed background jobs a fresh start.
func runRetryJobs(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("retry-jobs", flag.ContinueOnError)
	kind := fs.String("kind", "", "only retry failed jobs of this kind, such as story_cluster")
	dryRun := fs.Bool("dry-run", false, "report failed jobs without retrying them")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition retry-jobs: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition retry-jobs: load config: %v\n", err)
		return 1
	}
	ctx := context.Background()
	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition retry-jobs: %v\n", err)
		return 1
	}
	defer d.Close()

	// A feed-only server finishes AI jobs without doing them, so retrying them
	// now would lose the work.
	var except []string
	if !cfg.AIReady() {
		except = app.AIJobKinds
		fmt.Fprintf(stdout, "AI is not configured (missing: %s), so failed AI jobs are left for later.\n",
			strings.Join(cfg.MissingAIRoles(), ", "))
	}
	counts, err := jobs.NewQueue(d).RetryFailed(ctx, *kind, *dryRun, except...)
	if err != nil {
		fmt.Fprintf(stderr, "edition retry-jobs: %v\n", err)
		return 1
	}
	if len(counts) == 0 {
		fmt.Fprintln(stdout, "No failed jobs to retry.")
		return 0
	}
	var total int64
	for _, count := range counts {
		total += count
	}
	verb, noun := "Retrying", "jobs"
	if *dryRun {
		verb = "Would retry"
	}
	if total == 1 {
		noun = "job"
	}
	fmt.Fprintf(stdout, "%s %d failed %s:\n", verb, total, noun)
	for _, jobKind := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(stdout, "  %s: %d\n", jobKind, counts[jobKind])
	}
	return 0
}

// runRecluster enqueues a full or topic-only reclustering pass over recent
// articles.
func runRecluster(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("recluster", flag.ContinueOnError)
	days := fs.Int("days", 30, "article window in days")
	topicsOnly := fs.Bool("topics-only", false, "only rediscover topics, assign topics, and refresh ranking")
	runNow := fs.Bool("run-now", false, "drain the queue before exiting")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition recluster: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *days <= 0 {
		fmt.Fprintln(stderr, "edition recluster: --days must be positive")
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition recluster: load config: %v\n", err)
		return 1
	}

	ctx := context.Background()
	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition recluster: %v\n", err)
		return 1
	}
	defer d.Close()

	queue := jobs.NewQueue(d)
	type reclusterArticle struct {
		id            int64
		embedded      bool
		topicEligible bool
	}

	rows, err := d.Query(ctx, `
		SELECT a.id,
		       EXISTS (
		           SELECT 1 FROM article_embeddings e
		           WHERE e.article_id = a.id AND e.model = ?
		       ),
		       f.kind != 'manual'
		FROM articles a
		JOIN feeds f ON f.id = a.feed_id
		WHERE a.published_at >= ?
		ORDER BY a.id`,
		cfg.EmbedModel,
		db.FormatTime(time.Now().UTC().Add(-time.Duration(*days)*24*time.Hour)))
	if err != nil {
		fmt.Fprintf(stderr, "edition recluster: query recent articles: %v\n", err)
		return 1
	}

	articles := make([]reclusterArticle, 0)
	for rows.Next() {
		var article reclusterArticle
		if err := rows.Scan(&article.id, &article.embedded, &article.topicEligible); err != nil {
			rows.Close()
			fmt.Fprintf(stderr, "edition recluster: scan recent article: %v\n", err)
			return 1
		}
		articles = append(articles, article)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		fmt.Fprintf(stderr, "edition recluster: iterate recent articles: %v\n", err)
		return 1
	}
	rows.Close()

	embedCount, clusterCount, assignmentCount := 0, 0, 0

	// Enqueue only after the read cursor is closed, so a slow insert never
	// holds the article scan open.
	if !*topicsOnly {
		for _, article := range articles {
			payload := map[string]int64{"article_id": article.id}
			kind := jobs.KindEmbed
			if article.embedded {
				kind = jobs.KindStoryCluster
				clusterCount++
			} else {
				embedCount++
			}
			if err := queue.Enqueue(ctx, kind, "", payload); err != nil {
				fmt.Fprintf(stderr, "edition recluster: enqueue %s for article %d: %v\n", kind, article.id, err)
				return 1
			}
		}
	}

	if err := queue.Enqueue(ctx, jobs.KindTopicDiscover, "", map[string]int{"lookback_days": *days}); err != nil {
		fmt.Fprintf(stderr, "edition recluster: enqueue topic discovery: %v\n", err)
		return 1
	}

	// Topic assignment runs after discovery so a freshly populated database
	// has topics to assign articles to. Manual saved links are excluded, like
	// topic discovery and backfill.
	for _, article := range articles {
		if !article.embedded || !article.topicEligible {
			continue
		}
		payload := map[string]int64{"article_id": article.id}
		if err := queue.Enqueue(ctx, jobs.KindTopicAssign, "", payload); err != nil {
			fmt.Fprintf(stderr, "edition recluster: enqueue topic_assign for article %d: %v\n", article.id, err)
			return 1
		}
		assignmentCount++
	}

	if err := queue.Enqueue(ctx, jobs.KindRankRefresh, "", struct{}{}); err != nil {
		fmt.Fprintf(stderr, "edition recluster: enqueue rank refresh: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Enqueued %d embed jobs, %d story cluster jobs, 1 topic discovery job, %d topic assignment jobs, and 1 rank refresh.\n",
		embedCount, clusterCount, assignmentCount)

	if *runNow {
		application, err := app.New(ctx, cfg, app.WithDB(d))
		if err != nil {
			fmt.Fprintf(stderr, "edition recluster: %v\n", err)
			return 1
		}
		const drainCap = 100000
		ran := 0
		more := true
		for more && ran < drainCap {
			more, err = application.Queue.RunOnce(ctx)
			if err != nil {
				fmt.Fprintf(stderr, "edition recluster: run queue: %v\n", err)
				return 1
			}
			if more {
				ran++
			}
		}
		if more {
			slog.Warn("recluster: --run-now drain cap reached with jobs still pending", "cap", drainCap)
		}
		fmt.Fprintf(stdout, "Ran %d jobs.\n", ran)
	}

	return 0
}

// runEmbedBackfill embeds historical articles that are missing an embedding
// for the configured model, newest first, until the archive is exhausted, the
// --limit is reached, or the process is interrupted.
func runEmbedBackfill(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("embed-backfill", flag.ContinueOnError)
	batchSize := fs.Int("batch-size", 64, "articles embedded per batch")
	limit := fs.Int("limit", 0, "maximum articles to embed (0 means all)")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition embed-backfill: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *batchSize <= 0 {
		fmt.Fprintln(stderr, "edition embed-backfill: --batch-size must be positive")
		return 2
	}
	if *limit < 0 {
		fmt.Fprintln(stderr, "edition embed-backfill: --limit must not be negative")
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition embed-backfill: load config: %v\n", err)
		return 1
	}
	if embedEndpoint, _, _ := cfg.AIEndpoints(); !embedEndpoint.Ready() {
		fmt.Fprintln(stderr, "edition embed-backfill: LUNAROUTE_API_KEY or EDITION_EMBED_PROVIDER is required")
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition embed-backfill: %v\n", err)
		return 1
	}
	defer d.Close()

	clients, _ := app.NewAIClientsWithDB(cfg, d, nil)
	embedder := clustering.NewArticleEmbedder(d, clients.Embedder, jobs.NewQueue(d), cfg.EmbedModel)

	embedded := 0
	for *limit == 0 || embedded < *limit {
		batch := *batchSize
		if *limit > 0 {
			if remaining := *limit - embedded; batch > remaining {
				batch = remaining
			}
		}
		count, err := embedder.EmbedArchiveBatch(ctx, batch)
		if err != nil {
			fmt.Fprintf(stderr, "edition embed-backfill: %v\n", err)
			return 1
		}
		if count == 0 {
			break
		}
		embedded += count
		fmt.Fprintf(stdout, "Embedded %d (%d total).\n", count, embedded)
	}

	fmt.Fprintf(stdout, "Backfill complete: %d embedded in this run.\n", embedded)
	return 0
}

// runMCP starts a zero-dependency JSON-RPC 2.0 MCP stdio server backed by an
// Edition HTTP server. All logs go to stderr so stdout remains pure JSON-RPC.
func runMCP(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	defaultURL := strings.TrimSpace(os.Getenv("EDITION_URL"))
	if defaultURL == "" {
		defaultURL = "http://127.0.0.1:8080"
	}
	baseURL := fs.String("url", defaultURL, "Edition server base URL")
	token := fs.String("token", strings.TrimSpace(os.Getenv("EDITION_API_TOKEN")), "Edition Bearer API token")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition mcp: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := mcp.NewServer(mcp.Config{
		BaseURL: *baseURL,
		Token:   *token,
		Version: version.String(),
	})
	if err := srv.Serve(ctx, cliStdin, stdout); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(stderr, "edition mcp: %v\n", err)
		return 1
	}
	return 0
}

// runBackup writes a compacted, online SQLite snapshot via VACUUM INTO.
func runBackup(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	overwrite := fs.Bool("overwrite", false, "replace an existing file at the destination path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "edition backup: usage: edition backup [--overwrite] [--json] <dest-path>")
		return 2
	}
	dest := fs.Arg(0)

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition backup: load config: %v\n", err)
		return 1
	}
	if cfg.DatabasePath != ":memory:" && !strings.HasPrefix(cfg.DatabasePath, "file:") {
		info, err := os.Stat(cfg.DatabasePath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(stderr, "edition backup: source database %q does not exist\n", cfg.DatabasePath)
				return 1
			}
			fmt.Fprintf(stderr, "edition backup: stat source database %q: %v\n", cfg.DatabasePath, err)
			return 1
		}
		if info.IsDir() {
			fmt.Fprintf(stderr, "edition backup: source database %q is a directory\n", cfg.DatabasePath)
			return 1
		}
	}
	ctx := context.Background()
	d, err := db.Open(ctx, cfg.DatabasePath)
	if err != nil {
		fmt.Fprintf(stderr, "edition backup: %v\n", err)
		return 1
	}
	defer d.Close()

	size, err := d.BackupTo(ctx, dest, *overwrite)
	if err != nil {
		fmt.Fprintf(stderr, "edition backup: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		if err := enc.Encode(map[string]any{"path": dest, "bytes": size}); err != nil {
			fmt.Fprintf(stderr, "edition backup: encode output: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "Backup written to %s (%d bytes).\n", dest, size)
	return 0
}

// runSourceGroups writes an HTML report of the articles the source grouping
// rule merges and nearly merges, for checking the rule against a real archive.
func runSourceGroups(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("source-groups", flag.ContinueOnError)
	days := fs.Int("days", 30, "story window in days")
	out := fs.String("out", "", "report file to write (required)")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "edition source-groups: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *out == "" {
		fmt.Fprintln(stderr, "edition source-groups: --out is required")
		return 2
	}
	if *days <= 0 {
		fmt.Fprintln(stderr, "edition source-groups: --days must be positive")
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "edition source-groups: load config: %v\n", err)
		return 1
	}
	ctx := context.Background()
	d, err := openDatabase(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "edition source-groups: %v\n", err)
		return 1
	}
	defer d.Close()

	var page bytes.Buffer
	summary, err := clustering.WriteSourceReport(ctx, d, *days, time.Now(), &page)
	if err != nil {
		fmt.Fprintf(stderr, "edition source-groups: %v\n", err)
		return 1
	}
	if err := os.WriteFile(*out, page.Bytes(), 0o600); err != nil {
		fmt.Fprintf(stderr, "edition source-groups: write report: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Checked %d stories: %d merged pairs, %d near misses, %d link posts near the word limit.\nreport: %s\n",
		summary.Clusters, summary.Merged, summary.NearMisses, summary.LinkPosts, *out)
	return 0
}

// splitCSV splits a comma-separated flag value, trimming whitespace and
// dropping empty entries.
func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			values = append(values, trimmed)
		}
	}
	return values
}

// normalizeEmbedModels gives bare embedding model names the ollama/ storage
// namespace when the embeddings role uses Ollama, matching config.Load's
// prefix on EmbedModel so cluster-eval vectors stay isolated from LunaRoute's.
func normalizeEmbedModels(cfg config.Config, models []string) []string {
	if cfg.EmbedEndpoint.Provider != config.ProviderOllama {
		return models
	}
	normalized := make([]string, len(models))
	for i, modelName := range models {
		if strings.HasPrefix(modelName, config.OllamaEmbedPrefix) {
			normalized[i] = modelName
		} else {
			normalized[i] = config.OllamaEmbedPrefix + modelName
		}
	}
	return normalized
}
