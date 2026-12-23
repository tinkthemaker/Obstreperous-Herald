package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/obra/edition/internal/model"
)

func (r *commandRunner) runEditionLatest(flags *parsedFlags) error {
	if err := requireNoExtraPositionals(flags, 0); err != nil {
		return err
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	raw, err := client.do(r.ctx, http.MethodGet, "/api/editions/latest", nil, nil, "")
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}

func (r *commandRunner) runEdition(sub string, flags *parsedFlags) error {
	if sub == "" {
		sub = "latest"
	}
	switch sub {
	case "latest":
		return r.runEditionLatest(flags)
	case "list":
		if err := requireNoExtraPositionals(flags, 0); err != nil {
			return err
		}
		client, err := r.client()
		if err != nil {
			return err
		}
		raw, err := client.do(r.ctx, http.MethodGet, "/api/editions", nil, nil, "")
		if err != nil {
			return err
		}
		return r.emit(raw, true)
	case "show":
		id, err := positionalID(flags, 0, "edition id")
		if err != nil {
			return err
		}
		if err := requireNoExtraPositionals(flags, 1); err != nil {
			return err
		}
		client, err := r.client()
		if err != nil {
			return err
		}
		raw, err := client.do(r.ctx, http.MethodGet, "/api/editions/"+strconv.FormatInt(id, 10), nil, nil, "")
		if err != nil {
			return err
		}
		return r.emit(raw, true)
	case "refresh":
		if err := requireNoExtraPositionals(flags, 0); err != nil {
			return err
		}
		client, err := r.client()
		if err != nil {
			return err
		}
		raw, err := client.do(r.ctx, http.MethodPost, "/api/editions/refresh", nil, nil, "")
		if err != nil {
			return err
		}
		return r.emit(raw, true)
	default:
		return usageErrorf("unknown edition subcommand %q", sub)
	}
}

func (r *commandRunner) runStream(sub string, flags *parsedFlags) error {
	if sub == "mark-all-read" {
		return r.streamMarkAllRead(flags)
	}
	return r.streamPage(flags)
}

func (r *commandRunner) streamPage(flags *parsedFlags) error {
	if err := requireNoExtraPositionals(flags, 0); err != nil {
		return err
	}
	scope := strings.ToLower(strings.TrimSpace(flags.values["scope"]))
	if scope == "" {
		scope = "all"
	}
	switch scope {
	case "all", "topic", "feed", "saved", "social":
	default:
		return usageErrorf("invalid --scope %q", flags.values["scope"])
	}
	query := url.Values{}
	query.Set("scope", scope)
	if value, ok := flags.values["id"]; ok {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return usageErrorf("invalid --id %q", value)
		}
		query.Set("id", value)
	}
	for _, key := range []string{"filter", "sort", "q", "cursor"} {
		if value, ok := flags.values[key]; ok && value != "" {
			query.Set(key, value)
		}
	}
	if value, ok := flags.values["limit"]; ok {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return usageErrorf("invalid --limit %q", value)
		}
		query.Set("limit", value)
	}
	if (scope == "topic" || scope == "feed") && query.Get("id") == "" {
		return usageErrorf("--id is required for --scope %s", scope)
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	raw, err := client.do(r.ctx, http.MethodGet, "/api/stream", query, nil, "")
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}

func (r *commandRunner) streamMarkAllRead(flags *parsedFlags) error {
	if err := requireNoExtraPositionals(flags, 0); err != nil {
		return err
	}
	scope := strings.ToLower(strings.TrimSpace(flags.values["scope"]))
	if scope == "" {
		scope = "all"
	}
	switch scope {
	case "all", "topic", "feed", "social":
	default:
		return usageErrorf("invalid --scope %q for mark-all-read", flags.values["scope"])
	}
	var id int64
	if value, ok := flags.values["id"]; ok {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed <= 0 {
			return usageErrorf("invalid --id %q", value)
		}
		id = parsed
	}
	if (scope == "topic" || scope == "feed") && id <= 0 {
		return usageErrorf("--id is required for --scope %s", scope)
	}
	before := strings.TrimSpace(flags.values["before"])
	if before != "" {
		if _, err := time.Parse(time.RFC3339, before); err != nil {
			return usageErrorf("invalid --before %q: use RFC3339 such as 2026-12-19T00:00:00Z", before)
		}
	}
	all := flags.bools["all"]
	client, err := r.client()
	if err != nil {
		return err
	}
	if flags.bools["dry-run"] {
		raw, err := client.do(r.ctx, http.MethodGet, "/api/sidebar", nil, nil, "")
		if err != nil {
			return err
		}
		sidebar, err := decodeJSONPayload(raw)
		if err != nil {
			return err
		}
		report := map[string]any{
			"dry_run": true,
			"action":  "mark_all_read",
			"scope":   scope,
			"id":      id,
			"all":     all,
			"sidebar": sidebar,
		}
		if before != "" {
			report["before_timestamp"] = before
		}
		return r.emitValue(report, true)
	}
	body := map[string]any{
		"scope": scope,
		"id":    id,
		"all":   all,
	}
	if before != "" {
		body["before_timestamp"] = before
	}
	raw, err := client.doJSON(r.ctx, http.MethodPost, "/api/stream/mark-all-read", nil, body)
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}

