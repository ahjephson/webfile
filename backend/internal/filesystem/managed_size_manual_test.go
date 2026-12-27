package filesystem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"webfile/internal/foldersizecache"
)

func TestManualManagedSizeRollsUpWithoutAnotherWalk(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "branch/selected/removed/video", 6)
	writeManagedQueueFile(t, disk, "branch/selected/kept/video", 4)
	writeManagedQueueFile(t, disk, "other/video", 9)
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	requireManagedQueueSize(t, service, queuedTestScope, 19)
	other, err := service.ManagedSizeStatus(t.Context(), queuedTestScope+"/other")
	if err != nil || other.CalculatedAt == nil {
		t.Fatalf("unrelated folder had no baseline: %+v, %v", other, err)
	}

	if err := os.Remove(filepath.Join(disk, "media/branch/selected/removed/video")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(disk, "media/branch/selected/removed")); err != nil {
		t.Fatal(err)
	}
	writeManagedQueueFile(t, disk, "branch/selected/new/nested/video", 20)
	selected := queuedTestScope + "/branch/selected"
	if err := service.EnrollManagedSize(selected, true, foldersizecache.ScanIssues{Entries: []foldersizecache.ScanIssue{
		{Path: selected + "/kept/video", Reason: "previously unreadable"},
	}}, save); err != nil {
		t.Fatal(err)
	}
	service.InvalidateFolderSizes(selected+"/removed", selected+"/new")
	service.managedSizes.permit = func(context.Context, int) error { return errors.New("unexpected background filesystem walk") }
	details, err := service.CalculateFolderSizes(t.Context(), selected, "manual")
	if err != nil || details.Size != 24 || details.ScanReport.RollupRoot != queuedTestScope {
		t.Fatalf("manual calculation did not update the queue: %+v, %v", details, err)
	}
	if err := service.RecordManagedSizeCalculation(details, save); err != nil {
		t.Fatal(err)
	}
	requireManagedQueueSize(t, service, queuedTestScope+"/branch", 24)
	requireManagedQueueSize(t, service, queuedTestScope, 33)
	requireManagedQueueSize(t, service, selected+"/new/nested", 20)
	after, err := service.ManagedSizeStatus(t.Context(), queuedTestScope+"/other")
	if err != nil || after.CalculatedAt == nil || !after.CalculatedAt.Equal(*other.CalculatedAt) {
		t.Fatalf("unrelated folder was refreshed: %+v, %v", after, err)
	}
	next, err := manager.NextManagedSizeFolder(t.Context(), queuedTestScope, time.Now().Add(time.Minute))
	if err != nil || next.Path != "" {
		t.Fatalf("manual calculation left redundant work queued: %+v, %v", next, err)
	}
}

func TestCancelledManagedSizeCalculationKeepsThePreviousRollup(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "selected/video", 7)
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	absolute := filepath.Join(disk, "media", "selected")
	manual, err := service.beginManagedManualSize(ctx, queuedTestScope+"/selected", absolute, time.Now())
	if err != nil || manual == nil {
		t.Fatalf("could not stage a manual calculation: %v", err)
	}
	defer manual.discard()
	manual.observe(absolute, foldersizecache.Entry{Size: 99, DirectBytes: 99, DirectBytesKnown: true, DirectoryModified: time.Now()})
	manual.flush()
	cancel()
	if committed, err := manual.commit(99); committed || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled calculation changed the queue: %v, %v", committed, err)
	}
	requireManagedQueueSize(t, service, queuedTestScope, 7)
}

