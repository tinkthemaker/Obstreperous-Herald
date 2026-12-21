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
