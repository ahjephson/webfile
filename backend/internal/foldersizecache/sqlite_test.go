package foldersizecache

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDirectInvalidationMarksAnEntryDirtyAfterTheClockMovesBack(t *testing.T) {
	policy := Policy{MaxEntries: 10, FreshFor: time.Hour, RetainFor: 24 * time.Hour, DirectSQLite: true}
	cache, err := OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "sizes.db"), policy)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	now := time.Now()
	if err := cache.Persist(t.Context(), []Update{{Path: "/tracked", Entry: Entry{
		Size: 42, CalculatedAt: now, Successful: true, DirectBytes: 7, DirectBytesKnown: true,
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := cache.InvalidateDirect(t.Context(), []string{"/tracked"}, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	entries, err := cache.Lookup(t.Context(), []string{"/tracked"}, now)
	entry := entries["/tracked"]
	if err != nil || !entry.Dirty || !entry.DirectBytesKnown || entry.DirectBytes != 7 {
		t.Fatalf("invalidated entry=%+v, err=%v", entry, err)
	}
}

func TestSQLiteTrimCountsLegacyRowsAndEvictsOnlyExcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sizes.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, err = db.Exec(`CREATE TABLE folder_sizes (
path TEXT PRIMARY KEY, size INTEGER NOT NULL, calculated_at INTEGER NOT NULL,
directory_modified INTEGER NOT NULL, incomplete INTEGER NOT NULL
) WITHOUT ROWID;
INSERT INTO folder_sizes VALUES ('/a', 1, ?, 0, 0), ('/b', 2, ?, 0, 0), ('/expired', 3, ?, 0, 0)`,
		now.Add(-time.Hour).UnixNano(), now.UnixNano(), now.Add(-48*time.Hour).UnixNano())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	cache, err := OpenSQLite(ctx, path, Policy{MaxEntries: 2, FreshFor: time.Hour, RetainFor: 24 * time.Hour, DirectSQLite: true})
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	for _, updates := range [][]Update{
		{{Path: "/b", Entry: Entry{Size: 20, CalculatedAt: now}}},
		{{Path: "/c", Entry: Entry{Size: 30, CalculatedAt: now.Add(time.Second)}}},
		{{Path: "/stale", Entry: Entry{Size: 99, CalculatedAt: now.Add(-2 * time.Hour)}}},
	} {
		if err := cache.Persist(ctx, updates); err != nil {
			t.Fatal(err)
		}
	}
	result, err := cache.Lookup(ctx, []string{"/a", "/b", "/c", "/expired", "/stale"}, now)
	if err != nil || len(result) != 2 || result["/b"].Size != 20 || result["/c"].Size != 30 {
		t.Fatalf("cached=%+v, err=%v", result, err)
	}
	var total int
	if err := cache.sqlite.QueryRow("SELECT total FROM folder_size_count").Scan(&total); err != nil || total != 2 {
		t.Fatalf("total=%d, err=%v", total, err)
	}
}

func TestDirectSQLiteReadsExistingRowsInBatchesWithoutPreloading(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "folder-sizes.db")
	policy := Policy{MaxEntries: 300, FreshFor: time.Hour, RetainFor: 24 * time.Hour}
	preload, err := OpenSQLite(ctx, path, policy)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	var paths []string
	var updates []Update
	for i := 0; i < 270; i++ {
		key := fmt.Sprintf("/folder/%03d", i)
		paths = append(paths, key)
		updates = append(updates, Update{Path: key, Entry: Entry{Size: int64(i), CalculatedAt: old}})
	}
	if err := preload.Persist(ctx, updates); err != nil {
		t.Fatal(err)
	}
	if err := preload.Close(); err != nil {
		t.Fatal(err)
	}

	policy.DirectSQLite = true
	direct, err := OpenSQLite(ctx, path, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = direct.Close() })
	totals, err := direct.Lookup(ctx, append(paths, "/missing"), time.Now())
	if err != nil || !direct.Direct() || len(direct.entries) != 0 || len(totals) != len(paths) {
		t.Fatalf("direct lookup results=%d, retained memory entries=%d, error=%v", len(totals), len(direct.entries), err)
	}
	for i, key := range paths {
		if entry := totals[key]; !entry.Successful || !entry.Restored || entry.Size != int64(i) {
			t.Fatalf("restored %s: %+v", key, entry)
		}
	}
	key := paths[260]
	if err := direct.InvalidateDirect(ctx, []string{key}, time.Now()); err != nil {
		t.Fatal(err)
	}
	totals, err = direct.Lookup(ctx, []string{key}, time.Now())
	if err != nil || !totals[key].Dirty {
		t.Fatalf("expected invalidation: %+v, %v", totals[key], err)
	}
	newest := time.Now()
	updates = []Update{{Path: key, Entry: Entry{Size: 999, CalculatedAt: newest, CacheLimitReached: true}}}
	if err := direct.Persist(ctx, updates); err != nil {
		t.Fatal(err)
	}
	if err := direct.Persist(ctx, []Update{{Path: key, Entry: Entry{Size: 1, CalculatedAt: time.Now()}, NotAfter: old}}); err != nil {
		t.Fatal(err)
	}
	totals, err = direct.Lookup(ctx, []string{key}, time.Now())
	if entry := totals[key]; err != nil || entry.Restored || entry.Dirty || !entry.CacheLimitReached || entry.Size != 999 {
		t.Fatalf("expected newest fresh total: %+v, %v", entry, err)
	}
	tx, err := direct.sqlite.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE folder_sizes SET size = 1 WHERE path = ?", key); err != nil {
		t.Fatal(err)
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	totals, err = direct.Lookup(readCtx, paths, time.Now())
	cancel()
	if err != nil || totals[key].Size != 999 {
		t.Fatalf("listing should read committed totals during a write: %+v, %v", totals[key], err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	diagnostics, err := direct.DirectDiagnostics(ctx, time.Now())
	if err != nil || diagnostics.SQLiteLookup != "direct" || diagnostics.Entries != 270 || diagnostics.RestoredEntries != 269 {
		t.Fatalf("unexpected diagnostics: %+v, %v", diagnostics, err)
	}
	totals, err = direct.Lookup(ctx, paths, newest.Add(policy.RetainFor))
	if err != nil || len(totals) != 0 {
		t.Fatalf("expired rows were returned: %d, %v", len(totals), err)
	}
	if err := direct.Close(); err != nil {
		t.Fatal(err)
	}
	policy.DirectSQLite = false
	preload, err = OpenSQLite(ctx, path, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = preload.Close() })
	if entry, ok := preload.Get(key, time.Now()); !ok || !entry.Restored || entry.Size != 999 {
		t.Fatalf("switching back to preload lost the SQLite total: %+v", entry)
	}
}

func TestSQLiteRestoresRetainedEntriesAndKeepsNewestScan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "folder-sizes.db")
	policy := Policy{MaxEntries: 2, FreshFor: time.Minute, RetainFor: time.Hour}
	cache, err := OpenSQLite(t.Context(), path, policy)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	older := now.Add(-time.Minute)
	updates := []Update{
		{Path: "/expired", Entry: Entry{Size: 1, CalculatedAt: now.Add(-2 * time.Hour)}},
		{Path: "/evicted", Entry: Entry{Size: 2, CalculatedAt: now.Add(-2 * time.Minute)}},
		{Path: "/keep", Entry: Entry{Size: 3, CalculatedAt: older, DirectoryModified: older, Incomplete: true}},
		{Path: "/newest", Entry: Entry{Size: 4, CalculatedAt: now}},
	}
	if err := cache.Persist(t.Context(), updates); err != nil {
		t.Fatal(err)
	}
	if err := cache.Persist(t.Context(), []Update{{Path: "/newest", Entry: Entry{Size: 5, CalculatedAt: older}}}); err != nil {
		t.Fatal(err)
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("database should be private: %v, %v", info, err)
	}

	restored, err := OpenSQLite(t.Context(), path, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	diagnostics := restored.Diagnostics(now)
	if diagnostics.Backend != "sqlite" || diagnostics.RestoredEntries != 2 || diagnostics.StaleEntries != 2 {
		t.Fatalf("unexpected restored diagnostics: %+v", diagnostics)
	}
	if bytes := restored.SQLiteDiskBytes(); bytes == nil || *bytes < info.Size() {
		t.Fatalf("expected on-disk usage to include the %d-byte database, got %v", info.Size(), bytes)
	}
	entry, ok := restored.Get("/keep", now)
	if !ok || !entry.Successful || !entry.Restored || !entry.Incomplete || entry.Size != 3 ||
		!entry.CalculatedAt.Equal(older) || !entry.DirectoryModified.Equal(older) {
		t.Fatalf("bad restored entry: %+v", entry)
	}
	if entry, ok := restored.Get("/newest", now); !ok || !entry.Restored || entry.Size != 4 {
		t.Fatalf("an older scan replaced the latest size: %+v", entry)
	}
	for _, path := range []string{"/expired", "/evicted"} {
		if _, ok := restored.Get(path, now); ok {
			t.Fatalf("%s should have been removed", path)
		}
	}
}
