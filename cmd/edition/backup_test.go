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

func TestRunBackupRejectsMissingSourceAndBacksUpExisting(t *testing.T) {
	dir := t.TempDir()
	missingSrc := filepath.Join(dir, "missing.db")
	dest := filepath.Join(dir, "out.db")

	t.Setenv("EDITION_DB_PATH", missingSrc)
	var stdout, stderr bytes.Buffer
	if code := runBackup([]string{dest}, &stdout, &stderr); code == 0 {
		t.Fatalf("expected non-zero exit for missing source DB, stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "does not exist") {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
	if _, err := os.Stat(missingSrc); !os.IsNotExist(err) {
		t.Fatalf("missing source DB should not be created, err=%v", err)
	}

	// Create a real DB and confirm backup succeeds without mutating source.
	realSrc := filepath.Join(dir, "real.db")
	ctx := context.Background()
	d, err := db.Open(ctx, realSrc)
	if err != nil {
		t.Fatalf("open real src: %v", err)
	}
	if err := db.Migrate(ctx, d); err != nil {
		d.Close()
		t.Fatalf("migrate real src: %v", err)
	}
	d.Close()

	t.Setenv("EDITION_DB_PATH", realSrc)
	stdout.Reset()
	stderr.Reset()
	if code := runBackup([]string{"--json", dest}, &stdout, &stderr); code != 0 {
		t.Fatalf("runBackup failed code=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"bytes":`) {
		t.Fatalf("expected JSON bytes field, got %q", stdout.String())
	}
}
