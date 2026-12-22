package foldersizecache

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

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
