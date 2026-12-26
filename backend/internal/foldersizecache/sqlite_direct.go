package foldersizecache

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/url"
	"slices"
	"strings"
	"time"
)

const sqliteLookupBatch = 250

var sqliteBatchSizes = [...]int{1, 16, 64, 128, sqliteLookupBatch}

type directSQLite struct {
	reader     *sql.DB
	generation string
	lookup     [len(sqliteBatchSizes)]*sql.Stmt
}

func (c *Cache) Direct() bool { return c.direct != nil }

func (c *Cache) openDirect(ctx context.Context, dsn url.URL) error {
	tx, err := c.sqlite.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT name FROM pragma_table_info('folder_sizes')")
	if err != nil {
		return err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			rows.Close()
			return err
		}
		columns[column] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, migration := range []struct{ column, definition string }{
		{"invalidated_at", "INTEGER NOT NULL DEFAULT 0"},
		{"limit_reached_at", "INTEGER NOT NULL DEFAULT 0"},
		{"scan_generation", "TEXT NOT NULL DEFAULT ''"},
	} {
		if !columns[migration.column] {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE folder_sizes ADD COLUMN "+migration.column+" "+migration.definition); err != nil {
				return err
			}
		}
	}
	if err := trimSQLite(ctx, tx, c.Policy, time.Now()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	// WAL lets listings continue on separate read connections during publication.
	dsn.RawQuery = "mode=ro&_pragma=busy_timeout(1000)"
	reader, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return err
	}
	reader.SetMaxOpenConns(4)
	direct := &directSQLite{reader: reader, generation: rand.Text()}
	for i, count := range sqliteBatchSizes {
		stmt, err := reader.PrepareContext(ctx, `SELECT path, size, calculated_at, directory_modified, incomplete, direct_bytes,
			verification_start, invalidated_at, limit_reached_at, scan_generation FROM folder_sizes WHERE calculated_at > ? AND path IN (`+lookupBindings(count)+")")
		if err != nil {
			reader.Close()
			return err
		}
		direct.lookup[i] = stmt
	}
	c.direct = direct
	return nil
}

func lookupBindings(count int) string {
	return strings.Repeat("?,", count-1) + "?"
}

// Lookup reads only the requested paths. Each request owns its result map.
func (c *Cache) Lookup(ctx context.Context, paths []string, now time.Time) (map[string]Entry, error) {
	result := make(map[string]Entry, len(paths))
	cutoff := now.Add(-c.Policy.RetainFor).UnixNano()
	for batch := range slices.Chunk(paths, sqliteLookupBatch) {
		i, _ := slices.BinarySearch(sqliteBatchSizes[:], len(batch))
		args := make([]any, 1+sqliteBatchSizes[i])
		args[0] = cutoff
		for j, path := range batch {
			args[j+1] = path
		}
		rows, err := c.direct.lookup[i].QueryContext(ctx, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path, generation string
			var calculated, modified, invalidated, limited int64
			var directBytes sql.NullInt64
			entry := Entry{Successful: true}
			if err := rows.Scan(&path, &entry.Size, &calculated, &modified, &entry.Incomplete, &directBytes, &entry.VerificationStart, &invalidated, &limited, &generation); err != nil {
				rows.Close()
				return nil, err
			}
			entry.CalculatedAt = time.Unix(0, calculated)
			entry.DirectBytes, entry.DirectBytesKnown = directBytes.Int64, directBytes.Valid
			if modified != 0 {
				entry.DirectoryModified = time.Unix(0, modified)
			}
			entry.Dirty = invalidated >= calculated
			entry.InvalidatedAt = invalidated
			entry.Restored = generation != c.direct.generation
			entry.CacheLimitReached = limited == calculated
			result[path] = entry
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (c *Cache) InvalidateDirect(ctx context.Context, paths []string, now time.Time) error {
	if len(paths) == 0 {
		return nil
	}
	tx, err := c.sqlite.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for batch := range slices.Chunk(paths, sqliteLookupBatch) {
		args := make([]any, 1+len(batch))
		args[0] = now.UnixNano()
		for i, path := range batch {
			args[i+1] = path
		}
		if _, err := tx.ExecContext(ctx, `UPDATE folder_sizes SET invalidated_at = max(invalidated_at, calculated_at, ?)
			WHERE path IN (`+lookupBindings(len(batch))+")", args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}
