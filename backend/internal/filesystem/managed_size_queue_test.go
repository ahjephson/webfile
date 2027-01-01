package filesystem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"webfile/internal/foldersizecache"
	"webfile/internal/operations"
)

const queuedTestScope = "/Files/media"

func openManagedQueueTest(t testing.TB, disk, state string, queue bool) (*Service, *operations.Manager, func(ManagedSizeSettings) error) {
	t.Helper()
	return openManagedQueueTestWithCache(t, disk, state, queue, true)
}

func openManagedQueueTestWithCache(t testing.TB, disk, state string, queue, persistent bool) (*Service, *operations.Manager, func(ManagedSizeSettings) error) {
	t.Helper()
	resolver, err := NewResolver([]Root{{Name: "Files", Path: disk}})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := operations.Open(filepath.Join(state, "tasks.db"), 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	policy, _ := foldersizecache.DefaultOptions().Policy()
	cache := foldersizecache.New(policy)
	if persistent {
		policy.DirectSQLite = true
		cache, err = foldersizecache.OpenSQLite(t.Context(), filepath.Join(state, "sizes.db"), policy)
		if err != nil {
			t.Fatal(err)
		}
	}
	service := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
	service.managedSizes.permit = func(context.Context, int) error { return nil }
	service.SetManagedSizeVerificationStore(manager)
	if queue {
		service.SetManagedSizeQueueStore(manager)
	}
	settings, err := manager.LoadFolderSizeManagement(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	service.RestoreManagedSizes(ManagedSizeSettings(settings))
	save := func(settings ManagedSizeSettings) error {
		return manager.SaveFolderSizeManagement(t.Context(), operations.FolderSizeManagement(settings))
	}
	if len(settings.Roots) == 0 {
		if err := service.SetManagedSizesEnabled(true, save); err != nil {
			t.Fatal(err)
		}
		if err := service.EnrollManagedSize(queuedTestScope, false, foldersizecache.ScanIssues{}, save); err != nil {
			t.Fatal(err)
		}
	}
	return service, manager, save
}

func closeManagedQueueTest(t testing.TB, service *Service, manager *operations.Manager) {
	t.Helper()
	service.Close()
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func writeManagedQueueFile(t testing.TB, disk, name string, size int) {
	t.Helper()
	file := filepath.Join(disk, "media", name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, make([]byte, size), 0600); err != nil {
		t.Fatal(err)
	}
}

func runManagedQueueTest(t testing.TB, service *Service, save func(ManagedSizeSettings) error, report func(ManagedSizeProgress)) {
	t.Helper()
	// Advance the scheduler independently of the per-folder due times so
	// the test does not sleep through the startup or event debounce window.
	work := service.nextManagedSize(time.Now().Add(service.folderSizeCache.Policy.FreshFor + time.Minute))
	if work == nil {
		t.Fatal("no managed size job was scheduled")
	}
	err := service.RefreshManagedSize(t.Context(), work, "size-test", report, save)
	service.FinishManagedSize(work, err)
	if err != nil {
		t.Fatal(err)
	}
}

func requireManagedQueueSize(t testing.TB, service *Service, folder string, size int64) {
	t.Helper()
	status, err := service.ManagedSizeStatus(t.Context(), folder)
	if err != nil || status.Size == nil || *status.Size != size {
		t.Fatalf("folder %s: want %d bytes, got %+v, %v", folder, size, status, err)
	}
}

func TestManagedQueuePreviewsTheNextFiveDueFolders(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	for _, name := range []string{"one", "two", "three", "four", "five", "six", "changed", "future"} {
		writeManagedQueueFile(t, disk, name+"/video", 1)
	}
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})

	now := time.Now()
	expected := []string{queuedTestScope + "/changed"}
	for i, name := range []string{"one", "two", "three", "four", "five", "six"} {
		folder := queuedTestScope + "/" + name
		if err := manager.SaveManagedSizeBatch(t.Context(), queuedTestScope, foldersizecache.CheckBatch{
			Folder: folder, NextDue: now.Add(-time.Minute + time.Duration(i)*time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		expected = append(expected, folder)
	}
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, queuedTestScope+"/changed/video", now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, queuedTestScope+"/future/video", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	var checked []string
	runManagedQueueTest(t, service, save, func(progress ManagedSizeProgress) {
		i := len(checked)
		if i > 0 && progress.Folder == checked[i-1] {
			return
		}
		if i >= len(expected) || progress.Folder != expected[i] {
			t.Fatalf("unexpected folder after %v: %q", checked, progress.Folder)
		}
		if want := expected[i+1 : min(i+6, len(expected))]; !slices.Equal(progress.Upcoming, want) {
			t.Fatalf("upcoming after %s = %v, want %v", progress.Folder, progress.Upcoming, want)
		}
		checked = append(checked, progress.Folder)
	})
	if !slices.Equal(checked, expected) {
		t.Fatalf("checked %v, want %v", checked, expected)
	}
}

func TestManagedQueuePrioritizesChangesAndRollsUpWithoutWalkingSiblings(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "left/child/video", 6)
	writeManagedQueueFile(t, disk, "right/video", 9)
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	requireManagedQueueSize(t, service, queuedTestScope, 15)
	closeManagedQueueTest(t, service, manager)

	service, manager, save = openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	firstSubscriber, stopFirst := service.SubscribeManagedSizeUpdates()
	defer stopFirst()
	secondSubscriber, stopSecond := service.SubscribeManagedSizeUpdates()
	defer stopSecond()
	writeManagedQueueFile(t, disk, "left/child/video", 12)
	target := queuedTestScope + "/left/child/video"
	service.InvalidateFolderSizes(target)
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, target, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	var checked []string
	runManagedQueueTest(t, service, save, func(progress ManagedSizeProgress) {
		if !slices.Contains(checked, progress.Folder) {
			checked = append(checked, progress.Folder)
		}
		if progress.Reason != "change" || progress.Changed != target {
			t.Fatalf("unexpected check reason: %+v", progress)
		}
	})
	if !slices.Equal(checked, []string{queuedTestScope + "/left/child"}) {
		t.Fatalf("checked unrelated folders: %v", checked)
	}
	requireManagedQueueSize(t, service, queuedTestScope, 21)
	requireManagedQueueSize(t, service, queuedTestScope+"/left", 12)
	for _, subscriber := range []<-chan ManagedSizeUpdate{firstSubscriber, secondSubscriber} {
		var published []string
	collect:
		for {
			select {
			case update := <-subscriber:
				if update.Scope != queuedTestScope {
					t.Fatalf("unexpected publication scope: %+v", update)
				}
				published = append(published, update.Paths...)
			default:
				break collect
			}
		}
		if want := []string{queuedTestScope, queuedTestScope + "/left", queuedTestScope + "/left/child"}; !slices.Equal(published, want) {
			t.Fatalf("received published totals %v, want %v", published, want)
		}
	}

	if err := os.Remove(filepath.Join(disk, "media/left/child/video")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(disk, "media/left/child")); err != nil {
		t.Fatal(err)
	}
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, queuedTestScope+"/left/child", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	requireManagedQueueSize(t, service, queuedTestScope, 9)

	// An in-place write can leave the directory mtime unchanged. Make the
	// affected directory overdue while a separate priority change is pending.
	writeManagedQueueFile(t, disk, "right/video", 11)
	right := queuedTestScope + "/right"
	if err := manager.SaveManagedSizeBatch(t.Context(), queuedTestScope, foldersizecache.CheckBatch{
		Folder: right, NextDue: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, queuedTestScope+"/left", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	checked = checked[:0]
	runManagedQueueTest(t, service, save, func(progress ManagedSizeProgress) {
		if !slices.Contains(checked, progress.Folder) {
			checked = append(checked, progress.Folder)
		}
		if progress.Folder == right && progress.Reason != "periodic" {
			t.Fatalf("unexpected reason for overdue folder: %+v", progress)
		}
	})
	if !slices.Equal(checked, []string{queuedTestScope + "/left", right}) {
		t.Fatalf("known change should run before earlier overdue folder: %v", checked)
	}
	requireManagedQueueSize(t, service, queuedTestScope, 11)
}

func TestManagedQueueChecksNewBranchWithoutReopeningParentOrSiblings(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "existing/file", 7)
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	parent := filepath.Join(disk, "media")
	before, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	added := queuedTestScope + "/new"
	if err := service.Mkdir(t.Context(), added); err != nil {
		t.Fatal(err)
	}
	const descendants = 70
	for i := range descendants {
		writeManagedQueueFile(t, disk, fmt.Sprintf("new/%03d/file", i), 2)
	}
	after, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	// The listing watch can report the same creation after the mkdir call.
	service.InvalidateAddedFolders(queuedTestScope, []string{"new"}, before.ModTime(), after.ModTime())
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, added, time.Now()); err != nil {
		t.Fatal(err)
	}
	var checked []string
	runManagedQueueTest(t, service, save, func(progress ManagedSizeProgress) {
		if !virtualWithin(added, progress.Folder) {
			t.Fatalf("reopened an unaffected folder: %q", progress.Folder)
		}
		if !slices.Contains(checked, progress.Folder) {
			checked = append(checked, progress.Folder)
		}
	})
	if len(checked) != descendants+1 || checked[0] != added {
		t.Fatalf("one job should drain the new branch, checked %d folders: %v", len(checked), checked)
	}
	requireManagedQueueSize(t, service, queuedTestScope, 7+descendants*2)
	requireManagedQueueSize(t, service, added, descendants*2)
	view, err := service.ManagedSizeStatus(t.Context(), queuedTestScope)
	if err != nil || view.Status != "up_to_date" {
		t.Fatalf("parent total is not current: %+v, %v", view, err)
	}
}

func TestManagedQueueClearsTruncatedWarningsForRecheckedFolders(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "left/video", 1)
	writeManagedQueueFile(t, disk, "right/video", 2)
	writeManagedQueueFile(t, disk, "removed/video", 3)
	left, right := queuedTestScope+"/left", queuedTestScope+"/right"
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})

	var issues foldersizecache.ScanIssues
	for _, folder := range []string{left, right, queuedTestScope + "/removed"} {
		for index := range 65 {
			issues.Add(foldersizecache.ScanIssue{Path: fmt.Sprintf("%s/skipped-%d", folder, index), Folder: folder, Reason: "permission denied"})
		}
	}
	if err := service.EnrollManagedSize(queuedTestScope, true, issues, save); err != nil {
		t.Fatal(err)
	}
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, left, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	closeManagedQueueTest(t, service, manager)

	service, manager, save = openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	for _, folder := range []string{queuedTestScope, right} {
		status, err := service.ManagedSizeStatus(t.Context(), folder)
		if err != nil || !status.MoreIssues || status.Status != "attention" {
			t.Fatalf("warning for unchecked folder %q was lost: %+v, %v", folder, status, err)
		}
	}
	status, err := service.ManagedSizeStatus(t.Context(), left)
	if err != nil || status.MoreIssues || len(status.Issues) != 0 || status.Status == "attention" {
		t.Fatalf("rechecked folder retained warnings: %+v, %v", status, err)
	}
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, right, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	if err := os.RemoveAll(filepath.Join(disk, "media", "removed")); err != nil {
		t.Fatal(err)
	}
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, queuedTestScope, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	status, err = service.ManagedSizeStatus(t.Context(), queuedTestScope)
	if err != nil || status.MoreIssues || len(status.Issues) != 0 || status.Status == "attention" {
		t.Fatalf("fully rechecked root retained warnings: %+v, %v", status, err)
	}
	stored, err := manager.LoadFolderSizeManagement(t.Context())
	if err != nil || stored.Issues[queuedTestScope].More {
		t.Fatalf("old truncation warning was saved: %+v, %v", stored.Issues[queuedTestScope], err)
	}
}

