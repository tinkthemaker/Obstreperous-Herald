package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/obra/edition/internal/db"
)

func TestSourceGroupsCommand(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	t.Setenv("EDITION_DB_PATH", d.Path())
	text := strings.Repeat("alpha beta gamma delta epsilon zeta eta theta iota kappa ", 10)
	if _, err := d.Exec(ctx, `INSERT INTO story_clusters (id, headline, first_published_at, last_published_at) VALUES (1, 'Story', ?, ?)`, db.Now(), db.Now()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		feedID := insertFeed(t, ctx, d, "https://"+name+".example.com/feed", "Feed "+name)
		articleID := queryID(t, ctx, d, `SELECT COALESCE(max(id), 0) + 1 FROM articles`)
		if _, err := d.Exec(ctx, `INSERT INTO articles (id, feed_id, guid, url, title, content_html, content_text, published_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, articleID, feedID, name, "https://"+name+".example.com/story/1", "Title "+name,
			"<p>"+text+"</p>", text, db.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(ctx, `INSERT INTO story_cluster_articles (cluster_id, article_id) VALUES (1, ?)`, articleID); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "report.html")
	for _, tc := range []struct {
		args []string
		code int
	}{
		{nil, 2},
		{[]string{"--out", out, "extra"}, 2},
		{[]string{"--out", out, "--days", "0"}, 2},
		{[]string{"--out", filepath.Join(out, "missing", "report.html")}, 1},
		{[]string{"--out", out}, 0},
	} {
		var stdout, stderr bytes.Buffer
		if code := runCLI(append([]string{"source-groups"}, tc.args...), &stdout, &stderr); code != tc.code {
			t.Fatalf("source-groups %v = %d, want %d; stderr = %s", tc.args, code, tc.code, stderr.String())
		}
		if tc.code == 0 && !strings.Contains(stdout.String(), "Checked 1 stories: 1 merged pairs") {
			t.Errorf("stdout = %q", stdout.String())
		}
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), "Title one") || !strings.Contains(string(page), "Title two") {
		t.Error("report is missing the merged pair")
	}
}