func TestManualManagedSizeUpdatesACoherentCachedParentBeforeFirstVerification(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "left/nested/video", 7)
	writeManagedQueueFile(t, disk, "right/video", 10)
	service, manager, _ := openManagedQueueTest(t, disk, state, false)
	defer closeManagedQueueTest(t, service, manager)
	if details, err := service.CalculateFolderSizes(t.Context(), queuedTestScope, "initial"); err != nil || details.Size != 17 {
		t.Fatalf("manual baseline: %+v, %v", details, err)
	}
	service.SetManagedSizeQueueStore(manager)
	writeManagedQueueFile(t, disk, "left/nested/video", 12)
	selected := queuedTestScope + "/left/nested"
	service.InvalidateFolderSizes(selected + "/video")
	details, err := service.CalculateFolderSizes(t.Context(), selected, "manual")
	if err != nil || details.Size != 12 || details.ScanReport.RollupRoot != queuedTestScope {
		t.Fatalf("manual calculation did not seed the known subtree: %+v, %v", details, err)
	}
	requireManagedQueueSize(t, service, queuedTestScope+"/left", 12)
	requireManagedQueueSize(t, service, queuedTestScope, 22)
	for _, size := range []int{12, 21} {
		writeManagedQueueFile(t, disk, "left/nested/video", size)
		service.InvalidateFolderSizes(selected + "/video")
		details, err := service.CalculateFolderSizes(t.Context(), selected, "repeat-manual")
		if err != nil || details.Size != int64(size) {
			t.Fatalf("repeated calculation: %+v, %v", details, err)
		}
		requireManagedQueueSize(t, service, queuedTestScope+"/left", int64(size))
		requireManagedQueueSize(t, service, queuedTestScope, int64(size)+10)
	}
	service.SetManagedSizeSuspended(true)
	writeManagedQueueFile(t, disk, "right/video", 30)
	service.InvalidateFolderSizes(queuedTestScope + "/right/video")
	if details, err := service.CalculateFolderSizes(t.Context(), queuedTestScope+"/right", "sibling"); err != nil || details.Size != 30 {
		t.Fatalf("could not calculate the sibling folder: %+v, %v", details, err)
	}
	requireManagedQueueSize(t, service, queuedTestScope, 51)
}

func TestConcurrentManualManagedSizeCalculationsPreserveSiblingRollups(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "left/video", 4)
	writeManagedQueueFile(t, disk, "right/video", 7)
	service, manager, _ := openManagedQueueTest(t, disk, state, false)
	defer closeManagedQueueTest(t, service, manager)
	if details, err := service.CalculateFolderSizes(t.Context(), queuedTestScope, "initial"); err != nil || details.Size != 11 {
		t.Fatalf("manual baseline: %+v, %v", details, err)
	}
	service.SetManagedSizeQueueStore(manager)
	service.SetManagedSizeSuspended(true)
	writeManagedQueueFile(t, disk, "left/video", 12)
	writeManagedQueueFile(t, disk, "right/video", 20)
	service.InvalidateFolderSizes(queuedTestScope+"/left/video", queuedTestScope+"/right/video")
	started := time.Now()
	left, err := service.beginManagedManualSize(t.Context(), queuedTestScope+"/left", filepath.Join(disk, "media/left"), started)
	if err != nil || left == nil {
		t.Fatalf("could not begin the left calculation: %v", err)
	}
	defer left.discard()
	right, err := service.beginManagedManualSize(t.Context(), queuedTestScope+"/right", filepath.Join(disk, "media/right"), started)
	if err != nil || right == nil {
		t.Fatalf("could not begin the right calculation: %v", err)
	}
	defer right.discard()
	for _, result := range []struct {
		scan *managedManualSize
		size int64
	}{{left, 12}, {right, 20}} {
		result.scan.observe(result.scan.absolute, foldersizecache.Entry{
			Size: result.size, DirectBytes: result.size, DirectBytesKnown: true, DirectoryModified: started,
		})
		if committed, err := result.scan.commit(result.size); !committed || err != nil {
			t.Fatalf("manual calculation could not apply its branch: %v, %v", committed, err)
		}
	}
	requireManagedQueueSize(t, service, queuedTestScope, 32)
}

func TestManagedRollupPublishesAfterPendingParentCalculationIsCancelled(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "branch/child/file", 5)
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	writeManagedQueueFile(t, disk, "branch/child/file", 17)
	absolute := filepath.Join(disk, "media", "branch")
	service.folderSizePending[absolute] = &folderSizeJob{}
	defer delete(service.folderSizePending, absolute)
	details, err := service.CalculateFolderSizes(t.Context(), queuedTestScope+"/branch/child", "manual")
	if err != nil || details.Size != 17 {
		t.Fatalf("could not calculate child: %+v, %v", details, err)
	}
	totals, err := manager.ManagedSizeTotalsToPublish(t.Context(), queuedTestScope, "", 64)
	if err != nil || len(totals) != 1 || totals[0].Path != queuedTestScope+"/branch" {
		t.Fatalf("deferred parent rollup was lost: %+v, %v", totals, err)
	}
	entry, _, err := service.managedSizeEntry(t.Context(), absolute, time.Now())
	if err != nil || entry.Size != 5 {
		t.Fatalf("a pending parent calculation should own its cache entry: %+v, %v", entry, err)
	}
	service.folderSizeMu.Lock()
	delete(service.folderSizePending, absolute)
	service.folderSizeMu.Unlock()
	service.replayManagedSizeCache(t.Context(), time.Now().Add(2*time.Second))
	requireManagedQueueSize(t, service, queuedTestScope+"/branch", 17)
}