func TestManagedQueueClearsLegacyTruncationAfterAllDirectoriesAreChecked(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "left/video", 1)
	writeManagedQueueFile(t, disk, "right/video", 2)
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	if err := service.EnrollManagedSize(queuedTestScope, true, foldersizecache.ScanIssues{More: true}, save); err != nil {
		t.Fatal(err)
	}
	recheck := func(folder string) {
		t.Helper()
		if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, folder, time.Now().Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
		runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	}
	recheck(queuedTestScope)
	status, err := service.ManagedSizeStatus(t.Context(), queuedTestScope)
	if err != nil || !status.MoreIssues {
		t.Fatalf("root checks alone must preserve unlocated warnings: %+v, %v", status, err)
	}
	recheck(queuedTestScope + "/left")
	recheck(queuedTestScope + "/right")
	status, err = service.ManagedSizeStatus(t.Context(), queuedTestScope)
	if err != nil || status.MoreIssues || status.Status == "attention" {
		t.Fatalf("legacy truncation remained after checking every folder: %+v, %v", status, err)
	}
}

func TestManagedQueueRestoresAnUnfinishedFolderWithoutReopeningCompletedFolders(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "a/one", 7)
	for index := range managedVerificationBatch + 100 {
		writeManagedQueueFile(t, disk, fmt.Sprintf("z/%04d", index), 1)
	}
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	work := service.nextManagedSize(time.Now().Add(24 * time.Hour))
	if work == nil {
		t.Fatal("no managed size job was scheduled")
	}
	for range 3 {
		more, err := service.RefreshManagedSizeBatch(t.Context(), work, "paused", func(ManagedSizeProgress) {}, save)
		if !more || err != nil {
			t.Fatalf("could not checkpoint the unfinished folder: %v, %v", more, err)
		}
	}
	folder, err := manager.NextManagedSizeFolder(t.Context(), queuedTestScope, time.Now())
	if err != nil || folder.Path != queuedTestScope+"/z" || len(folder.Checkpoint) == 0 {
		t.Fatalf("wanted a durable cursor for z, got %+v, %v", folder, err)
	}
	closeManagedQueueTest(t, service, manager)

	dir := filepath.Join(disk, "media", "z")
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Grow files in place, including the ones already counted in the
	// checkpoint. The directory identity itself must remain unchanged.
	for index := range managedVerificationBatch + 100 {
		writeManagedQueueFile(t, disk, fmt.Sprintf("z/%04d", index), 2)
	}
	after, err := os.Stat(dir)
	if err != nil || directoryVerificationIdentity(before) != directoryVerificationIdentity(after) {
		t.Fatalf("offline edit changed the directory identity: %v", err)
	}
	service, manager, save = openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	var folders []string
	runManagedQueueTest(t, service, save, func(progress ManagedSizeProgress) {
		folders = append(folders, progress.Folder)
		if progress.Reason != "restart" {
			t.Fatalf("unexpected restart progress: %+v", progress)
		}
	})
	if len(folders) < 3 || slices.ContainsFunc(folders, func(folder string) bool { return folder != queuedTestScope+"/z" }) {
		t.Fatalf("resumed more work than expected: %v", folders)
	}
	requireManagedQueueSize(t, service, queuedTestScope, 7+2*(managedVerificationBatch+100))
}

