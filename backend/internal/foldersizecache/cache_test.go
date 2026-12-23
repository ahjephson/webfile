package foldersizecache

import (
	"testing"
	"time"
)

func TestOutOfOrderCheckpointDoesNotEvictNewerTotals(t *testing.T) {
	now := time.Now()
	cache := New(Policy{MaxEntries: 2, FreshFor: time.Hour, RetainFor: 2 * time.Hour})
	cache.Set("newest", Entry{CalculatedAt: now})
	cache.Set("checkpoint", Entry{CalculatedAt: now.Add(-time.Hour)})
	cache.Set("recent", Entry{CalculatedAt: now.Add(-time.Minute)})
	if _, ok := cache.Get("checkpoint", now); ok {
		t.Fatal("the oldest checkpoint should have been evicted")
	}
	if _, ok := cache.Get("newest", now); !ok {
		t.Fatal("a checkpoint evicted a newer total")
	}
}

func TestCacheRetainsStaleTotalsAndEvictsOldest(t *testing.T) {
	now := time.Now()
	cache := New(Policy{MaxEntries: 2, FreshFor: time.Minute, RetainFor: time.Hour})
	cache.Set("/a", Entry{Size: 15, CalculatedAt: now, Successful: true})
	cache.Set("/b", Entry{Size: 20, CalculatedAt: now.Add(time.Minute), Successful: true})
	cache.Invalidate("/a")
	if entry, ok := cache.Get("/a", now.Add(2*time.Minute)); !ok || !entry.Dirty || entry.Size != 15 {
		t.Fatalf("invalidation should preserve the total: %+v", entry)
	}
	if !cache.RecordRefreshFailure("/a", "failed", now.Add(2*time.Minute)) {
		t.Fatal("a failed refresh should keep the successful cached result")
	}
	cache.Set("/c", Entry{Size: 25, CalculatedAt: now.Add(3 * time.Minute), Successful: true})
	if _, ok := cache.Get("/a", now.Add(4*time.Minute)); ok {
		t.Fatal("a failed refresh should not extend the result's retention")
	}
	if _, ok := cache.Get("/b", now.Add(time.Hour+time.Minute)); ok {
		t.Fatal("an entry survived its retention deadline")
	}
	if _, ok := cache.Get("/c", now.Add(time.Hour+time.Minute)); !ok {
		t.Fatal("eviction removed an unexpired entry within the count limit")
	}
}
