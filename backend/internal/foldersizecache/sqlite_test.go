package foldersizecache

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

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
