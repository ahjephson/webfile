package foldersizecache

import (
	"testing"
	"time"
)

func TestDiagnosticsReportRetainedEntriesAndKnownStaleness(t *testing.T) {
	policy := Policy{MaxEntries: 10, FreshFor: time.Hour, RetainFor: 24 * time.Hour}
	cache := New(policy)
	now := time.Now()
	cache.Set("/expired", Entry{Successful: true, CalculatedAt: now.Add(-policy.RetainFor)})
	cache.Set("/aged", Entry{Successful: true, CalculatedAt: now.Add(-policy.FreshFor)})
	cache.Set("/dirty", Entry{Successful: true, CalculatedAt: now, Dirty: true})
	cache.Set("/fresh", Entry{Successful: true, CalculatedAt: now})

	got := cache.Diagnostics(now)
	if got.Backend != "memory" || got.Entries != 3 || got.StaleEntries != 2 || got.RestoredEntries != 0 ||
		got.MaxEntries != 10 || got.EstimatedMemoryBytes <= 0 || got.FreshFor != "1h" || got.RetainFor != "24h" {
		t.Fatalf("unexpected diagnostics: %+v", got)
	}
	if cache.SQLiteDiskBytes() != nil {
		t.Fatal("memory backend reported a database size")
	}
}
