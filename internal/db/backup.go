package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// BackupTo writes an atomic, compacted, consistent online SQLite snapshot of
// the database to destPath using VACUUM INTO. When overwrite is false, an
// existing file at destPath causes an error. Backing up onto the live database
// file itself is always refused.
func (d *DB) BackupTo(ctx context.Context, destPath string, overwrite bool) (int64, error) {
	destPath = strings.TrimSpace(destPath)
	if destPath == "" {
		return 0, errors.New("db: backup destination path is required")
	}
	if d.path == ":memory:" {
		return 0, errors.New("db: cannot back up an in-memory database")
	}
	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return 0, fmt.Errorf("db: resolve backup path: %w", err)
	}
	livePath, err := d.mainDatabasePath(ctx)
	if err != nil {
		return 0, err
	}
	if livePath != "" && sameDatabaseFile(livePath, absDest) {
		return 0, fmt.Errorf("db: refusing to overwrite live database %q", destPath)
	}
	if info, err := os.Stat(absDest); err == nil {
		if info.IsDir() {
			return 0, fmt.Errorf("db: backup destination %q is a directory", destPath)
		}
		if !overwrite {
			return 0, fmt.Errorf("db: backup destination %q already exists (pass --overwrite to replace)", destPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("db: stat backup destination: %w", err)
	}

	dir := filepath.Dir(absDest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, fmt.Errorf("db: create backup directory %q: %w", dir, err)
	}

	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return 0, fmt.Errorf("db: generate temp filename: %w", err)
	}
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%s", filepath.Base(absDest), hex.EncodeToString(rnd[:])))
	_ = os.Remove(tmpPath)
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := d.writeDB.ExecContext(ctx, `VACUUM INTO ?`, tmpPath); err != nil {
		return 0, fmt.Errorf("db: vacuum backup: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return 0, fmt.Errorf("db: restrict backup permissions: %w", err)
	}

	info, err := os.Stat(tmpPath)
	if err != nil {
		return 0, fmt.Errorf("db: stat backup temp file: %w", err)
	}
	if overwrite && runtime.GOOS == "windows" {
		if err := os.Remove(absDest); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("db: replace existing backup: %w", err)
		}
	}
	if err := os.Rename(tmpPath, absDest); err != nil {
		return 0, fmt.Errorf("db: finalize backup %q: %w", destPath, err)
	}
	tmpPath = ""
	return info.Size(), nil
}

func (d *DB) mainDatabasePath(ctx context.Context) (string, error) {
	rows, err := d.writeDB.QueryContext(ctx, `PRAGMA database_list`)
	if err != nil {
		return "", fmt.Errorf("db: inspect database_list: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return "", fmt.Errorf("db: scan database_list: %w", err)
		}
		if name == "main" {
			return file, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("db: iterate database_list: %w", err)
	}
	return "", nil
}

func sameDatabaseFile(livePath, destPath string) bool {
	liveAbs, err := filepath.Abs(livePath)
	if err != nil {
		liveAbs = livePath
	}
	destAbs, err := filepath.Abs(destPath)
	if err != nil {
		destAbs = destPath
	}
	if liveEval, err := filepath.EvalSymlinks(liveAbs); err == nil {
		liveAbs = liveEval
	}
	if destEval, err := filepath.EvalSymlinks(destAbs); err == nil {
		destAbs = destEval
	} else if parentEval, perr := filepath.EvalSymlinks(filepath.Dir(destAbs)); perr == nil {
		destAbs = filepath.Join(parentEval, filepath.Base(destAbs))
	}
	if runtime.GOOS == "windows" {
		if strings.EqualFold(filepath.Clean(liveAbs), filepath.Clean(destAbs)) {
			return true
		}
	} else if filepath.Clean(liveAbs) == filepath.Clean(destAbs) {
		return true
	}
	if liveInfo, err1 := os.Stat(liveAbs); err1 == nil {
		if destInfo, err2 := os.Stat(destAbs); err2 == nil {
			return os.SameFile(liveInfo, destInfo)
		}
	}
	return false
}