func TestManagedQueueRestoresMemoryTotalsWhileChecksAreSuspended(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "branch/file", 11)
	service, manager, save := openManagedQueueTestWithCache(t, disk, state, true, false)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	requireManagedQueueSize(t, service, queuedTestScope, 11)
	closeManagedQueueTest(t, service, manager)

	service, manager, _ = openManagedQueueTestWithCache(t, disk, state, true, false)
	defer closeManagedQueueTest(t, service, manager)
	service.SetManagedSizeSuspended(true)
	service.managedSizes.permit = func(context.Context, int) error { return errors.New("restore attempted a filesystem scan") }
	service.replayManagedSizeCache(t.Context(), time.Now().Add(time.Second))
	for _, path := range []string{"media", "media/branch"} {
		entry, found, err := service.managedSizeEntry(t.Context(), filepath.Join(disk, path), time.Now())
		if err != nil || !found || entry.Size != 11 || !entry.Restored {
			t.Fatalf("expected stale restored total for %s: %+v, %v", path, entry, err)
		}
	}
}

func TestManagedQueueBudgetsMetadataForMissingFolders(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	writeManagedQueueFile(t, disk, "branch/file", 11)
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})
	if err := os.Remove(filepath.Join(disk, "media/branch/file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(disk, "media/branch")); err != nil {
		t.Fatal(err)
	}
	if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, queuedTestScope+"/branch", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	denied := errors.New("no credit for the missing folder lookup")
	var credits int
	service.managedSizes.permit = func(_ context.Context, count int) error {
		credits += count
		if credits > 1 {
			return denied
		}
		return nil
	}
	work := service.nextManagedSize(time.Now().Add(24 * time.Hour))
	if work == nil {
		t.Fatal("no managed size job was scheduled")
	}
	if _, err := service.RefreshManagedSizeBatch(t.Context(), work, "missing", func(ManagedSizeProgress) {}, save); !errors.Is(err, denied) || credits != 2 {
		t.Fatalf("expected the root and missing folder lookups to use separate credits: %d, %v", credits, err)
	}
}