func (r *commandRunner) runSearch(flags *parsedFlags) error {
	queryText := strings.TrimSpace(strings.Join(flags.positionals, " "))
	if queryText == "" {
		return usageErrorf("search requires a query argument")
	}
	query := url.Values{}
	query.Set("q", queryText)
	if value, ok := flags.values["mode"]; ok && value != "" {
		query.Set("mode", value)
	}
	if value, ok := flags.values["scope"]; ok && value != "" {
		query.Set("scope", value)
	}
	if value, ok := flags.values["filter"]; ok && value != "" {
		query.Set("filter", value)
	}
	if value, ok := flags.values["id"]; ok {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return usageErrorf("invalid --id %q", value)
		}
		query.Set("id", value)
	}
	if value, ok := flags.values["limit"]; ok {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 0 {
			return usageErrorf("invalid --limit %q", value)
		}
		query.Set("limit", value)
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	raw, err := client.do(r.ctx, http.MethodGet, "/api/search", query, nil, "")
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}

func (r *commandRunner) runArticle(sub string, flags *parsedFlags) error {
	switch sub {
	case "get":
		return r.articleGet(flags)
	case "read", "unread":
		return r.articleReadBatch(flags, sub == "read")
	case "save", "unsave":
		return r.articleSaveBatch(flags, sub == "save")
	default:
		return usageErrorf("unknown article subcommand %q", sub)
	}
}

