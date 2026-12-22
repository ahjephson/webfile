package foldersizecache

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func BenchmarkSQLiteFolderLookup(b *testing.B) {
	policy, err := DefaultOptions().Policy()
	if err != nil {
		b.Fatal(err)
	}
	path := filepath.Join(b.TempDir(), "folder-sizes.db")
	cache, err := OpenSQLite(b.Context(), path, policy)
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now()
	updates := make([]Update, policy.MaxEntries)
	for i := range updates {
		updates[i] = Update{Path: fmt.Sprintf("/srv/files/%s/%05d", strings.Repeat("album/", 14), i), Entry: Entry{
			Size: 123, CalculatedAt: now, DirectoryModified: now, Successful: true,
		}}
	}
	if err := cache.Persist(b.Context(), updates); err != nil {
		b.Fatal(err)
	}
	if err := cache.Close(); err != nil {
		b.Fatal(err)
	}
	restored, err := OpenSQLite(b.Context(), path, policy)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = restored.Close() })
	b.Run("restored_index", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			if entry, ok := restored.Get(updates[i%len(updates)].Path, now); !ok || entry.Size != 123 {
				b.Fatal("missing restored entry")
			}
		}
	})
	b.Run("sqlite_primary_key", func(b *testing.B) {
		stmt, err := restored.sqlite.PrepareContext(b.Context(), `SELECT size FROM folder_sizes WHERE path = ?`)
		if err != nil {
			b.Fatal(err)
		}
		defer stmt.Close()
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			var size int64
			if err := stmt.QueryRowContext(b.Context(), updates[i%len(updates)].Path).Scan(&size); err != nil || size != 123 {
				b.Fatalf("indexed SQLite lookup: size %d, %v", size, err)
			}
		}
	})
	b.Run("open_and_restore_10000", func(b *testing.B) {
		for b.Loop() {
			cache, err := OpenSQLite(b.Context(), path, policy)
			if err != nil {
				b.Fatal(err)
			}
			if err := cache.Close(); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkCacheRetainedHeap includes the map, eviction order, records and owned path strings.
// Run with -benchtime=1x -count=5 to compare independent heap samples.
func BenchmarkCacheRetainedHeap(b *testing.B) {
	policy, err := DefaultOptions().Policy()
	if err != nil {
		b.Fatal(err)
	}
	for _, count := range []int{256, policy.MaxEntries} {
		for _, pathBytes := range []int{64, 256, 1024} {
			b.Run(fmt.Sprintf("entries=%d/path=%d", count, pathBytes), func(b *testing.B) {
				policy := policy
				policy.MaxEntries = count
				prefix := "/" + strings.Repeat("a", pathBytes-9)
				stamp := time.Now()
				var retained int64
				for i := 0; i < b.N; i++ {
					runtime.GC()
					var before, after runtime.MemStats
					runtime.ReadMemStats(&before)
					cache := New(policy)
					for j := 0; j < count; j++ {
						path := fmt.Sprintf("%s%08d", prefix, j)
						cache.Set(path, Entry{Size: 123, CalculatedAt: stamp, DirectoryModified: stamp, Successful: true})
					}
					runtime.GC()
					runtime.ReadMemStats(&after)
					runtime.KeepAlive(cache)
					retained += int64(after.HeapAlloc) - int64(before.HeapAlloc)
				}
				b.ReportMetric(float64(retained)/float64(b.N*count), "retained-B/entry")
			})
		}
	}
}
