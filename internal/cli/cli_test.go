package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/app"
	"github.com/obra/edition/internal/cli"
	"github.com/obra/edition/internal/config"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

const testAPIToken = "ed_app_cli_test_token"

type cliTestEmbedder struct{}

func (e *cliTestEmbedder) Embed(_ context.Context, _ string, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		lower := strings.ToLower(text)
		switch {
		case strings.Contains(lower, "rust"):
			out[i] = []float32{1, 0}
		case strings.Contains(lower, "lifetime"), strings.Contains(lower, "borrow"):
			out[i] = []float32{0.9, 0.1}
		case strings.Contains(lower, "sqlite"):
			out[i] = []float32{0, 1}
		default:
			out[i] = []float32{0.5, 0.5}
		}
	}
	return out, nil
}

type cliTestDecider struct{}

func (d *cliTestDecider) Decide(_ context.Context, _ string, _ string, prompts map[string]string) (map[string]float64, error) {
	out := make(map[string]float64, len(prompts))
	for key := range prompts {
		out[key] = 0.1
	}
	return out, nil
}

type cliTestLLM struct{}

func (l *cliTestLLM) GenerateJSON(_ context.Context, _ string, _ string, _ string, _ any) error {
	return errors.New("cli test LLM not configured")
}

type cliRunResult struct {
	code   int
	stdout string
	stderr string
}

type cliTest struct {
	t           *testing.T
	ctx         context.Context
	application *app.App
	db          *db.DB
	server      *httptest.Server
	baseURL     string
	token       string
	configHome  string
	homeDir     string
	env         map[string]string
	tty         bool
	stdin       io.Reader
	stdinTTY    bool
	sleep       func(context.Context, time.Duration) error
}

func newCLITest(t *testing.T, withAI bool) *cliTest {
	t.Helper()
	d := db.NewTestDB(t)
	tmp := t.TempDir()
	configHome := filepath.Join(tmp, "config")
	homeDir := filepath.Join(tmp, "home")
	if err := os.MkdirAll(configHome, 0o700); err != nil {
		t.Fatalf("mkdir config home: %v", err)
	}
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	cfg := config.Config{
		Password:          "hunter2",
		SessionSecret:     "cli-e2e-secret",
		APIToken:          testAPIToken,
		EmbedModel:        "test-embed",
		DeciderModel:      "test-decider",
		LLMModel:          "test-llm",
		PublicURL:         "http://edition.test",
		AllowPrivateFeeds: true,
		Timezone:          "UTC",
	}
	opts := []app.Option{app.WithDB(d)}
	if withAI {
		opts = append(opts, app.WithLunaRouteClients(&cliTestEmbedder{}, &cliTestDecider{}, &cliTestLLM{}))
	}
	application, err := app.New(context.Background(), cfg, opts...)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	server := httptest.NewServer(application.Handler)
	t.Cleanup(server.Close)

	return &cliTest{
		t:           t,
		ctx:         context.Background(),
		application: application,
		db:          d,
		server:      server,
		baseURL:     server.URL,
		token:       testAPIToken,
		configHome:  configHome,
		homeDir:     homeDir,
		env: map[string]string{
			"XDG_CONFIG_HOME": configHome,
		},
	}
}

// requirePrivateFile checks that only the owner can read path. Windows has no
// such file mode, so there it only checks that the file exists.
func requirePrivateFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat private file: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("permissions of %s = %o, want 600", path, perm)
	}
}

func (c *cliTest) configPath() string {
	return filepath.Join(c.configHome, "edition", "config.json")
}

