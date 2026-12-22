package foldersizecache

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
PRAGMA busy_timeout = 1000;

CREATE TABLE IF NOT EXISTS folder_sizes (
    path TEXT PRIMARY KEY,
    size INTEGER NOT NULL,
    calculated_at INTEGER NOT NULL,
    directory_modified INTEGER NOT NULL,
    incomplete INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS folder_sizes_age ON folder_sizes(calculated_at DESC, path DESC);
`

type Update struct {
	Path  string
	Entry Entry
}

// OpenSQLite hydrates the bounded in-memory index before the worker accepts requests.
// Reads and invalidations then use the same path as a memory-only cache.
func OpenSQLite(ctx context.Context, path string, policy Policy) (*Cache, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("folder-size database is not a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = file.Chmod(0o600)
	closeErr := file.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: abs}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	cache := New(policy)
	cache.sqlite = db
	cache.sqlitePath = abs
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize folder-size cache: %w", err)
	}
	if err := cache.restore(ctx, time.Now()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("restore folder-size cache: %w", err)
	}
	return cache, nil
}

func (c *Cache) restore(ctx context.Context, now time.Time) error {
	db := c.sqlite
	if err := trimSQLite(ctx, db, c.Policy, now); err != nil {
		return err
	}
	rows, err := db.QueryContext(ctx, `SELECT path, size, calculated_at, directory_modified, incomplete
		FROM folder_sizes ORDER BY calculated_at, path`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		var calculated, modified int64
		entry := Entry{Successful: true, Restored: true}
		if err := rows.Scan(&path, &entry.Size, &calculated, &modified, &entry.Incomplete); err != nil {
			return err
		}
		entry.CalculatedAt = time.Unix(0, calculated)
		if modified != 0 {
			entry.DirectoryModified = time.Unix(0, modified)
		}
		c.Set(path, entry)
	}
	return rows.Err()
}

func (c *Cache) Persistent() bool { return c.sqlite != nil }

func (c *Cache) Close() error {
	if c.sqlite == nil {
		return nil
	}
	return c.sqlite.Close()
}

// Persist commits one completed scan at a time. It never touches the in-memory index.
func (c *Cache) Persist(ctx context.Context, updates []Update) error {
	if c.sqlite == nil || len(updates) == 0 {
		return nil
	}
	tx, err := c.sqlite.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO folder_sizes (path, size, calculated_at, directory_modified, incomplete)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET size = excluded.size, calculated_at = excluded.calculated_at,
			directory_modified = excluded.directory_modified, incomplete = excluded.incomplete
		WHERE excluded.calculated_at >= folder_sizes.calculated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, update := range updates {
		entry := update.Entry
		var modified int64
		if !entry.DirectoryModified.IsZero() {
			modified = entry.DirectoryModified.UnixNano()
		}
		if _, err := stmt.ExecContext(ctx, update.Path, entry.Size, entry.CalculatedAt.UnixNano(), modified, entry.Incomplete); err != nil {
			return err
		}
	}
	if err := trimSQLite(ctx, tx, c.Policy, time.Now()); err != nil {
		return err
	}
	return tx.Commit()
}

func trimSQLite(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, policy Policy, now time.Time) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM folder_sizes WHERE calculated_at <= ?`, now.Add(-policy.RetainFor).UnixNano()); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM folder_sizes WHERE path IN (
		SELECT path FROM folder_sizes ORDER BY calculated_at DESC, path DESC LIMIT -1 OFFSET ?
	)`, policy.MaxEntries)
	return err
}