func TestCachedRollupPublishesAfterPendingParentCalculationIsCancelled(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "branch/child/file", 5)
	service, manager, _ := openManagedQueueTest(t, disk, state, false)
	defer closeManagedQueueTest(t, service, manager)
	if details, err := service.CalculateFolderSizes(t.Context(), queuedTestScope, "initial"); err != nil || details.Size != 5 {
		t.Fatalf("manual baseline: %+v, %v", details, err)
	}
	service.SetManagedSizeQueueStore(manager)
	service.SetManagedSizeSuspended(true)
	writeManagedQueueFile(t, disk, "branch/child/file", 17)
	absolute := filepath.Join(disk, "media", "branch")
	service.folderSizePending[absolute] = &folderSizeJob{}
	defer delete(service.folderSizePending, absolute)
	details, err := service.CalculateFolderSizes(t.Context(), queuedTestScope+"/branch/child", "manual")
	if err != nil || details.Size != 17 {
		t.Fatalf("could not calculate child: %+v, %v", details, err)
	}
	requireManagedQueueSize(t, service, queuedTestScope+"/branch", 5)
	requireManagedQueueSize(t, service, queuedTestScope, 17)
	updates, unsubscribe := service.SubscribeManagedSizeUpdates()
	defer unsubscribe()
	service.folderSizeMu.Lock()
	delete(service.folderSizePending, absolute)
	service.folderSizeMu.Unlock()
	service.replayManagedSizeCache(t.Context(), time.Now().Add(2*time.Second))
	requireManagedQueueSize(t, service, queuedTestScope+"/branch", 17)
	select {
	case update := <-updates:
		if update.Scope != queuedTestScope || len(update.Paths) != 1 || update.Paths[0] != queuedTestScope+"/branch" {
			t.Fatalf("notified the wrong managed paths: %+v", update)
		}
	default:
		t.Fatal("publishing the deferred cached total did not notify open views")
	}
}

func TestManualManagedSizeDoesNotCountSymlinkAliasAsASecondBranch(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "real/child/file", 5)
	if err := os.Symlink("real", filepath.Join(disk, "media", "alias")); err != nil {
		t.Fatal(err)
	}
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	details, err := service.CalculateFolderSizes(t.Context(), queuedTestScope+"/alias/child", "alias")
	if err != nil || details.Size != 5 || details.ScanReport.RollupRoot != "" {
		t.Fatalf("alias calculation should succeed without adding another managed branch: %+v, %v", details, err)
	}
	requireManagedQueueSize(t, service, queuedTestScope, 5)
}

func TestManualManagedSizeStagesDescendantsBeyondTheCacheLimit(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "selected/original/video", 2)
	service, manager, _ := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, func(ManagedSizeSettings) error { return nil }, func(ManagedSizeProgress) {})
	service.folderSizeCache.Policy.MaxEntries = 3
	for index := range 8 {
		writeManagedQueueFile(t, disk, fmt.Sprintf("selected/new-%d/video", index), 1)
	}
	selected := queuedTestScope + "/selected"
	details, err := service.CalculateFolderSizes(t.Context(), selected, "manual")
	if err != nil || !details.SizeCacheLimitReached || details.ScanReport.RollupRoot != queuedTestScope {
		t.Fatalf("manual calculation should update the queue even with a bounded cache: %+v, %v", details, err)
	}
	target := selected + "/new-7"
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, target+"/video", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	next, err := manager.NextManagedSizeFolder(t.Context(), queuedTestScope, time.Now())
	if err != nil || next.Path != target || next.Unchecked {
		t.Fatalf("descendant beyond the cache limit was missing from the queue: %+v, %v", next, err)
	}
}