func (c *cliTest) writeConfig(t *testing.T, url, token string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(c.configPath()), 0o700); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	raw, err := json.Marshal(map[string]string{"url": url, "token": token})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := os.WriteFile(c.configPath(), raw, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func (c *cliTest) run(args ...string) cliRunResult {
	c.t.Helper()
	var stdout, stderr bytes.Buffer
	stdin := c.stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	env := cli.Env{
		Stdin:  stdin,
		Stdout: &stdout,
		Stderr: &stderr,
		StdoutTTY: func() bool {
			return c.tty
		},
		StderrTTY: func() bool {
			return c.tty
		},
		StdinTTY: func() bool {
			return c.stdinTTY
		},
		Getenv: func(key string) string {
			if value, ok := c.env[key]; ok {
				return value
			}
			return ""
		},
		HomeDir: func() (string, error) {
			return c.homeDir, nil
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			if c.sleep != nil {
				return c.sleep(ctx, d)
			}
			return nil
		},
		Now: func() time.Time {
			return time.Date(2026, 12, 19, 7, 0, 0, 0, time.UTC)
		},
	}
	code := cli.Run(c.ctx, args, env)
	return cliRunResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func (c *cliTest) runAPI(args ...string) cliRunResult {
	c.t.Helper()
	full := append([]string{"--url", c.baseURL, "--token", c.token}, args...)
	return c.run(full...)
}

func decodeJSONMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode JSON map from %q: %v", raw, err)
	}
	return out
}

func decodeJSONArray(t *testing.T, raw string) []any {
	t.Helper()
	var out []any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode JSON array from %q: %v", raw, err)
	}
	return out
}

func decodeStructuredError(t *testing.T, raw string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != 1 {
		t.Fatalf("structured error should be one line, got %q", raw)
	}
	return decodeJSONMap(t, lines[0])
}

type cliArticleSpec struct {
	Title         string
	ContentText   string
	ContentHTML   string
	ExtractedHTML string
	ExtractedText string
	PublishedAt   time.Time
	IsRead        bool
	IsSaved       bool
	SourceMeta    string
}

func seedCLIFeed(t *testing.T, d *db.DB, title, url string) int64 {
	t.Helper()
	var id int64
	if err := d.WriteQueryRow(context.Background(),
		`INSERT INTO feeds (kind, url, title) VALUES ('rss', ?, ?) RETURNING id`, url, title).Scan(&id); err != nil {
		t.Fatalf("seed feed: %v", err)
	}
	return id
}

