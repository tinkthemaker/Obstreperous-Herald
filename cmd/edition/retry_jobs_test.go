package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/jobs"
)

func TestRetryJobsCommand(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	t.Setenv("EDITION_DB_PATH", d.Path())
	t.Setenv("LUNAROUTE_API_KEY", "test")
	for _, kind := range []string{jobs.KindStoryCluster, jobs.KindTopicAssign} {
		if _, err := d.Exec(ctx, `INSERT INTO jobs (kind, payload, status, attempts) VALUES (?, '{"article_id":1}', 'failed', 5)`, kind); err != nil {
			t.Fatal(err)
		}
	}
	run := func(wantCode int, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := runCLI(append([]string{"retry-jobs"}, args...), &stdout, &stderr); code != wantCode {
			t.Fatalf("retry-jobs %v = %d, want %d; stderr = %s", args, code, wantCode, stderr.String())
		}
		return stdout.String()
	}
	pending := func(want int64) {
		t.Helper()
		if got := queryID(t, ctx, d, `SELECT count(*) FROM jobs WHERE status = 'pending'`); got != want {
			t.Fatalf("pending jobs = %d, want %d", got, want)
		}
	}

	if out := run(0, "--dry-run"); !strings.Contains(out, "Would retry 2 failed jobs") ||
		!strings.Contains(out, "story_cluster: 1") || !strings.Contains(out, "topic_assign: 1") {
		t.Fatalf("dry run output = %q", out)
	}
	pending(0)
	if out := run(0, "--kind", jobs.KindStoryCluster); !strings.Contains(out, "Retrying 1 failed job") {
		t.Fatalf("--kind output = %q", out)
	}
	pending(1)
	run(0)
	pending(2)
	if out := run(0); !strings.Contains(out, "No failed jobs") {
		t.Fatalf("empty output = %q", out)
	}
	run(2, "extra")
}

// A feed-only server finishes AI jobs without doing them, so retrying them
// there would lose the work for good.
func TestRetryJobsLeavesAIJobsWithoutAI(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	t.Setenv("EDITION_DB_PATH", d.Path())
	t.Setenv("LUNAROUTE_API_KEY", "")
	for _, kind := range []string{jobs.KindStoryCluster, jobs.KindHydrate} {
		if _, err := d.Exec(ctx, `INSERT INTO jobs (kind, payload, status) VALUES (?, '{"article_id":1}', 'failed')`, kind); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"retry-jobs"}, &stdout, &stderr); code != 0 {
		t.Fatalf("retry-jobs = %d; stderr = %s", code, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, "hydrate: 1") || strings.Contains(out, "story_cluster") || !strings.Contains(out, "AI is not configured") {
		t.Fatalf("output = %q", out)
	}
	if got := queryID(t, ctx, d, `SELECT count(*) FROM jobs WHERE status = 'failed' AND kind = 'story_cluster'`); got != 1 {
		t.Fatalf("failed story_cluster jobs = %d, want it left for later", got)
	}
}