func TestManagedQueueCarriesTwoKnownChangesIntoUndiscoveredBranches(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		writeManagedQueueFile(t, disk, name+"/file", 1)
	}
	service, manager, save := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	for _, folder := range []string{"/b", "/c"} {
		if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, queuedTestScope+folder+"/file", time.Now().Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	var checks []string
	runManagedQueueTest(t, service, save, func(progress ManagedSizeProgress) {
		if progress.Reason == "change" && !slices.Contains(checks, progress.Folder) {
			checks = append(checks, progress.Folder)
		}
	})
	expected := []string{queuedTestScope, queuedTestScope + "/b", queuedTestScope + "/c"}
	if !slices.Equal(checks, expected) {
		t.Fatalf("known changes were lost during discovery: %v", checks)
	}
}

func TestManagedQueueDiscoveryIsDueEvenIfTheClockMovesBack(t *testing.T) {
	disk, state := t.TempDir(), t.TempDir()
	service, manager, _ := openManagedQueueTest(t, disk, state, true)
	defer closeManagedQueueTest(t, service, manager)
	now := time.Now()
	if err := manager.EnsureManagedSizeQueue(t.Context(), queuedTestScope, "root", now); err != nil {
		t.Fatal(err)
	}
	child, future := queuedTestScope+"/child", now.Add(time.Hour)
	if err := manager.SaveManagedSizeBatch(t.Context(), queuedTestScope, foldersizecache.CheckBatch{
		Folder: queuedTestScope, Visit: 1, Children: []string{child}, Discovered: future, NextDue: future,
		Entry: &foldersizecache.Entry{CalculatedAt: future, DirectoryModified: future},
	}); err != nil {
		t.Fatal(err)
	}
	folder, err := manager.NextManagedSizeFolder(t.Context(), queuedTestScope, now)
	if err != nil || folder.Path != child {
		t.Fatalf("new folder was deferred after the clock moved back: %+v, %v", folder, err)
	}
}

