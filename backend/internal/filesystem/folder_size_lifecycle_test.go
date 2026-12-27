package filesystem

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/foldersizecache"
)

func TestManualFolderSizeReportsCacheWritesThatFailed(t *testing.T) {
	t.Parallel()
	for _, direct := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct=%t", direct), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "tree", "child"), 0700); err != nil {
				t.Fatal(err)
			}
			resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			policy, _ := foldersizecache.DefaultOptions().Policy()
			policy.DirectSQLite = direct
			path := filepath.Join(t.TempDir(), "sizes.db")
			cache, err := foldersizecache.OpenSQLite(ctx, path, policy)
			if err != nil {
				t.Fatal(err)
			}
			service := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
			defer service.Close()
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TRIGGER block_cache_insert BEFORE INSERT ON folder_sizes
				BEGIN SELECT RAISE(ABORT, 'private trigger detail'); END`); err != nil {
				t.Fatal(err)
			}
			details, err := service.CalculateFolderSizes(ctx, "/Files/tree", "manual")
			if direct && (err == nil || !strings.Contains(clienterror.Diagnostic(err), "Could not save the calculated total")) ||
				!direct && (err != nil || !strings.Contains(details.ScanReport.CacheWarning, "available in memory")) {
				t.Fatalf("details=%+v, error=%v", details, err)
			}
			if reason := details.ScanReport.CacheWarning + clienterror.Diagnostic(err); !strings.Contains(reason, "SQLite error code") || strings.Contains(reason, "private trigger detail") {
				t.Fatalf("missing or unsafe SQLite reason: %q", reason)
			}
		})
	}
}

func TestFolderSizeContinuesPastInaccessibleChildren(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged user to enforce directory permissions")
	}
	s, root := testService(t)
	folder := filepath.Join(root, "folder")
	blocked := filepath.Join(folder, "b-blocked")
	if err := os.MkdirAll(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"a-before": "abc", "b-blocked/hidden": "excluded", "z-after": "defgh"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	sizes, err := s.scanFolderSizes(context.Background(), folder, true, nil, nil, nil, nil)
	if size := sizes[folder]; err != nil || size.Size != 8 || !size.Incomplete {
		t.Fatalf("size = %+v, error = %v; want 8 and incomplete", size, err)
	}
	if _, cached := sizes[blocked]; cached {
		t.Fatal("unreadable child should not have a cached total")
	}
	details := waitForFolderSize(t, s, "/Files/folder", 8)
	if !details.SizeIncomplete || details.SizeError != "" || details.SizeCalculatedAt == nil {
		t.Fatalf("partial size not marked correctly: %+v", details)
	}
	entries, err := s.List(context.Background(), "/Files")
	if err != nil || len(entries) != 1 || !entries[0].SizeIncomplete || entries[0].Size != 8 || entries[0].SizeStatus != "ready" {
		t.Fatalf("cached listing = %+v, error = %v", entries, err)
	}
	if _, err := s.scanFolderSizes(context.Background(), blocked, true, nil, nil, nil, nil); err == nil {
		t.Fatalf("unreadable scan root should fail: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.scanFolderSizes(ctx, folder, true, nil, nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled scan should fail: %v", err)
	}
	if err := os.Chmod(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	s.InvalidateFolderSizes("/Files/folder")
	if details := waitForFolderSize(t, s, "/Files/folder", 16); details.SizeIncomplete {
		t.Fatalf("recovered scan still marked incomplete: %+v", details)
	}
}

func TestFolderSizeRejectsSubstitutedParentSymlink(t *testing.T) {
	t.Parallel()
	s, root := testService(t)
	parent := filepath.Join(root, "parent")
	folder := filepath.Join(parent, "folder")
	outside := t.TempDir()
	for _, path := range []string{folder, filepath.Join(outside, "folder")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "file"), []byte("secret"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(parent, parent+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, parent); err != nil {
		t.Fatal(err)
	}
	if sizes, err := s.scanFolderSizes(context.Background(), folder, true, nil, nil, nil, nil); len(sizes) != 0 || err == nil {
		t.Fatalf("substituted parent scan = %+v, %v; want unavailable without outside sizes", sizes, err)
	}
}

func TestCancelledFolderSizeRequestsLeaveNoQueuedScans(t *testing.T) {
	t.Parallel()
	service, root := testService(t)
	service.folderSizeSlots <- struct{}{}
	service.folderSizeSlots <- struct{}{}
	defer func() { <-service.folderSizeSlots; <-service.folderSizeSlots }()
	for index := 0; index < 40; index++ {
		name := fmt.Sprintf("folder-%d", index)
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		_, err := service.DetailsWithFolderSize(ctx, "/Files/"+name, true)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(time.Second)
	for {
		service.folderSizeMu.Lock()
		pending := len(service.folderSizePending)
		service.folderSizeMu.Unlock()
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d abandoned scans remain queued", pending)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestFolderSizeLeasesKeepOtherViewersAliveAndBoundTheQueue(t *testing.T) {
	t.Parallel()
	service, root := testService(t)
	service.folderSizeSlots <- struct{}{}
	service.folderSizeSlots <- struct{}{}
	defer func() { <-service.folderSizeSlots; <-service.folderSizeSlots }()
	if err := os.Mkdir(filepath.Join(root, "shared"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := service.DetailsWithFolderSizeOptions(ctx, "/Files/shared", FolderSizeOptions{Refresh: true, Lease: "first"}); err != nil {
		t.Fatal(err)
	}
	service.folderSizeMu.Lock()
	automatic := service.folderSizePending[filepath.Join(root, "shared")]
	service.folderSizeMu.Unlock()
	if _, err := service.DetailsWithFolderSizeOptions(ctx, "/Files/shared", FolderSizeOptions{Refresh: true, Lease: "second", cacheDescendants: true}); err != nil {
		t.Fatal(err)
	}
	cancel() // Finishing the short HTTP request must not cancel a leased scan.
	service.folderSizeMu.Lock()
	job := service.folderSizePending[filepath.Join(root, "shared")]
	alive := job != nil && job != automatic && job.cacheDescendants && job.ctx.Err() == nil &&
		len(job.leases) == 2 && job.leases["second"].cacheDescendants
	service.folderSizeMu.Unlock()
	if !alive || automatic.ctx.Err() != context.Canceled {
		t.Fatal("the manual scan should replace the automatic scan and retain both leases")
	}
	service.CancelFolderSizeLease("first")
	if job.ctx.Err() != nil {
		t.Fatal("the remaining manual lease should keep the replacement scan alive")
	}
	for index := 0; index < 40; index++ {
		name := fmt.Sprintf("queued-%d", index)
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		_, _ = service.DetailsWithFolderSizeOptions(context.Background(), "/Files/"+name, FolderSizeOptions{Refresh: true, Lease: name})
	}
	service.folderSizeMu.Lock()
	count := len(service.folderSizePending)
	service.folderSizeMu.Unlock()
	if count > maxFolderSizeJobs {
		t.Fatalf("unbounded queue: %d", count)
	}
	service.Close() // Shutdown cancels queued work even though both IO slots are occupied.
}

func TestFolderSizesCarryScanTimeAndInvalidateAfterNestedWrites(t *testing.T) {
	t.Parallel()
	s, root := testService(t)
	if err := os.MkdirAll(filepath.Join(root, "parent", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "parent", "nested", "file.txt")
	if err := os.WriteFile(file, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	ready := waitForFolderSize(t, s, "/Files/parent", 3)
	if ready.SizeCalculatedAt == nil || ready.SizeCalculatedAt.Before(before) {
		t.Fatalf("missing scan time: %#v", ready)
	}
	unchanged, err := s.DetailsWithFolderSize(context.Background(), "/Files/parent", false)
	if err != nil || unchanged.SizeRefreshing || unchanged.SizeCalculatedAt == nil || !unchanged.SizeCalculatedAt.Equal(*ready.SizeCalculatedAt) {
		t.Fatalf("unchanged folder was scanned again: %#v, %v", unchanged, err)
	}
	listed, err := s.List(context.Background(), "/Files")
	if err != nil || len(listed) != 1 || listed[0].SizeCalculatedAt == nil || !listed[0].SizeCalculatedAt.Equal(*ready.SizeCalculatedAt) {
		t.Fatalf("listing lost timestamp: %#v, %v", listed, err)
	}
	if _, err := s.WriteText(context.Background(), "/Files/parent/nested/file.txt", []byte("updated content"), "", false); err != nil {
		t.Fatal(err)
	}
	listed, err = s.List(context.Background(), "/Files")
	if err != nil || len(listed) != 1 || listed[0].Size != 3 || listed[0].SizeStaleReason != "changed" || listed[0].SizeRefreshing {
		t.Fatalf("nested write should mark the cached ancestor stale without starting a scan: %#v, %v", listed, err)
	}
	updated := waitForFolderSize(t, s, "/Files/parent", 15)
	if updated.SizeCalculatedAt == nil || !updated.SizeCalculatedAt.After(*ready.SizeCalculatedAt) {
		t.Fatalf("scan time did not advance: %#v", updated)
	}
	// External edits to existing descendants do not change the parent's mtime.
	// Age should mark the existing total stale even when directory metadata is unchanged.
	s.folderSizeMu.Lock()
	cache, _ := s.folderSizeCache.Get(filepath.Join(root, "parent"), time.Now())
	cache.CalculatedAt = time.Now().Add(-s.folderSizeCache.Policy.FreshFor)
	s.folderSizeCache.Set(filepath.Join(root, "parent"), cache)
	s.folderSizeMu.Unlock()
	if err := os.WriteFile(file, []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	listed, err = s.List(context.Background(), "/Files")
	if err != nil || len(listed) != 1 || listed[0].Size != 15 || listed[0].SizeStaleReason != "age" || listed[0].SizeRefreshing {
		t.Fatalf("age should flag the cached total without starting a scan: %#v, %v", listed, err)
	}
	waitForFolderSize(t, s, "/Files/parent", 8)
	waitForFolderSize(t, s, "/Files", 8)
	s.InvalidateFolderSizes("/Files")
	s.folderSizeMu.Lock()
	cache, _ = s.folderSizeCache.Get(root, time.Now())
	s.folderSizeMu.Unlock()
	if !cache.Dirty {
		t.Fatal("configured root size was not invalidated")
	}
}

func TestManualFolderSizeScanCachesDescendantTotals(t *testing.T) {
	t.Parallel()
	s, root := testService(t)
	for _, dir := range []string{"parent/child/deep", "parent/empty"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"parent/top": "abc", "parent/child/direct": "12", "parent/child/deep/file": "34567"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	parentPath := filepath.Join(root, "parent")
	candidates, err := s.scanFolderSizes(ctx, parentPath, false, nil, nil, nil, nil)
	if err != nil || len(candidates) != 1 || candidates[parentPath].Size != 10 {
		t.Fatalf("automatic scan should collect only the complete root total: %+v, %v", candidates, err)
	}
	waitForFolderSize(t, s, "/Files/parent", 10)
	listed, err := s.List(ctx, "/Files/parent")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range listed {
		if entry.IsDir && entry.SizeStatus != "" {
			t.Fatalf("automatic scan cached a child: %+v", entry)
		}
	}
	parent, err := s.CalculateFolderSizes(ctx, "/Files/parent", "manual-task")
	if err != nil {
		t.Fatal(err)
	}
	if parent.Size != 10 || parent.SizeCalculatedAt == nil {
		t.Fatalf("manual scan has an unexpected total: %+v", parent)
	}
	for path, want := range map[string]int64{"child": 7, "child/deep": 5, "empty": 0} {
		details, err := s.DetailsWithFolderSize(ctx, "/Files/parent/"+path, false)
		if err != nil || details.SizeStatus != "ready" || details.SizeRefreshing || details.Size != want ||
			details.SizeCalculatedAt == nil || !details.SizeCalculatedAt.Equal(*parent.SizeCalculatedAt) {
			t.Fatalf("expected cached size %d for %s, got %+v: %v", want, path, details, err)
		}
	}
}

func TestFirstFolderSizeFailureRetriesAfterBackoff(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"memory", "direct"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "folder")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "file"), []byte("data"), 0600); err != nil {
				t.Fatal(err)
			}
			resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			policy, _ := foldersizecache.DefaultOptions().Policy()
			cache := foldersizecache.New(policy)
			if backend == "direct" {
				policy.DirectSQLite = true
				cache, err = foldersizecache.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "sizes.db"), policy)
				if err != nil {
					t.Fatal(err)
				}
			}
			s := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
			t.Cleanup(s.Close)
			failures := cache
			if cache.Direct() {
				failures = s.folderSizeFailures
			}
			now := time.Now()
			failed := foldersizecache.Entry{CalculatedAt: now.Add(-time.Minute), RetryAfter: now.Add(time.Minute), Error: "temporarily unavailable"}
			failures.Set(dir, failed)
			details, err := s.DetailsWithFolderSize(t.Context(), "/Files/folder", false)
			if err != nil || details.SizeStatus != "error" || details.SizeRefreshing ||
				details.SizeRetryAt == nil || !details.SizeRetryAt.Equal(failed.RetryAfter) {
				t.Fatalf("expected failure during backoff: %+v, %v", details, err)
			}
			failed.RetryAfter = now.Add(-time.Second)
			s.folderSizeMu.Lock()
			failures.Set(dir, failed)
			s.folderSizeMu.Unlock()
			recovered := waitForFolderSize(t, s, "/Files/folder", 4)
			if recovered.SizeRetryAt != nil || recovered.SizeError != "" {
				t.Fatalf("successful retry retained the failure: %+v", recovered)
			}
		})
	}
}

func TestManualFolderSizeScanPrefersImmediateChildrenWhenCacheIsFull(t *testing.T) {
	t.Parallel()
	s, root := testService(t)
	s.folderSizeCache.Policy.MaxEntries = 3
	for name, content := range map[string]string{
		"a/nested/deeper/file": "abc",
		"a/nested/file":        "de",
		"z/file":               "f",
	} {
		path := filepath.Join(root, "parent", name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	parent, err := s.CalculateFolderSizes(ctx, "/Files/parent", "bounded-manual-task")
	if err != nil || parent.Size != 6 || parent.SizeIncomplete || !parent.SizeCacheLimitReached {
		t.Fatalf("expected full total and cache limit indication: %+v, %v", parent, err)
	}
	listed, err := s.List(ctx, "/Files/parent")
	if err != nil || len(listed) != 2 || listed[0].Name != "a" || listed[0].Size != 5 ||
		listed[0].SizeStatus != "ready" || listed[1].Name != "z" || listed[1].Size != 1 || listed[1].SizeStatus != "ready" {
		t.Fatalf("expected both immediate children to have cached totals: %+v, %v", listed, err)
	}
	nested, err := s.List(ctx, "/Files/parent/a")
	if err != nil || len(nested) != 1 || nested[0].Name != "nested" || nested[0].SizeStatus != "" {
		t.Fatalf("expected the deeper folder to remain uncached: %+v, %v", nested, err)
	}
}

func TestManualFolderSizeCheckpointsSurviveInterruption(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"memory", "preload", "direct"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			parent := filepath.Join(root, "parent")
			first := filepath.Join(parent, "a-complete")
			second := filepath.Join(parent, "b-complete")
			remaining := filepath.Join(parent, "z-remaining")
			for path, content := range map[string]string{first: "done", second: "also done", remaining: "not reached"} {
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "file"), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			policy, _ := foldersizecache.DefaultOptions().Policy()
			policy.DirectSQLite = backend == "direct"
			database := filepath.Join(t.TempDir(), "sizes.db")
			cache := foldersizecache.New(policy)
			if backend != "memory" {
				cache, err = foldersizecache.OpenSQLite(t.Context(), database, policy)
				if err != nil {
					t.Fatal(err)
				}
			}
			s := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
			t.Cleanup(s.Close)
			ctx, cancel := context.WithCancel(t.Context())
			checkpointCtx, stopCheckpoints := context.WithCancel(t.Context())
			defer stopCheckpoints()
			started := time.Now()
			job := &folderSizeJob{ctx: ctx, cancel: cancel, checkpointCtx: checkpointCtx, stopCheckpoints: stopCheckpoints, cacheDescendants: true, leases: map[string]folderSizeLease{
				"manual": {until: started.Add(time.Minute), cacheDescendants: true},
			}}
			s.folderSizePending[parent] = job
			checkpoint, flush := s.folderSizeCheckpoints(parent, job, started)
			scanDone := make(chan struct{})
			scanErr := make(chan error, 1)
			go func() {
				defer close(scanDone)
				_, err := s.scanFolderSizes(ctx, parent, true, func(path string, entry foldersizecache.Entry) {
					checkpoint(path, entry)
					if path == second {
						<-ctx.Done()
					}
				}, nil, nil, nil)
				flush()
				scanErr <- err
			}()
			defer func() { cancel(); <-scanDone }()

			deadline := time.Now().Add(3 * time.Second)
			for {
				listing, err := s.List(t.Context(), "/Files/parent")
				if err != nil || len(listing) != 3 {
					t.Fatalf("unexpected listing while scan is running: %+v, %v", listing, err)
				}
				if listing[2].SizeStatus == "ready" {
					t.Fatal("published an unfinished folder")
				}
				if listing[0].SizeStatus == "ready" && listing[0].Size == 4 &&
					listing[1].SizeStatus == "ready" && listing[1].Size == 9 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("completed subtree did not appear before the scan finished")
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
			if err := <-scanErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("expected an interrupted scan, got %v", err)
			}
			if backend != "memory" {
				restored, err := foldersizecache.OpenSQLite(t.Context(), database, policy)
				if err != nil {
					t.Fatal(err)
				}
				defer restored.Close()
				now := time.Now()
				paths := []string{first, second, remaining, parent}
				entries := make(map[string]foldersizecache.Entry)
				if restored.Direct() {
					entries, err = restored.Lookup(t.Context(), paths, now)
					if err != nil {
						t.Fatal(err)
					}
				} else {
					for _, path := range paths {
						if entry, ok := restored.Get(path, now); ok {
							entries[path] = entry
						}
					}
				}
				if len(entries) != 2 || entries[first].Size != 4 || !entries[first].Restored ||
					entries[second].Size != 9 || !entries[second].Restored {
					t.Fatalf("expected only the completed subtrees after reopening SQLite: %+v", entries)
				}
			}
		})
	}
}

func TestBufferedFolderSizeCheckpointsDistinguishCancellationFromInvalidation(t *testing.T) {
	t.Parallel()
	for _, invalidate := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalidate=%t", invalidate), func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "parent")
			first, buffered := filepath.Join(parent, "first"), filepath.Join(parent, "buffered")
			for _, dir := range []string{first, buffered} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			policy, _ := foldersizecache.DefaultOptions().Policy()
			policy.DirectSQLite = true
			cache, err := foldersizecache.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "sizes.db"), policy)
			if err != nil {
				t.Fatal(err)
			}
			s := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
			defer s.Close()
			scanCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checkpointCtx, stop := context.WithCancel(s.folderSizeContext)
			defer stop()
			now := time.Now()
			job := &folderSizeJob{ctx: scanCtx, cancel: cancel, cacheDescendants: true, checkpointCtx: checkpointCtx, stopCheckpoints: stop,
				leases: map[string]folderSizeLease{"manual": {until: now.Add(time.Minute), cacheDescendants: true}}}
			s.folderSizeMu.Lock()
			s.folderSizePending[parent] = job
			s.folderSizeMu.Unlock()
			checkpoint, finish := s.folderSizeCheckpoints(parent, job, now)
			checkpoint(first, foldersizecache.Entry{Size: 4})
			checkpoint(buffered, foldersizecache.Entry{Size: 8})
			if invalidate {
				s.InvalidateFolderSizes("/Files/parent/buffered")
			} else {
				s.CancelFolderSizeLease("manual")
			}
			finish()
			totals, err := cache.Lookup(t.Context(), []string{parent, buffered}, time.Now())
			_, rootSaved := totals[parent]
			partial, saved := totals[buffered]
			if err != nil || rootSaved {
				t.Fatalf("totals=%+v, err=%v", totals, err)
			}
			if invalidate {
				if saved && !partial.Dirty {
					t.Fatalf("invalidation left a fresh checkpoint: %+v", partial)
				}
			} else if !saved || partial.Size != 8 {
				t.Fatalf("cancellation dropped a completed checkpoint: %+v", totals)
			}
		})
	}
}

func TestCancelledPreloadCheckpointCannotPublishAfterChildInvalidation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent, child := filepath.Join(root, "parent"), filepath.Join(root, "parent", "child")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
	if err != nil {
		t.Fatal(err)
	}
	policy, _ := foldersizecache.DefaultOptions().Policy()
	database := filepath.Join(t.TempDir(), "sizes.db")
	cache, err := foldersizecache.OpenSQLite(t.Context(), database, policy)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
	t.Cleanup(s.Close)
	scanCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checkpointCtx, stop := context.WithCancel(s.folderSizeContext)
	defer stop()
	now := time.Now()
	job := &folderSizeJob{ctx: scanCtx, cancel: cancel, cacheDescendants: true, checkpointCtx: checkpointCtx, stopCheckpoints: stop,
		leases: map[string]folderSizeLease{"manual": {until: now.Add(time.Minute), cacheDescendants: true}}}
	s.folderSizeMu.Lock()
	s.folderSizePending[parent] = job
	s.folderSizeMu.Unlock()
	s.CancelFolderSizeLease("manual")
	s.InvalidateFolderSizes("/Files/parent/child")
	// The writer may receive the already-buffered batch after both requests.
	s.publishFolderSizeCheckpoints(parent, job, now, []foldersizecache.Update{
		{Path: child, Entry: foldersizecache.Entry{Size: 8, CalculatedAt: now, Successful: true}},
	})
	if _, ok := cache.Get(child, time.Now()); ok {
		t.Fatal("invalidated checkpoint appeared in the memory index")
	}
	reopened, err := foldersizecache.OpenSQLite(t.Context(), database, policy)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, ok := reopened.Get(child, time.Now()); ok {
		t.Fatal("invalidated checkpoint was written to SQLite")
	}
}

func TestListingMarksCachedFoldersStaleAfterExternalChange(t *testing.T) {
	t.Parallel()
	s, root := testService(t)
	folder := filepath.Join(root, "folder")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "old"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	waitForFolderSize(t, s, "/Files/folder", 3)
	if err := os.WriteFile(filepath.Join(folder, "new"), []byte("new file"), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := s.List(context.Background(), "/Files")
	if err != nil || len(entries) != 1 || entries[0].Size != 3 || entries[0].SizeStaleReason != "changed" || entries[0].SizeRefreshing {
		t.Fatalf("listing did not retain the stale size: %#v, %v", entries, err)
	}
	waitForFolderSize(t, s, "/Files/folder", 11)
}

func TestSQLiteFolderSizesAreStaleAfterRestartUntilRecalculated(t *testing.T) {
	t.Parallel()
	t.Run("preload", func(t *testing.T) { testSQLiteFolderSizesAfterRestart(t, false) })
	t.Run("direct", func(t *testing.T) { testSQLiteFolderSizesAfterRestart(t, true) })
}

func testSQLiteFolderSizesAfterRestart(t *testing.T, direct bool) {
	t.Helper()
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	file := filepath.Join(root, "parent", "child", "file.txt")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(t.TempDir(), "folder-sizes.db")
	policy, _ := foldersizecache.DefaultOptions().Policy()
	policy.DirectSQLite = direct
	start := func() *Service {
		t.Helper()
		resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
		if err != nil {
			t.Fatal(err)
		}
		cache, err := foldersizecache.OpenSQLite(ctx, database, policy)
		if err != nil {
			t.Fatal(err)
		}
		return NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
	}

	first := start()
	_, err := first.CalculateFolderSizes(ctx, "/Files/parent", "first")
	first.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := start()
	t.Cleanup(second.Close)
	entries, err := second.List(ctx, "/Files/parent")
	if err != nil || len(entries) != 1 || entries[0].Size != 3 || entries[0].SizeStaleReason != "restored" || entries[0].SizeRefreshing {
		t.Fatalf("expected a stale child total without a scan: %+v, %v", entries, err)
	}
	result, err := second.CalculateFolderSizes(ctx, "/Files/parent", "recalculate")
	if err != nil || result.Size != 7 || result.SizeStaleReason != "" {
		t.Fatalf("expected a fresh parent total: %+v, %v", result, err)
	}
	entries, err = second.List(ctx, "/Files/parent")
	if err != nil || len(entries) != 1 || entries[0].Size != 7 || entries[0].SizeStaleReason != "" {
		t.Fatalf("expected a fresh child total: %+v, %v", entries, err)
	}
	second.InvalidateFolderSizes("/Files/parent/child/file.txt")
	entries, err = second.List(ctx, "/Files/parent")
	if err != nil || len(entries) != 1 || entries[0].SizeStaleReason != "changed" {
		t.Fatalf("expected mutation to mark the child total stale: %+v, %v", entries, err)
	}
}
