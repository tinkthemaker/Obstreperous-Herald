package db_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/obra/edition/internal/db"
)

func TestBackupToCreatesConsistentSnapshot(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	srcPath := filepath.Join(t.TempDir(), "src.db")
	src, err := db.Open(ctx, srcPath)
	if err != nil {
		t.Fatalf("open src: %v", err)
	}
	defer src.Close()
	if err := db.Migrate(ctx, src); err != nil {
		t.Fatalf("migrate src: %v", err)
	}
	feedID := insertFeed(t, ctx, src, "https://example.com/feed.xml", "Example")
	insertArticle(t, ctx, src, feedID, "g1", "Hello Backup", "2026-12-26T00:00:00Z")

	destPath := filepath.Join(t.TempDir(), "nested", "backup.db")
	size, err := src.BackupTo(ctx, destPath, false)
	if err != nil {
		t.Fatalf("BackupTo: %v", err)
	}
	if size <= 0 {
		t.Fatalf("backup size = %d, want > 0", size)
	}

	// Refuse overwrite when flag is false.
	if _, err := src.BackupTo(ctx, destPath, false); err == nil {
		t.Fatal("expected error when backup destination exists without overwrite")
	}

	// Allow overwrite when flag is true.
	insertArticle(t, ctx, src, feedID, "g2", "Second Article", "2026-12-26T01:00:00Z")
	if _, err := src.BackupTo(ctx, destPath, true); err != nil {
		t.Fatalf("BackupTo(overwrite=true): %v", err)
	}

	dst, err := db.Open(ctx, destPath)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer dst.Close()

	if got := queryString(t, ctx, dst, `PRAGMA integrity_check`); got != "ok" {
		t.Fatalf("integrity_check = %q, want ok", got)
	}
	if got := queryInt64(t, ctx, dst, `SELECT COUNT(*) FROM articles`); got != 2 {
		t.Fatalf("articles count = %d, want 2", got)
	}

	// Refuse overwriting the live database file itself.
	if _, err := src.BackupTo(ctx, srcPath, true); err == nil {
		t.Fatal("expected error when backing up onto the live database path")
	}

	// On Unix-like systems backups must be owner-only (0600).
	if runtime.GOOS != "windows" {
		info, err := os.Stat(destPath)
		if err != nil {
			t.Fatalf("stat backup: %v", err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("backup mode = %o, want 0600", mode)
		}
	}
}