func seedCLIArticle(t *testing.T, d *db.DB, feedID int64, spec cliArticleSpec) int64 {
	t.Helper()
	published := spec.PublishedAt
	if published.IsZero() {
		published = time.Now().UTC()
	}
	var sourceMeta any
	if spec.SourceMeta != "" {
		sourceMeta = spec.SourceMeta
	}
	var id int64
	if err := d.WriteQueryRow(context.Background(), `
		INSERT INTO articles (
			feed_id, guid, url, title, content_html, content_text,
			extracted_html, extracted_text, source_meta, published_at, is_read, is_saved
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		feedID, spec.Title, "https://example.com/"+strings.ReplaceAll(spec.Title, " ", "-"),
		spec.Title, spec.ContentHTML, spec.ContentText,
		spec.ExtractedHTML, spec.ExtractedText, sourceMeta,
		db.FormatTime(published), spec.IsRead, spec.IsSaved).Scan(&id); err != nil {
		t.Fatalf("seed article: %v", err)
	}
	return id
}

func seedEmbedding(t *testing.T, d *db.DB, articleID int64, vec []float32) {
	t.Helper()
	if err := db.UpsertArticleEmbedding(context.Background(), d, articleID, "test-embed", vec); err != nil {
		t.Fatalf("seed embedding: %v", err)
	}
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) {
	panic("stdin must not be read unless --html-file - is passed")
}

func TestCLIConfigResolutionAuthConfigureAndStatus(t *testing.T) {
	c := newCLITest(t, false)

	// Configure writes config.json with 0600 permissions.
	res := c.run("auth", "configure", "--url", c.baseURL, "--token", c.token)
	if res.code != cli.ExitOK {
		t.Fatalf("auth configure exit = %d, stderr = %s", res.code, res.stderr)
	}
	requirePrivateFile(t, c.configPath())
	raw, err := os.ReadFile(c.configPath())
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}
	var saved map[string]string
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("decode config file: %v", err)
	}
	if saved["url"] != c.baseURL || saved["token"] != c.token {
		t.Fatalf("config file = %v, want url/token", saved)
	}
	if strings.Contains(res.stdout, c.token) {
		t.Fatalf("configure stdout leaked full token: %s", res.stdout)
	}

	// Configure on non-TTY fails fast with exit 2 when required flags are missing.
	for _, args := range [][]string{
		{"auth", "configure", "--url", c.baseURL},
		{"auth", "configure", "--token", c.token},
		{"auth", "configure"},
	} {
		res = c.run(args...)
		if res.code != cli.ExitUsage {
			t.Fatalf("%v exit = %d, want %d; stderr = %s", args, res.code, cli.ExitUsage, res.stderr)
		}
		errObj := decodeStructuredError(t, res.stderr)
		if int(errObj["code"].(float64)) != cli.ExitUsage {
			t.Fatalf("%v structured error = %v", args, errObj)
		}
	}

	// Status reads the config file, calls /api/auth/status, and never echoes the token.
	res = c.run("auth", "status")
	if res.code != cli.ExitOK {
		t.Fatalf("auth status exit = %d, stderr = %s", res.code, res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, c.token) {
		t.Fatalf("auth status leaked full token: stdout=%s stderr=%s", res.stdout, res.stderr)
	}
	status := decodeJSONMap(t, res.stdout)
	if status["url"] != c.baseURL || status["token_configured"] != true {
		t.Fatalf("auth status = %v", status)
	}
	if _, ok := status["auth_enabled"]; !ok {
		t.Fatalf("auth status missing server auth fields: %v", status)
	}

	// Environment variables override the config file; flags override env.
	c.env["EDITION_URL"] = "http://127.0.0.1:1"
	c.env["EDITION_API_TOKEN"] = "wrong-token"
	res = c.run("--timeout", "300ms", "health")
	if res.code != cli.ExitUnreachable {
		t.Fatalf("env override exit = %d, want %d; stderr = %s", res.code, cli.ExitUnreachable, res.stderr)
	}
	res = c.run("--url", c.baseURL, "--token", c.token, "stream")
	if res.code != cli.ExitOK {
		t.Fatalf("flag override exit = %d, want 0; stderr = %s", res.code, res.stderr)
	}
	delete(c.env, "EDITION_URL")
	delete(c.env, "EDITION_API_TOKEN")

	// Invalid --timeout is a usage error.
	res = c.run("--timeout", "not-a-duration", "health")
	if res.code != cli.ExitUsage {
		t.Fatalf("bad timeout exit = %d, want %d; stderr = %s", res.code, cli.ExitUsage, res.stderr)
	}
}

func TestCLIDeviceLoginSavesToken(t *testing.T) {
	c := newCLITest(t, false)
	// Pre-populate URL in config so login preserves it.
	c.writeConfig(t, c.baseURL, "")

	approved := false
	c.sleep = func(ctx context.Context, _ time.Duration) error {
		if approved {
			return nil
		}
		approved = true
		var userCode string
		if err := c.db.QueryRow(ctx, `SELECT user_code FROM device_auth_codes ORDER BY created_at DESC LIMIT 1`).Scan(&userCode); err != nil {
			return err
		}
		_, _, err := c.application.DeviceAuth.Approve(ctx, userCode, nil, true)
		return err
	}

	res := c.run("auth", "login", "--client-name", "cli-test")
	if res.code != cli.ExitOK {
		t.Fatalf("auth login exit = %d, stderr = %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stdout, "user_code") || !strings.Contains(res.stdout, "verification_uri") {
		t.Fatalf("login output missing verification info: %s", res.stdout)
	}
	requirePrivateFile(t, c.configPath())
	raw, _ := os.ReadFile(c.configPath())
	var saved map[string]string
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("decode config after login: %v", err)
	}
	if saved["url"] != c.baseURL || !strings.HasPrefix(saved["token"], "ed_") {
		t.Fatalf("login saved config = %v", saved)
	}
}

func TestCLIExitCodesAndStructuredErrors(t *testing.T) {
	c := newCLITest(t, false)

	res := c.runAPI("health")
	if res.code != cli.ExitOK {
		t.Fatalf("health exit = %d, stderr = %s", res.code, res.stderr)
	}
	health := decodeJSONMap(t, res.stdout)
	if health["status"] != "ok" {
		t.Fatalf("health = %v", health)
	}

	// HTTP 401 -> ExitAuth 3 with structured error on non-TTY.
	res = c.run("--url", c.baseURL, "stream")
	if res.code != cli.ExitAuth {
		t.Fatalf("unauth stream exit = %d, want %d; stderr = %s", res.code, cli.ExitAuth, res.stderr)
	}
	errObj := decodeStructuredError(t, res.stderr)
	if int(errObj["code"].(float64)) != cli.ExitAuth || int(errObj["status"].(float64)) != 401 || errObj["error"] == "" {
		t.Fatalf("unauth structured error = %v", errObj)
	}

	// HTTP 404 -> ExitNotFound 4.
	res = c.runAPI("article", "get", "999999")
	if res.code != cli.ExitNotFound {
		t.Fatalf("missing article exit = %d, want %d; stderr = %s", res.code, cli.ExitNotFound, res.stderr)
	}
	errObj = decodeStructuredError(t, res.stderr)
	if int(errObj["status"].(float64)) != 404 || int(errObj["code"].(float64)) != cli.ExitNotFound {
		t.Fatalf("notfound structured error = %v", errObj)
	}

	// HTTP 400 -> ExitUsage 2.
	res = c.runAPI("search", "rust", "--mode", "magic")
	if res.code != cli.ExitUsage {
		t.Fatalf("bad search mode exit = %d, want %d; stderr = %s", res.code, cli.ExitUsage, res.stderr)
	}
	errObj = decodeStructuredError(t, res.stderr)
	if int(errObj["status"].(float64)) != 400 || int(errObj["code"].(float64)) != cli.ExitUsage {
		t.Fatalf("bad request structured error = %v", errObj)
	}

	// HTTP 409 -> ExitUsage 2.
	feedID := seedCLIFeed(t, c.db, "Existing", "https://dup.example/feed.xml")
	_ = feedID
	res = c.runAPI("feeds", "add", "https://dup.example/feed.xml", "--title", "Dup")
	if res.code != cli.ExitUsage {
		t.Fatalf("conflict exit = %d, want %d; stderr = %s", res.code, cli.ExitUsage, res.stderr)
	}
	errObj = decodeStructuredError(t, res.stderr)
	if int(errObj["status"].(float64)) != 409 {
		t.Fatalf("conflict structured error = %v", errObj)
	}

	// Local usage errors exit 2 without an HTTP status.
	res = c.runAPI("search")
	if res.code != cli.ExitUsage {
		t.Fatalf("missing query exit = %d, want %d; stderr = %s", res.code, cli.ExitUsage, res.stderr)
	}
	errObj = decodeStructuredError(t, res.stderr)
	if _, ok := errObj["status"]; ok {
		t.Fatalf("local error should omit status: %v", errObj)
	}

	// Connection refused -> ExitUnreachable 5.
	res = c.run("--url", "http://127.0.0.1:1", "--token", c.token, "--timeout", "500ms", "health")
	if res.code != cli.ExitUnreachable {
		t.Fatalf("unreachable exit = %d, want %d; stderr = %s", res.code, cli.ExitUnreachable, res.stderr)
	}
	errObj = decodeStructuredError(t, res.stderr)
	if int(errObj["code"].(float64)) != cli.ExitUnreachable {
		t.Fatalf("unreachable structured error = %v", errObj)
	}

	// Timeout -> ExitUnreachable 5.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
	}))
	defer slow.Close()
	res = c.run("--url", slow.URL, "--token", c.token, "--timeout", "30ms", "health")
	if res.code != cli.ExitUnreachable {
		t.Fatalf("timeout exit = %d, want %d; stderr = %s", res.code, cli.ExitUnreachable, res.stderr)
	}

	// HTTP 500 -> ExitRuntime 1 using the real app with a closed database.
	app2 := newCLITest(t, false)
	app2.db.Close()
	res = app2.runAPI("feeds", "list")
	if res.code != cli.ExitRuntime {
		t.Fatalf("server error exit = %d, want %d; stderr = %s", res.code, cli.ExitRuntime, res.stderr)
	}
	errObj = decodeStructuredError(t, res.stderr)
	if int(errObj["status"].(float64)) != 500 || int(errObj["code"].(float64)) != cli.ExitRuntime {
		t.Fatalf("server error structured error = %v", errObj)
	}

	// Runtime error from an unreadable/malformed config file -> ExitRuntime 1.
	bad := newCLITest(t, false)
	if err := os.MkdirAll(filepath.Dir(bad.configPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad.configPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = bad.run("stream")
	if res.code != cli.ExitRuntime {
		t.Fatalf("bad config exit = %d, want %d; stderr = %s", res.code, cli.ExitRuntime, res.stderr)
	}
}

func TestCLIOutputFormattingCompactFieldsNDJSONAndTTY(t *testing.T) {
	c := newCLITest(t, true)
	feedID := seedCLIFeed(t, c.db, "Feed One", "https://fmt.example/feed.xml")
	now := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)
	smallHTML := "<p>short preview html</p>"
	articleID := seedCLIArticle(t, c.db, feedID, cliArticleSpec{
		Title:         "Rust ownership guide",
		ContentText:   "rust memory safety and lifetimes",
		ContentHTML:   smallHTML,
		ExtractedHTML: "<article><h1>Rust ownership guide</h1><p>lifetimes and borrow checking</p></article>",
		ExtractedText: "rust memory safety and lifetimes body text",
		PublishedAt:   now,
	})
	seedEmbedding(t, c.db, articleID, []float32{1, 0})

	// Auto-JSON when stdout is not a TTY, even without --json, and global flags work after the command.
	res := c.run("search", "rust", "--url", c.baseURL, "--token", c.token)
	if res.code != cli.ExitOK {
		t.Fatalf("search exit = %d, stderr = %s", res.code, res.stderr)
	}
	search := decodeJSONMap(t, res.stdout)
	items, ok := search["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("search items = %v", search["items"])
	}
	hit := items[0].(map[string]any)
	article := hit["article"].(map[string]any)
	if article["title"] != "Rust ownership guide" {
		t.Fatalf("search article = %v", article)
	}
	for _, omitted := range []string{"content_html", "extracted_html", "content_text", "extracted_text", "preview_html", "overview_html", "summary_html"} {
		if _, exists := article[omitted]; exists {
			t.Fatalf("compact search article leaked %q: %v", omitted, article)
		}
	}

	// --full keeps the bulky fields.
	res = c.runAPI("search", "rust", "--full")
	if res.code != cli.ExitOK {
		t.Fatalf("full search exit = %d, stderr = %s", res.code, res.stderr)
	}
	fullSearch := decodeJSONMap(t, res.stdout)
	fullArticle := fullSearch["items"].([]any)[0].(map[string]any)["article"].(map[string]any)
	if fullArticle["content_html"] == nil || fullArticle["extracted_html"] == nil {
		t.Fatalf("--full search article missing body fields: %v", fullArticle)
	}

	// Stream compact omits preview_html; --full includes it.
	res = c.runAPI("stream")
	if res.code != cli.ExitOK {
		t.Fatalf("stream exit = %d, stderr = %s", res.code, res.stderr)
	}
	streamPage := decodeJSONMap(t, res.stdout)
	streamItem := streamPage["items"].([]any)[0].(map[string]any)
	if _, exists := streamItem["preview_html"]; exists {
		t.Fatalf("compact stream leaked preview_html: %v", streamItem)
	}
	res = c.runAPI("stream", "--full")
	streamPage = decodeJSONMap(t, res.stdout)
	streamItem = streamPage["items"].([]any)[0].(map[string]any)
	if streamItem["preview_html"] != smallHTML {
		t.Fatalf("--full stream preview_html = %v, want %q", streamItem["preview_html"], smallHTML)
	}

	// --fields projects list items and preserves the envelope.
	res = c.runAPI("stream", "--fields", "id,headline,url")
	streamPage = decodeJSONMap(t, res.stdout)
	projected := streamPage["items"].([]any)[0].(map[string]any)
	if len(projected) != 3 || projected["id"] == nil || projected["headline"] != "Rust ownership guide" || projected["url"] == nil {
		t.Fatalf("--fields stream item = %v", projected)
	}
	if _, ok := streamPage["has_more"]; !ok {
		t.Fatalf("--fields dropped stream envelope: %v", streamPage)
	}

	// --fields projects top-level arrays.
	res = c.runAPI("feeds", "list", "--fields", "id,title,url")
	if res.code != cli.ExitOK {
		t.Fatalf("feeds fields exit = %d, stderr = %s", res.code, res.stderr)
	}
	feeds := decodeJSONArray(t, res.stdout)
	feed := feeds[0].(map[string]any)
	if len(feed) != 3 || feed["title"] != "Feed One" || feed["url"] != "https://fmt.example/feed.xml" {
		t.Fatalf("--fields feeds = %v", feed)
	}

	// --ndjson unwraps items and arrays.
	res = c.runAPI("feeds", "list", "--ndjson")
	if res.code != cli.ExitOK {
		t.Fatalf("feeds ndjson exit = %d, stderr = %s", res.code, res.stderr)
	}
	lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
	if len(lines) != 1 {
		t.Fatalf("feeds ndjson lines = %d: %q", len(lines), res.stdout)
	}
	if obj := decodeJSONMap(t, lines[0]); obj["title"] != "Feed One" {
		t.Fatalf("feeds ndjson obj = %v", obj)
	}
	res = c.runAPI("stream", "--ndjson", "--fields", "id,headline")
	lines = strings.Split(strings.TrimSpace(res.stdout), "\n")
	if len(lines) != 1 {
		t.Fatalf("stream ndjson lines = %d: %q", len(lines), res.stdout)
	}
	if obj := decodeJSONMap(t, lines[0]); len(obj) != 2 || obj["headline"] != "Rust ownership guide" {
		t.Fatalf("stream ndjson obj = %v", obj)
	}
	res = c.runAPI("health", "--ndjson")
	lines = strings.Split(strings.TrimSpace(res.stdout), "\n")
	if len(lines) != 1 || decodeJSONMap(t, lines[0])["status"] != "ok" {
		t.Fatalf("health ndjson = %q", res.stdout)
	}

	// article get defaults to full JSON even without --full on non-TTY.
	res = c.runAPI("article", "get", fmtInt(articleID))
	if res.code != cli.ExitOK {
		t.Fatalf("article get exit = %d, stderr = %s", res.code, res.stderr)
	}
	articleObj := decodeJSONMap(t, res.stdout)
	if articleObj["content_html"] != smallHTML || articleObj["extracted_text"] == nil {
		t.Fatalf("article get JSON not full: %v", articleObj)
	}
	res = c.runAPI("article", "get", fmtInt(articleID), "--fields", "id,title,url,published_at")
	projectedArticle := decodeJSONMap(t, res.stdout)
	if len(projectedArticle) != 4 || projectedArticle["title"] != "Rust ownership guide" {
		t.Fatalf("article get --fields = %v", projectedArticle)
	}

	// TTY human mode renders aligned text without JSON.
	c.tty = true
	res = c.runAPI("stream")
	if res.code != cli.ExitOK {
		t.Fatalf("tty stream exit = %d, stderr = %s", res.code, res.stderr)
	}
	if strings.HasPrefix(strings.TrimSpace(res.stdout), "{") {
		t.Fatalf("tty stream emitted JSON: %s", res.stdout)
	}
	if !strings.Contains(res.stdout, "Rust ownership guide") {
		t.Fatalf("tty stream missing headline: %s", res.stdout)
	}
	// On TTY, human errors are plain text, not JSON.
	res = c.run("--url", c.baseURL, "stream")
	if res.code != cli.ExitAuth {
		t.Fatalf("tty unauth exit = %d, want %d", res.code, cli.ExitAuth)
	}
	if strings.HasPrefix(strings.TrimSpace(res.stderr), "{") || !strings.Contains(strings.ToLower(res.stderr), "unauthorized") {
		t.Fatalf("tty error output = %q", res.stderr)
	}
	// Explicit --json overrides TTY.
	res = c.runAPI("stream", "--json")
	if res.code != cli.ExitOK || !strings.HasPrefix(strings.TrimSpace(res.stdout), "{") {
		t.Fatalf("--json on tty = code %d output %q", res.code, res.stdout)
	}
	c.tty = false
}

func fmtInt(v int64) string {
	return strconv.FormatInt(v, 10)
}

func TestCLISaveSavedLifecycleAndBatchStdin(t *testing.T) {
	c := newCLITest(t, false)

	// save with --html-file - reads stdin and never hangs on stdin otherwise.
	c.stdin = strings.NewReader("<html><body><article><h1>CLI Saved</h1><p>cli saved sentinel word</p></article></body></html>")
	c.stdinTTY = false
	res := c.runAPI("save", "https://cli.example/saved-page", "--title", "CLI Title", "--note", "cli note", "--tags", " alpha, beta ,alpha,", "--html-file", "-")
	if res.code != cli.ExitOK {
		t.Fatalf("save exit = %d, stderr = %s", res.code, res.stderr)
	}
	saveOut := decodeJSONMap(t, res.stdout)
	savedArticle := saveOut["article"].(map[string]any)
	savedID := int64(savedArticle["id"].(float64))
	if saveOut["created"] != true {
		t.Fatalf("save created = %v", saveOut["created"])
	}
	var sourceMeta string
	if err := c.db.QueryRow(c.ctx, `SELECT COALESCE(source_meta, '') FROM articles WHERE id = ?`, savedID).Scan(&sourceMeta); err != nil {
		t.Fatalf("query source_meta: %v", err)
	}
	var meta model.SavedMeta
	if err := json.Unmarshal([]byte(sourceMeta), &meta); err != nil {
		t.Fatalf("decode saved meta %q: %v", sourceMeta, err)
	}
	if meta.SavedVia != "cli" || meta.Note != "cli note" || len(meta.Tags) != 2 || meta.Tags[0] != "alpha" || meta.Tags[1] != "beta" {
		t.Fatalf("saved meta = %+v", meta)
	}

	// Missing --html-file must not read stdin.
	c.stdin = panicReader{}
	res = c.runAPI("save", "https://cli.example/no-stdin", "--title", "No Stdin", "--no-wait")
	if res.code != cli.ExitOK {
		t.Fatalf("save without stdin exit = %d, stderr = %s", res.code, res.stderr)
	}
	c.stdin = strings.NewReader("")
	secondID := int64(decodeJSONMap(t, res.stdout)["article"].(map[string]any)["id"].(float64))

	// saved list defaults to scope=saved.
	res = c.runAPI("saved")
	if res.code != cli.ExitOK {
		t.Fatalf("saved list exit = %d, stderr = %s", res.code, res.stderr)
	}
	savedList := decodeJSONMap(t, res.stdout)
	if len(savedList["items"].([]any)) < 2 {
		t.Fatalf("saved list items = %v", savedList["items"])
	}

	// saved update edits title and note.
	res = c.runAPI("saved", "update", fmtInt(savedID), "--title", "Updated CLI Title", "--note", "updated note")
	if res.code != cli.ExitOK {
		t.Fatalf("saved update exit = %d, stderr = %s", res.code, res.stderr)
	}
	updateOut := decodeJSONMap(t, res.stdout)
	updated := updateOut["article"].(map[string]any)
	if updated["title"] != "Updated CLI Title" || updated["note"] != "updated note" {
		t.Fatalf("saved update article = %v", updated)
	}

	// saved refetch fetches readable content from upstream.
	upstreamContent := "<html><body><article><h1>Refetched</h1><p>refetch sentinel alpha</p></article></body></html>"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(upstreamContent))
	}))
	defer upstream.Close()
	c.stdin = strings.NewReader("<html><body><article><p>initial fetched body</p></article></body></html>")
	res = c.runAPI("save", upstream.URL+"/page", "--title", "Refetch Target", "--html-file", "-")
	if res.code != cli.ExitOK {
		t.Fatalf("save refetch target exit = %d, stderr = %s", res.code, res.stderr)
	}
	refetchID := int64(decodeJSONMap(t, res.stdout)["article"].(map[string]any)["id"].(float64))
	res = c.runAPI("saved", "refetch", fmtInt(refetchID))
	if res.code != cli.ExitOK {
		t.Fatalf("saved refetch exit = %d, stderr = %s", res.code, res.stderr)
	}
	var extractedText string
	if err := c.db.QueryRow(c.ctx, `SELECT COALESCE(extracted_text, '') FROM articles WHERE id = ?`, refetchID).Scan(&extractedText); err != nil {
		t.Fatalf("query refetched text: %v", err)
	}
	if !strings.Contains(extractedText, "refetch sentinel alpha") {
		t.Fatalf("refetched extracted_text = %q", extractedText)
	}

	// saved archive accepts multiple args.
	res = c.runAPI("saved", "archive", fmtInt(savedID), fmtInt(secondID))
	if res.code != cli.ExitOK {
		t.Fatalf("saved archive exit = %d, stderr = %s", res.code, res.stderr)
	}
	var unreadCount int
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM articles WHERE id IN (?, ?) AND NOT is_read`, savedID, secondID).Scan(&unreadCount); err != nil {
		t.Fatal(err)
	}
	if unreadCount != 0 {
		t.Fatalf("archived saved articles still unread = %d", unreadCount)
	}

	// saved archive via piped stdin.
	pipedFeedID := seedCLIFeed(t, c.db, "Piped Feed", "https://piped.example/feed.xml")
	thirdID := seedCLIArticle(t, c.db, pipedFeedID, cliArticleSpec{Title: "Piped Saved", IsSaved: true, SourceMeta: `{"saved_via":"cli"}`})
	c.stdin = strings.NewReader(fmtInt(thirdID) + "\n")
	c.stdinTTY = false
	res = c.runAPI("saved", "archive", "-")
	if res.code != cli.ExitOK {
		t.Fatalf("saved archive stdin exit = %d, stderr = %s", res.code, res.stderr)
	}
	var isRead bool
	if err := c.db.QueryRow(c.ctx, `SELECT is_read FROM articles WHERE id = ?`, thirdID).Scan(&isRead); err != nil || !isRead {
		t.Fatalf("stdin archived article is_read = %v err = %v", isRead, err)
	}

	// No IDs from a TTY or empty stdin fails fast with exit 2.
	c.stdinTTY = true
	res = c.runAPI("article", "read")
	if res.code != cli.ExitUsage {
		t.Fatalf("batch no ids tty exit = %d, want %d; stderr = %s", res.code, cli.ExitUsage, res.stderr)
	}
	c.stdinTTY = false
	c.stdin = strings.NewReader("   \n")
	res = c.runAPI("article", "read")
	if res.code != cli.ExitUsage {
		t.Fatalf("batch empty stdin exit = %d, want %d; stderr = %s", res.code, cli.ExitUsage, res.stderr)
	}

	// saved delete --dry-run reports without deleting.
	res = c.runAPI("saved", "delete", fmtInt(savedID), "--dry-run")
	if res.code != cli.ExitOK {
		t.Fatalf("saved delete dry-run exit = %d, stderr = %s", res.code, res.stderr)
	}
	dry := decodeJSONMap(t, res.stdout)
	if dry["dry_run"] != true {
		t.Fatalf("delete dry-run output = %v", dry)
	}
	var exists int
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM articles WHERE id = ?`, savedID).Scan(&exists); err != nil || exists != 1 {
		t.Fatalf("dry-run deleted row: exists=%d err=%v", exists, err)
	}
	// Real delete removes the manual bookmark.
	res = c.runAPI("saved", "delete", fmtInt(savedID))
	if res.code != cli.ExitOK {
		t.Fatalf("saved delete exit = %d, stderr = %s", res.code, res.stderr)
	}
	if err := c.db.QueryRow(c.ctx, `SELECT count(*) FROM articles WHERE id = ?`, savedID).Scan(&exists); err != nil || exists != 0 {
		t.Fatalf("delete left row: exists=%d err=%v", exists, err)
	}
}