func (r *commandRunner) articleGet(flags *parsedFlags) error {
	id, err := positionalID(flags, 0, "article id")
	if err != nil {
		return err
	}
	if err := requireNoExtraPositionals(flags, 1); err != nil {
		return err
	}
	format := strings.ToLower(strings.TrimSpace(flags.values["format"]))
	switch format {
	case "", "markdown", "text", "html", "json":
	default:
		return usageErrorf("invalid --format %q: use markdown, text, html, or json", flags.values["format"])
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	raw, err := client.do(r.ctx, http.MethodGet, "/api/articles/"+strconv.FormatInt(id, 10), nil, nil, "")
	if err != nil {
		return err
	}
	structured := r.globals.JSON || r.globals.NDJSON || !r.env.StdoutTTY()
	if format == "json" || (format == "" && structured) {
		return r.emit(raw, false)
	}
	if format == "" {
		format = "markdown"
	}
	var article model.Article
	if err := json.Unmarshal(raw, &article); err != nil {
		return fmt.Errorf("decode article response: %w", err)
	}
	switch format {
	case "markdown":
		_, err = fmt.Fprint(r.env.Stdout, renderArticleMarkdown(article))
	case "text":
		_, err = fmt.Fprint(r.env.Stdout, renderArticleText(article))
	case "html":
		_, err = fmt.Fprint(r.env.Stdout, renderArticleHTML(article))
	}
	return err
}

func (r *commandRunner) articleReadBatch(flags *parsedFlags, isRead bool) error {
	ids, err := collectIDs(r.env, flags)
	if err != nil {
		return err
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	if len(ids) == 1 {
		raw, err := client.doJSON(r.ctx, http.MethodPost, "/api/articles/"+strconv.FormatInt(ids[0], 10)+"/read", nil, map[string]any{
			"is_read": isRead,
		})
		if err != nil {
			return err
		}
		return r.emit(raw, true)
	}
	raw, err := client.doJSON(r.ctx, http.MethodPost, "/api/articles/read-bulk", nil, map[string]any{
		"article_ids": ids,
		"is_read":     isRead,
	})
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}

func (r *commandRunner) articleSaveBatch(flags *parsedFlags, isSaved bool) error {
	ids, err := collectIDs(r.env, flags)
	if err != nil {
		return err
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	results := make([]any, 0, len(ids))
	var singleRaw []byte
	for _, id := range ids {
		raw, err := client.doJSON(r.ctx, http.MethodPost, "/api/articles/"+strconv.FormatInt(id, 10)+"/save", nil, map[string]any{
			"is_saved": isSaved,
		})
		if err != nil {
			return err
		}
		if len(ids) == 1 {
			singleRaw = raw
			continue
		}
		payload, err := decodeJSONPayload(raw)
		if err != nil {
			return err
		}
		results = append(results, payload)
	}
	if len(ids) == 1 {
		return r.emit(singleRaw, true)
	}
	return r.emitValue(map[string]any{"results": results}, true)
}

func (r *commandRunner) runCluster(sub string, flags *parsedFlags) error {
	if sub != "read" && sub != "unread" {
		return usageErrorf("cluster requires a read or unread subcommand")
	}
	id, err := positionalID(flags, 0, "cluster id")
	if err != nil {
		return err
	}
	if err := requireNoExtraPositionals(flags, 1); err != nil {
		return err
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	raw, err := client.doJSON(r.ctx, http.MethodPost, "/api/clusters/"+strconv.FormatInt(id, 10)+"/read", nil, map[string]any{
		"is_read": sub == "read",
	})
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}

func (r *commandRunner) runFeedback(flags *parsedFlags) error {
	if len(flags.positionals) != 3 {
		return usageErrorf("feedback requires <article|cluster|topic> <id> <up|down|clear>")
	}
	target := strings.ToLower(strings.TrimSpace(flags.positionals[0]))
	switch target {
	case "article", "cluster", "topic":
	default:
		return usageErrorf("invalid feedback target %q: use article, cluster, or topic", flags.positionals[0])
	}
	id, err := strconv.ParseInt(flags.positionals[1], 10, 64)
	if err != nil || id <= 0 {
		return usageErrorf("invalid feedback id %q", flags.positionals[1])
	}
	action := strings.ToLower(strings.TrimSpace(flags.positionals[2]))
	var value int
	switch action {
	case "up":
		value = 1
	case "down":
		value = -1
	case "clear":
		value = 0
	default:
		return usageErrorf("invalid feedback action %q: use up, down, or clear", flags.positionals[2])
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	raw, err := client.doJSON(r.ctx, http.MethodPost, "/api/feedback", nil, map[string]any{
		"target_type": target,
		"target_id":   id,
		"value":       value,
	})
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}

func (r *commandRunner) runCoverage(sub string, flags *parsedFlags) error {
	if sub != "article" && sub != "cluster" {
		return usageErrorf("coverage requires an article or cluster subcommand")
	}
	id, err := positionalID(flags, 0, sub+" id")
	if err != nil {
		return err
	}
	if err := requireNoExtraPositionals(flags, 1); err != nil {
		return err
	}
	path := "/api/articles/" + strconv.FormatInt(id, 10) + "/previous-coverage"
	if sub == "cluster" {
		path = "/api/clusters/" + strconv.FormatInt(id, 10) + "/previous-coverage"
	}
	query := url.Values{}
	if flags.bools["refresh"] {
		query.Set("refresh", "1")
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	raw, err := client.do(r.ctx, http.MethodGet, path, query, nil, "")
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}

// compareTimeout outlasts the server's 3-minute limit for one comparison.
const compareTimeout = "200s"

func (r *commandRunner) runCompare(flags *parsedFlags) error {
	id, err := positionalID(flags, 0, "cluster id")
	if err != nil {
		return err
	}
	if err := requireNoExtraPositionals(flags, 1); err != nil {
		return err
	}
	method := http.MethodGet
	if flags.bools["generate"] {
		method = http.MethodPost
		if strings.TrimSpace(r.globals.Timeout) == "" {
			r.globals.Timeout = compareTimeout
		}
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	raw, err := client.do(r.ctx, method, "/api/clusters/"+strconv.FormatInt(id, 10)+"/comparison", nil, nil, "")
	if err != nil {
		return err
	}
	return r.emit(raw, true)
}
