package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/obra/edition/internal/api"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

type comparisonTestLLM struct {
	err   error
	reply string
}

func (l *comparisonTestLLM) GenerateJSON(_ context.Context, _, _, _ string, out any) error {
	if l.err != nil {
		return l.err
	}
	return json.Unmarshal([]byte(l.reply), out)
}

func TestAPIGenerateComparison(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	llm := &comparisonTestLLM{}
	newApp := func(comparisons *service.ComparisonService) *apiTestApp {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(api.NewRouter(api.RouterDeps{
			Stream: service.NewStreamService(d), Comparisons: comparisons,
			AISettings: service.NewAISettingsService(d),
			SPAFS:      fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte(apiTestIndexHTML)}},
		}))
		t.Cleanup(server.Close)
		return &apiTestApp{db: d, server: server, client: &http.Client{Jar: jar}}
	}
	app := newApp(service.NewComparisonService(d).WithAI(service.ComparisonAI{LLM: llm, LLMModel: "m"}))

	now := db.FormatTime(time.Now())
	var cluster int64
	if err := d.WriteQueryRow(ctx, `INSERT INTO story_clusters (headline, first_published_at, last_published_at, independent_source_count)
		VALUES ('Story', ?, ?, 2) RETURNING id`, now, now).Scan(&cluster); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		var article int64
		if err := d.WriteQueryRow(ctx, `INSERT INTO feeds (url, title) VALUES (?, 'Feed') RETURNING id`,
			fmt.Sprintf("https://feed.example/%d", i)).Scan(&article); err != nil {
			t.Fatal(err)
		}
		if err := d.WriteQueryRow(ctx, `INSERT INTO articles (feed_id, guid, url, title, published_at)
			VALUES (?, 'g', 'https://a.example', 'Title', ?) RETURNING id`, article, now).Scan(&article); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(ctx, `INSERT INTO story_cluster_articles (cluster_id, article_id, source_group_id) VALUES (?, ?, ?)`,
			cluster, article, article); err != nil {
			t.Fatal(err)
		}
	}
	path := fmt.Sprintf("/api/clusters/%d/comparison", cluster)

	for _, tc := range []struct {
		err    error
		status int
		want   string
	}{
		{fmt.Errorf("HTTP 400: %w", model.ErrInputTooLong), http.StatusUnprocessableEntity, "Lower the comparison text limit in Settings."},
		{errors.New("provider said: secret detail"), http.StatusBadGateway, "did not return a usable comparison"},
		{fmt.Errorf("POST: %w", context.DeadlineExceeded), http.StatusGatewayTimeout, "took too long"},
	} {
		llm.err = tc.err
		resp := app.requestJSON(t, http.MethodPost, path, nil)
		requireNoStore(t, resp)
		if msg := decodeAPIError(t, resp, tc.status); !strings.Contains(msg, tc.want) || strings.Contains(msg, "secret") {
			t.Errorf("%v: error = %q, want %q", tc.err, msg, tc.want)
		}
	}

	llm.err = nil
	llm.reply = `{"single_source":[{"text":"Claim","evidence":[{"article_id":1,"quote":"this is not in the article"}]}]}`
	if msg := decodeAPIError(t, app.requestJSON(t, http.MethodPost, path, nil), http.StatusBadGateway); !strings.Contains(msg, "could be matched to the articles") {
		t.Errorf("unverified error = %q", msg)
	}

	llm.reply = `{"shared":[],"single_source":[],"conflicts":[]}`
	resp := app.requestJSON(t, http.MethodPost, path, nil)
	requireNoStore(t, resp)
	var comparison model.ClusterComparison
	decodeAPIResponse(t, resp, http.StatusOK, &comparison)
	if comparison.Status != "ready" || !comparison.AIAvailable || comparison.Comparison == nil {
		t.Errorf("comparison = %+v, want a ready one", comparison)
	}

	decodeAPIError(t, app.requestJSON(t, http.MethodPost, "/api/clusters/99999/comparison", nil), http.StatusNotFound)
	noAI := newApp(service.NewComparisonService(d))
	if msg := decodeAPIError(t, noAI.requestJSON(t, http.MethodPost, path, nil), http.StatusServiceUnavailable); !strings.Contains(msg, "AI is not set up") {
		t.Errorf("no AI error = %q", msg)
	}
}

func TestAPIAISettings(t *testing.T) {
	d := db.NewTestDB(t)
	server := httptest.NewServer(api.NewRouter(api.RouterDeps{
		Stream: service.NewStreamService(d), AISettings: service.NewAISettingsService(d),
		SPAFS: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte(apiTestIndexHTML)}},
	}))
	t.Cleanup(server.Close)
	app := &apiTestApp{db: d, server: server, client: server.Client()}

	var settings model.AISettings
	resp := app.request(t, http.MethodGet, "/api/settings/ai", "", nil)
	requireNoStore(t, resp)
	decodeAPIResponse(t, resp, http.StatusOK, &settings)
	if want := (model.AISettings{CheckSingleSource: true, ComparisonTextLimit: 32000}); settings != want {
		t.Errorf("defaults = %+v, want %+v", settings, want)
	}
	resp = app.requestJSON(t, http.MethodPut, "/api/settings/ai", map[string]any{"check_single_source": false})
	requireNoStore(t, resp)
	decodeAPIResponse(t, resp, http.StatusOK, &settings)
	if want := (model.AISettings{CheckSingleSource: false, ComparisonTextLimit: 32000}); settings != want {
		t.Errorf("updated = %+v, want %+v", settings, want)
	}
	decodeAPIError(t, app.requestJSON(t, http.MethodPut, "/api/settings/ai", map[string]any{"comparison_text_limit": 10}), http.StatusBadRequest)
}
