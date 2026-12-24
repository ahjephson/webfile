package foldersizecache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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
    incomplete INTEGER NOT NULL,
    direct_bytes INTEGER
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS folder_sizes_age ON folder_sizes(calculated_at DESC, path DESC);
CREATE TABLE IF NOT EXISTS folder_size_count (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    total INTEGER NOT NULL
);
INSERT INTO folder_size_count (id, total)
SELECT 1, (SELECT count(*) FROM folder_sizes)
WHERE NOT EXISTS (SELECT 1 FROM folder_size_count WHERE id = 1)
ON CONFLICT(id) DO NOTHING;
CREATE TRIGGER IF NOT EXISTS folder_sizes_count_insert AFTER INSERT ON folder_sizes
BEGIN
    UPDATE folder_size_count SET total = total + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS folder_sizes_count_delete AFTER DELETE ON folder_sizes
BEGIN
    UPDATE folder_size_count SET total = total - 1 WHERE id = 1;
END;
`

type Update struct {
	Path     string
	Entry    Entry
	NotAfter time.Time
}

// OpenSQLite opens the persistent cache and optionally hydrates its in-memory index.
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
	if policy.DirectSQLite {
		dsn.RawQuery = "_txlock=immediate"
	}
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
	var hasDirectBytes bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pragma_table_info('folder_sizes') WHERE name='direct_bytes')").Scan(&hasDirectBytes)
	if err == nil && !hasDirectBytes {
		_, err = db.ExecContext(ctx, "ALTER TABLE folder_sizes ADD COLUMN direct_bytes INTEGER")
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate folder-size subtotals: %w", err)
	}
	if policy.DirectSQLite {
		if err := cache.openDirect(ctx, dsn); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open direct folder-size cache: %w", err)
		}
		return cache, nil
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
	rows, err := db.QueryContext(ctx, `SELECT path, size, calculated_at, directory_modified, incomplete, direct_bytes
		FROM folder_sizes ORDER BY calculated_at, path`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		var calculated, modified int64
		var directBytes sql.NullInt64
		entry := Entry{Successful: true, Restored: true}
		if err := rows.Scan(&path, &entry.Size, &calculated, &modified, &entry.Incomplete, &directBytes); err != nil {
			return err
		}
		entry.CalculatedAt = time.Unix(0, calculated)
		entry.DirectBytes, entry.DirectBytesKnown = directBytes.Int64, directBytes.Valid
		if modified != 0 {
			entry.DirectoryModified = time.Unix(0, modified)
		}
		c.Set(path, entry)
	}
	return rows.Err()
}

func (c *Cache) Persistent() bool { return c.sqlite != nil }

// SavedBranches returns a bounded set of existing descendant candidates using
// the path index. It leaves the rest of the subtree for the incremental walk.
func (c *Cache) SavedBranches(ctx context.Context, root string, now time.Time, limit int) ([]string, error) {
	if c.sqlite == nil {
		return nil, nil
	}
	reader := c.sqlite
	if c.direct != nil {
		reader = c.direct.reader
	}
	base := strings.TrimSuffix(root, "/")
	rows, err := reader.QueryContext(ctx, `SELECT path FROM folder_sizes
		WHERE path > ? AND path < ? AND calculated_at > ? ORDER BY path DESC LIMIT ?`,
		base+"/", base+"0", now.Add(-c.Policy.RetainFor).UnixNano(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var branches []string
	for rows.Next() {
		var candidate string
		if err := rows.Scan(&candidate); err != nil {
			return nil, err
		}
		branches = append(branches, candidate)
	}
	return branches, rows.Err()
}

func (c *Cache) Close() error {
	if c.sqlite == nil {
		return nil
	}
	if c.direct != nil {
		return errors.Join(c.direct.reader.Close(), c.sqlite.Close())
	}
	return c.sqlite.Close()
}

// Persist commits a batch of completed folder totals without changing the in-memory index.
func (c *Cache) Persist(ctx context.Context, updates []Update) error {
	if c.sqlite == nil || len(updates) == 0 {
		return nil
	}
	tx, err := c.sqlite.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	upsert := `INSERT INTO folder_sizes (path, size, calculated_at, directory_modified, incomplete, direct_bytes)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET size = excluded.size, calculated_at = excluded.calculated_at,
			directory_modified = excluded.directory_modified, incomplete = excluded.incomplete, direct_bytes = excluded.direct_bytes
		WHERE excluded.calculated_at >= folder_sizes.calculated_at`
	if c.Direct() {
		upsert = `INSERT INTO folder_sizes (path, size, calculated_at, directory_modified, incomplete, direct_bytes, limit_reached_at, scan_generation)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(path) DO UPDATE SET size = excluded.size, calculated_at = excluded.calculated_at,
				directory_modified = excluded.directory_modified, incomplete = excluded.incomplete, direct_bytes = excluded.direct_bytes,
				limit_reached_at = excluded.limit_reached_at, scan_generation = excluded.scan_generation
			WHERE excluded.calculated_at >= folder_sizes.calculated_at
				AND (? IS NULL OR folder_sizes.calculated_at <= ?)`
	}
	stmt, err := tx.PrepareContext(ctx, upsert)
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
		directBytes := sql.NullInt64{Int64: entry.DirectBytes, Valid: entry.DirectBytesKnown}
		args := []any{update.Path, entry.Size, entry.CalculatedAt.UnixNano(), modified, entry.Incomplete, directBytes}
		if c.Direct() {
			var limited int64
			if entry.CacheLimitReached {
				limited = entry.CalculatedAt.UnixNano()
			}
			var notAfter any
			if !update.NotAfter.IsZero() {
				notAfter = update.NotAfter.UnixNano()
			}
			args = append(args, limited, c.direct.generation, notAfter, notAfter)
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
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
		SELECT path FROM folder_sizes ORDER BY calculated_at, path
		LIMIT (SELECT max(total - ?, 0) FROM folder_size_count WHERE id = 1)
	)`, policy.MaxEntries)
	return err
}