func BenchmarkManagedFolderChecks(b *testing.B) {
	for _, scenario := range []string{"first-coverage", "one-folder-overdue", "change-in-steady-state", "change-after-restart"} {
		b.Run(scenario, func(b *testing.B) {
			for _, impl := range []string{"previous-tree-scan", "folder-queue"} {
				b.Run(impl, func(b *testing.B) {
					disk := b.TempDir()
					for branch := range 8 {
						for folder := range 16 {
							for file := range 32 {
								writeManagedQueueFile(b, disk, fmt.Sprintf("%02d/%02d/%02d", branch, folder, file), 1)
							}
						}
					}
					queue := impl == "folder-queue"
					periodic := scenario == "one-folder-overdue"
					permits := 0
					b.ResetTimer()
					for range b.N {
						b.StopTimer()
						state := b.TempDir()
						service, manager, save := openManagedQueueTest(b, disk, state, queue)
						if scenario != "first-coverage" {
							for range 4 {
								runManagedQueueTest(b, service, save, func(ManagedSizeProgress) {})
							}
							if scenario == "change-after-restart" {
								closeManagedQueueTest(b, service, manager)
								service, manager, save = openManagedQueueTest(b, disk, state, queue)
							}
							target := queuedTestScope + "/07/15/31"
							writeManagedQueueFile(b, disk, "07/15/31", 2)
							if !periodic {
								service.InvalidateFolderSizes(target)
							}
							if queue && periodic {
								err := manager.SaveManagedSizeBatch(b.Context(), queuedTestScope, foldersizecache.CheckBatch{
									Folder: queuedTestScope + "/07/15", NextDue: time.Now().Add(-time.Second),
								})
								if err != nil {
									b.Fatal(err)
								}
							} else if queue {
								if err := manager.MarkManagedSizeChange(b.Context(), queuedTestScope, target, time.Now().Add(-time.Second)); err != nil {
									b.Fatal(err)
								}
							}
						}
						service.managedSizes.permit = func(_ context.Context, count int) error {
							permits += count
							return nil
						}
						b.StartTimer()
						if scenario != "first-coverage" {
							now := time.Now().Add(managedSizeStartupDelay + time.Second)
							if periodic {
								now = now.Add(service.folderSizeCache.Policy.FreshFor)
							}
							work := service.nextManagedSize(now)
							if work == nil {
								b.Fatal("change did not schedule a job")
							}
							err := service.RefreshManagedSize(b.Context(), work, "bench", func(ManagedSizeProgress) {}, save)
							service.FinishManagedSize(work, err)
							if err != nil {
								b.Fatal(err)
							}
						} else {
							jobs := 1
							if queue {
								jobs = 3
							}
							for range jobs {
								runManagedQueueTest(b, service, save, func(ManagedSizeProgress) {})
							}
						}
						b.StopTimer()
						expected := int64(4096)
						if scenario != "first-coverage" {
							expected++
						}
						requireManagedQueueSize(b, service, queuedTestScope, expected)
						closeManagedQueueTest(b, service, manager)
						if scenario != "first-coverage" {
							writeManagedQueueFile(b, disk, "07/15/31", 1)
						}
						b.StartTimer()
					}
					b.ReportMetric(float64(permits)/float64(b.N), "entry-grants/op")
				})
			}
		})
	}
}
