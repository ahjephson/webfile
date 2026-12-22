package foldersizecache

import (
	"container/list"
	"context"
	"os"
	"strings"
	"time"
	"unsafe"
)

type Diagnostics struct {
	Backend              string `json:"backend"`
	SQLiteLookup         string `json:"sqlite_lookup,omitempty"`
	Entries              int    `json:"entries"`
	MaxEntries           int    `json:"max_entries"`
	StaleEntries         int    `json:"stale_entries"`
	RestoredEntries      int    `json:"restored_entries"`
	EstimatedMemoryBytes int64  `json:"estimated_memory_bytes"`
	FreshFor             string `json:"fresh_for"`
	RetainFor            string `json:"retain_for"`
}

// Diagnostics reports retained entries and staleness already known to the cache.
// The estimate covers records, strings and eviction nodes. Map allocation and
// allocator overhead vary at runtime and are excluded.
func (c *Cache) Diagnostics(now time.Time) Diagnostics {
	c.expire(now)
	result := Diagnostics{
		Backend: "memory", Entries: len(c.entries), MaxEntries: c.Policy.MaxEntries,
		FreshFor: durationLabel(c.Policy.FreshFor), RetainFor: durationLabel(c.Policy.RetainFor),
	}
	if c.Persistent() {
		result.Backend = "sqlite"
		result.SQLiteLookup = "preload"
	}
	const entryBytes = int64(unsafe.Sizeof(record{}) + unsafe.Sizeof(list.Element{}))
	for path, element := range c.entries {
		entry := element.Value.(*record).entry
		result.EstimatedMemoryBytes += entryBytes + int64(len(path)) + int64(len(entry.Error))
		if entry.Restored {
			result.RestoredEntries++
		}
		if entry.Successful && (entry.Dirty || entry.Restored || now.Sub(entry.CalculatedAt) >= c.Policy.FreshFor) {
			result.StaleEntries++
		}
	}
	return result
}

func (c *Cache) DirectDiagnostics(ctx context.Context, now time.Time) (Diagnostics, error) {
	result := Diagnostics{
		Backend: "sqlite", SQLiteLookup: "direct", MaxEntries: c.Policy.MaxEntries,
		FreshFor: durationLabel(c.Policy.FreshFor), RetainFor: durationLabel(c.Policy.RetainFor),
	}
	err := c.direct.reader.QueryRowContext(ctx, `SELECT count(*),
		coalesce(sum(scan_generation != ? OR calculated_at <= ? OR invalidated_at >= calculated_at), 0),
		coalesce(sum(scan_generation != ?), 0)
		FROM folder_sizes WHERE calculated_at > ?`,
		c.direct.generation, now.Add(-c.Policy.FreshFor).UnixNano(), c.direct.generation,
		now.Add(-c.Policy.RetainFor).UnixNano(),
	).Scan(&result.Entries, &result.StaleEntries, &result.RestoredEntries)
	return result, err
}

// SQLiteDiskBytes includes the database, WAL and shared-memory files when present.
func (c *Cache) SQLiteDiskBytes() *int64 {
	if !c.Persistent() {
		return nil
	}
	var size int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		file, err := os.Lstat(c.sqlitePath + suffix)
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		if err != nil || !file.Mode().IsRegular() {
			return nil
		}
		size += file.Size()
	}
	return &size
}

func durationLabel(value time.Duration) string {
	label := value.String()
	if value%time.Hour == 0 {
		return strings.TrimSuffix(label, "0m0s")
	}
	if value >= time.Minute && value%time.Minute == 0 {
		return strings.TrimSuffix(label, "0s")
	}
	return label
}
