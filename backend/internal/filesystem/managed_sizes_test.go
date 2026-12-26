package filesystem

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/foldersizecache"
	"webfile/internal/operations"
)

func TestManagedRefreshRepairsAChangedBranchAndRollsUpItsParents(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"memory", "preload", "direct"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			write := func(name string, size int) {
				t.Helper()
				p := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(strings.Repeat("x", size)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("media/direct", 2)
			write("media/films/movie", 10)
			write("media/tv/season/episode", 3)
			write("outside/file", 40)
			policy := foldersizecache.Policy{MaxEntries: 200, FreshFor: time.Hour, RetainFor: 24 * time.Hour, DirectSQLite: backend == "direct"}
			cache := foldersizecache.New(policy)
			if backend != "memory" {
				var err error
				cache, err = foldersizecache.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "sizes.db"), policy)
				if err != nil {
					t.Fatal(err)
				}
			}
			resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			service := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
			defer service.Close()
			save := func(ManagedSizeSettings) error { return nil }
			if err := service.SetManagedSizesEnabled(true, save); err != nil {
				t.Fatal(err)
			}
			details, err := service.CalculateFolderSizes(t.Context(), "/Files/media", "manual")
			if err != nil || details.Size != 15 {
				t.Fatalf("manual calculation: %+v, %v", details, err)
			}
			if err := service.EnrollManagedSize(details.Path, false, details.ScanReport.Issues, save); err != nil {
				t.Fatal(err)
			}
			before, err := service.ManagedSizeStatus(t.Context(), "/Files/media/films")
			if err != nil || before.Status != "up_to_date" || before.Size == nil || *before.Size != 10 {
				t.Fatalf("before: %+v, %v", before, err)
			}
			write("media/tv/season/episode", 5)
			service.InvalidateFolderSizes("/Files/media/tv/season/episode")
			if cache.Direct() {
				// The scan must clear an observed invalidation even if the
				// wall clock has moved back since the mutation.
				paths := []string{filepath.Join(root, "media"), filepath.Join(root, "media", "tv", "season")}
				if err := cache.InvalidateDirect(t.Context(), paths, time.Now().Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			var progress ManagedSizeProgress
			work := service.nextManagedSize(time.Now().Add(managedSizeDebounce + time.Second))
			if work == nil || work.full {
				t.Fatalf("expected a targeted refresh, got %+v", work)
			}
			if err := service.RefreshManagedSize(t.Context(), work, "refresh", func(value ManagedSizeProgress) {
				progress = value
			}, save); err != nil {
				t.Fatal(err)
			}
			service.FinishManagedSize(work, nil)
			if progress.Updated != 3 {
				t.Fatalf("updated %d directories, wanted changed directory and its two ancestors", progress.Updated)
			}
			after, err := service.ManagedSizeStatus(t.Context(), "/Files/media")
			if err != nil || after.Status != "up_to_date" || after.Size == nil || *after.Size != 17 {
				t.Fatalf("after: %+v, %v", after, err)
			}
			films, err := service.ManagedSizeStatus(t.Context(), "/Files/media/films")
			if err != nil || films.CalculatedAt == nil || !films.CalculatedAt.Equal(*before.CalculatedAt) {
				t.Fatalf("unaffected sibling was refreshed: %+v, %v", films, err)
			}
			outside, err := service.ManagedSizeStatus(t.Context(), "/Files/outside")
			if err != nil || outside.Status != "unmanaged" || outside.Size != nil {
				t.Fatalf("outside scope: %+v, %v", outside, err)
			}
			write("media/films/movie", 20)
			write("media/tv/season/episode", 7)
			service.InvalidateFolderSizes("/Files/media/tv/season/episode")
			work = service.nextManagedSize(time.Now().Add(policy.FreshFor + time.Second))
			if work == nil || !work.full {
				t.Fatalf("expected the age-based verification to be due, got %+v", work)
			}
			if err := service.RefreshManagedSize(t.Context(), work, "periodic", func(ManagedSizeProgress) {}, save); err != nil {
				t.Fatal(err)
			}
			service.FinishManagedSize(work, nil)
			verified, err := service.ManagedSizeStatus(t.Context(), "/Files/media")
			if err != nil || verified.Size == nil || *verified.Size != 29 {
				t.Fatalf("periodic verification missed an unobserved change: %+v, %v", verified, err)
			}
		})
	}
}

func TestTargetedManagedRefreshRespectsLowEntryBudget(t *testing.T) {
	service, disk := testService(t)
	const scope = "/Files/media"
	const fileCount = 72
	folder := filepath.Join(disk, "media", "branch")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range fileCount {
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprint(i)), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save := func(ManagedSizeSettings) error { return nil }
	if err := service.SetManagedSizesEnabled(true, save); err != nil {
		t.Fatal(err)
	}
	if err := service.EnrollManagedSize(scope, false, foldersizecache.ScanIssues{}, save); err != nil {
		t.Fatal(err)
	}
	var changes []string
	for i := range 30 {
		changes = append(changes, fmt.Sprintf("%s/branch/%d", scope, i))
	}
	service.InvalidateFolderSizes(changes...)
	service.folderSizeCache.Policy.RefreshEntriesPerSecond = 32
	credits := 0
	service.managedSizes.permit = func(_ context.Context, count int) error {
		credits += count
		if count > 3 {
			return fmt.Errorf("batch requested %d credits, maximum is 3", count)
		}
		return nil
	}
	work := service.nextManagedSize(time.Now().Add(managedSizeDebounce + time.Second))
	if work == nil || work.full {
		t.Fatalf("expected targeted refresh, got %+v", work)
	}
	if err := service.RefreshManagedSize(t.Context(), work, "", func(ManagedSizeProgress) {}, save); err != nil {
		t.Fatal(err)
	}
	status, err := service.ManagedSizeStatus(t.Context(), scope)
	if err != nil || status.Size == nil || *status.Size != fileCount || credits < fileCount+len(changes) {
		t.Fatalf("targeted refresh: status=%+v, error=%v, credits=%d for %d files and %d target probes",
			status, err, credits, fileCount, len(changes))
	}
}

func TestManagedChildDiagnosticRepairQueuesParentRollup(t *testing.T) {
	t.Parallel()
	service, disk := testService(t)
	child := filepath.Join(disk, "media", "films")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(child, "entry")
	if err := os.WriteFile(file, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	const scope = "/Files/media"
	const branch = scope + "/films"
	save := func(ManagedSizeSettings) error { return nil }
	if err := service.SetManagedSizesEnabled(true, save); err != nil {
		t.Fatal(err)
	}
	details, err := service.CalculateFolderSizes(t.Context(), scope, "initial")
	if err != nil || details.Size != 3 {
		t.Fatalf("initial total: %+v, %v", details, err)
	}
	if err := service.EnrollManagedSize(scope, false, details.ScanReport.Issues, save); err != nil {
		t.Fatal(err)
	}
	report := foldersizecache.ScanIssues{Entries: []foldersizecache.ScanIssue{{Path: branch + "/entry", Reason: "permission denied"}}}
	if err := service.EnrollManagedSize(scope, true, report, save); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	details, err = service.CalculateFolderSizes(t.Context(), branch, "repair")
	if err != nil || details.Size != 6 {
		t.Fatalf("repaired child total: %+v, %v", details, err)
	}
	if err := service.EnrollManagedSize(branch, false, details.ScanReport.Issues, save); err != nil {
		t.Fatal(err)
	}
	status, err := service.ManagedSizeStatus(t.Context(), scope)
	if err != nil || status.Status != "queued" || len(status.Issues) != 0 || status.Size == nil || *status.Size != 3 {
		t.Fatalf("parent should retain its old total while waiting to roll up: %+v, %v", status, err)
	}
	work := service.nextManagedSize(time.Now().Add(managedSizeDebounce + time.Second))
	if work == nil || work.full {
		t.Fatalf("repair should queue a targeted rollup: %+v", work)
	}
	if err := service.RefreshManagedSize(t.Context(), work, "rollup", func(ManagedSizeProgress) {}, save); err != nil {
		t.Fatal(err)
	}
	service.FinishManagedSize(work, nil)
	status, err = service.ManagedSizeStatus(t.Context(), scope)
	if err != nil || status.Status != "up_to_date" || status.Size == nil || *status.Size != 6 {
		t.Fatalf("parent was not rolled up: %+v, %v", status, err)
	}
}

func TestManagedTruncatedDiagnosticsAllowTargetedRefresh(t *testing.T) {
	t.Parallel()
	service, disk := testService(t)
	if err := os.MkdirAll(filepath.Join(disk, "media", "films"), 0700); err != nil {
		t.Fatal(err)
	}
	const scope = "/Files/media"
	const branch = scope + "/films"
	var saved ManagedSizeSettings
	save := func(settings ManagedSizeSettings) error { saved = settings; return nil }
	if err := service.SetManagedSizesEnabled(true, save); err != nil {
		t.Fatal(err)
	}
	details, err := service.CalculateFolderSizes(t.Context(), scope, "initial")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnrollManagedSize(scope, false, details.ScanReport.Issues, save); err != nil {
		t.Fatal(err)
	}
	issue := foldersizecache.ScanIssue{Path: branch + "/removed", Reason: "permission denied"}
	report := foldersizecache.ScanIssues{Entries: []foldersizecache.ScanIssue{issue}, More: true}
	if err := service.EnrollManagedSize(scope, true, report, save); err != nil {
		t.Fatal(err)
	}
	status, err := service.ManagedSizeStatus(t.Context(), branch)
	if err != nil || len(status.Issues) != 1 || status.MoreIssues {
		t.Fatalf("root omissions should not be attributed to the branch: %+v, %v", status, err)
	}
	service.noteManagedSizeChanges([]string{branch})
	work := service.nextManagedSize(time.Now().Add(managedSizeDebounce + time.Second))
	if work == nil || work.full {
		t.Fatalf("a truncated report should not force full verification: %+v", work)
	}
	if err := service.RefreshManagedSize(t.Context(), work, "targeted", func(ManagedSizeProgress) {}, save); err != nil {
		t.Fatal(err)
	}
	service.FinishManagedSize(work, nil)
	status, err = service.ManagedSizeStatus(t.Context(), scope)
	if err != nil || status.Status != "attention" || !status.MoreIssues || len(status.Issues) != 0 ||
		status.Diagnostic != "Showing the last complete total." || !saved.Issues[scope].More {
		t.Fatalf("targeted refresh should retain the root warning: %+v, %v", status, err)
	}
	work = service.nextManagedSize(time.Now().Add(service.folderSizeCache.Policy.FreshFor + time.Second))
	if work == nil || !work.full {
		t.Fatalf("full verification was not scheduled: %+v", work)
	}
	if err := service.RefreshManagedSize(t.Context(), work, "verification", func(ManagedSizeProgress) {}, save); err != nil {
		t.Fatal(err)
	}
	service.FinishManagedSize(work, nil)
	status, err = service.ManagedSizeStatus(t.Context(), scope)
	if err != nil || status.Status != "up_to_date" || status.MoreIssues || saved.Issues[scope].More {
		t.Fatalf("full verification should clear the root warning: %+v, %v", status, err)
	}
}

func TestManagedRefreshKeepsObservedDiagnosticsWhenInterrupted(t *testing.T) {
	t.Parallel()
	for _, interruption := range []string{"cancellation", "save failure"} {
		t.Run(interruption, func(t *testing.T) {
			service, _ := testService(t)
			const scope = "/Files"
			service.RestoreManagedSizes(ManagedSizeSettings{Enabled: true, Roots: []string{scope}})
			work := service.nextManagedSize(time.Now().Add(managedSizeStartupDelay + time.Second))
			scan := managedSizeScan{service: service, work: work, report: func(ManagedSizeProgress) {}}
			scan.issue(scope+"/blocked", fs.ErrPermission)
			checkStatus := func() {
				t.Helper()
				status, err := service.ManagedSizeStatus(t.Context(), scope)
				if err != nil || status.Status != "attention" || len(status.Issues) != 1 ||
					status.Issues[0].Path != scope+"/blocked" || !strings.Contains(status.Issues[0].Reason, "permission denied") {
					t.Fatalf("observed diagnostic was lost: %+v, %v", status, err)
				}
			}
			checkStatus()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if interruption == "cancellation" {
				cancel()
			}
			err := scan.saveIssues(ctx, func(ManagedSizeSettings) error { return errors.New("database unavailable") })
			if err == nil {
				t.Fatal("diagnostic save should have been interrupted")
			}
			checkStatus()
			var saved ManagedSizeSettings
			if err := scan.saveIssues(t.Context(), func(settings ManagedSizeSettings) error { saved = settings; return nil }); err != nil {
				t.Fatal(err)
			}
			if entries := saved.Issues[scope].Entries; len(entries) != 1 || entries[0].Path != scope+"/blocked" {
				t.Fatalf("unchanged diagnostic was not saved on retry: %+v", saved)
			}
		})
	}
}

func TestManagedRollupRechecksPreviouslyUnreadableDirectEntries(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged user to enforce directory permissions")
	}
	service, disk := testService(t)
	directory := filepath.Join(disk, "media")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "entry"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	const scope = "/Files/media"
	details, err := service.CalculateFolderSizes(t.Context(), scope, "initial")
	if err != nil || details.Size != 3 {
		t.Fatalf("initial total: %+v, %v", details, err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
	if err := os.Chmod(directory, 0400); err != nil {
		t.Fatal(err)
	}
	report := foldersizecache.ScanIssues{Entries: []foldersizecache.ScanIssue{{Path: scope + "/entry", Reason: "permission denied"}}}
	service.RestoreManagedSizes(ManagedSizeSettings{Enabled: true, Roots: []string{scope}, Issues: map[string]foldersizecache.ScanIssues{scope: report}})
	work := service.nextManagedSize(time.Now().Add(managedSizeStartupDelay + time.Second))
	scan := managedSizeScan{service: service, work: work, started: time.Now(), permitEntries: service.managedSizes.permit,
		report: func(ManagedSizeProgress) {}, previousDirectIssues: map[string]struct{}{scope: {}}}
	total, err := scan.directory(t.Context(), scope, directory, false)
	if err != nil || !total.Incomplete || len(scan.issues.Entries) != 1 || scan.issues.Entries[0].Path != scope+"/entry" {
		t.Fatalf("rollup should recheck a known bad entry before reusing the direct subtotal: %+v, %+v, %v", total, scan.issues, err)
	}
}

func TestManagedVerificationReplacesItsBaselineAfterWallClockCorrection(t *testing.T) {
	t.Parallel()
	service, disk := testService(t)
	const scope = "/Files"
	service.RestoreManagedSizes(ManagedSizeSettings{Enabled: true, Roots: []string{scope}})
	work := service.nextManagedSize(time.Now().Add(time.Minute))
	previous := foldersizecache.Entry{Size: 11, CalculatedAt: time.Now().Add(time.Minute), Successful: true}
	service.folderSizeCache.Set(disk, previous)
	state := managedVerification{Base: disk, Started: time.Now(),
		Stack: []verificationDirectory{{Previous: previous, Rollup: previous.Size, Baseline: true}}}
	scan := managedSizeScan{service: service, work: work}
	batch := verificationBatch{state: &state, scan: &scan, totals: make(map[string]foldersizecache.VerificationTotal)}
	batch.complete(foldersizecache.Entry{Size: 16, Successful: true})
	state.Pending = append(state.Pending, batch.totals[""])
	if err := scan.commitVerification(t.Context(), &state, false); err != nil {
		t.Fatal(err)
	}
	entry, ok := service.folderSizeCache.Get(disk, time.Now())
	if !ok || entry.Size != 16 || !entry.CalculatedAt.After(previous.CalculatedAt) {
		t.Fatalf("completed verification did not replace its baseline: %+v", entry)
	}
}

func TestManagedRefreshPublishesAChildBeforeFinishingTheRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, child := range []string{"first", "second"} {
		if err := os.Mkdir(filepath.Join(root, child), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, child, "file"), []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
		for index := range managedVerificationBatch {
			if err := os.WriteFile(filepath.Join(root, child, fmt.Sprint(index)), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(resolver, 1024)
	defer service.Close()
	service.RestoreManagedSizes(ManagedSizeSettings{Enabled: true, Roots: []string{"/Files"}})
	if work := service.nextManagedSize(time.Now()); work != nil {
		t.Fatal("restart should give foreground work the startup grace period")
	}
	work := service.nextManagedSize(time.Now().Add(managedSizeStartupDelay + time.Second))
	if work == nil || !work.full {
		t.Fatalf("restart did not queue a bounded rebuild: %+v", work)
	}
	var checked bool
	if err := service.RefreshManagedSize(t.Context(), work, "rebuild", func(progress ManagedSizeProgress) {
		if progress.Updated != 1 {
			return
		}
		parent, err := service.ManagedSizeStatus(context.Background(), "/Files")
		if err != nil || parent.Status != "waiting_for_subfolders" || parent.Size != nil {
			t.Errorf("parent advertised a complete size before its children finished: %+v, %v", parent, err)
		}
		for _, path := range []string{"/Files/first", "/Files/second"} {
			child, err := service.ManagedSizeStatus(context.Background(), path)
			if err == nil && child.Size != nil && *child.Size == 3 {
				checked = true
			}
		}
	}, func(ManagedSizeSettings) error { return nil }); err != nil {
		t.Fatal(err)
	}
	service.FinishManagedSize(work, nil)
	final, err := service.ManagedSizeStatus(t.Context(), "/Files")
	if !checked || err != nil || final.Size == nil || *final.Size != 6 {
		t.Fatalf("completed child checkpoint=%v, final=%+v, error=%v", checked, final, err)
	}
}

func TestManagedVerificationRechecksCompletedSubtreesAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		direct     bool
		changeFile string
	}{
		{name: "memory"},
		{name: "direct", direct: true},
		{name: "memory/change before restart", changeFile: "before"},
		{name: "direct/change before restart", direct: true, changeFile: "before"},
		{name: "memory/change after restart", changeFile: "after"},
		{name: "direct/change after restart", direct: true, changeFile: "after"},
		{name: "memory/offline edit", changeFile: "offline"},
		{name: "direct/offline edit", direct: true, changeFile: "offline"},
	} {
		t.Run(test.name, func(t *testing.T) {
			disk, state := t.TempDir(), t.TempDir()
			const scope = "/Files/media"
			for _, name := range []string{"films", "tv"} {
				folder := filepath.Join(disk, "media", name, "nested")
				if err := os.MkdirAll(folder, 0700); err != nil {
					t.Fatal(err)
				}
				for index := range managedVerificationBatch + 32 {
					if err := os.WriteFile(filepath.Join(folder, fmt.Sprint(index)), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(folder, "video"), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			open := func() (*Service, *operations.Manager) {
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
				if test.direct {
					policy.DirectSQLite = true
					cache, err = foldersizecache.OpenSQLite(t.Context(), filepath.Join(state, "folder-sizes.db"), policy)
					if err != nil {
						t.Fatal(err)
					}
				}
				service := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
				service.managedSizes.permit = func(context.Context, int) error { return nil }
				service.SetManagedSizeVerificationStore(manager)
				settings, err := manager.LoadFolderSizeManagement(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				service.RestoreManagedSizes(ManagedSizeSettings(settings))
				return service, manager
			}
			service, manager := open()
			save := func(settings ManagedSizeSettings) error {
				return manager.SaveFolderSizeManagement(t.Context(), operations.FolderSizeManagement(settings))
			}
			if err := service.SetManagedSizesEnabled(true, save); err != nil {
				t.Fatal(err)
			}
			// Seed one coherent saved calculation. The partial rollup may
			// only use contributions that belong to this same baseline.
			baseline := time.Now().Add(-time.Minute)
			var updates []foldersizecache.Update
			for _, dir := range []struct {
				path string
				size int64
			}{{"media", 6}, {"media/films", 3}, {"media/films/nested", 3}, {"media/tv", 3}, {"media/tv/nested", 3}} {
				absolute := filepath.Join(disk, dir.path)
				info, err := os.Stat(absolute)
				if err != nil {
					t.Fatal(err)
				}
				entry := foldersizecache.Entry{Size: dir.size, CalculatedAt: baseline, DirectoryModified: info.ModTime(), Successful: true}
				updates = append(updates, foldersizecache.Update{Path: absolute, Entry: entry})
				if !service.folderSizeCache.Direct() {
					service.folderSizeCache.Set(absolute, entry)
				}
			}
			if err := service.folderSizeCache.Persist(t.Context(), updates); err != nil {
				t.Fatal(err)
			}
			if err := service.EnrollManagedSize(scope, false, foldersizecache.ScanIssues{}, save); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"films", "tv"} {
				if err := os.WriteFile(filepath.Join(disk, "media", name, "nested", "video"), []byte("new size"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			work := service.nextManagedSize(time.Now().Add(7 * time.Hour))
			report := func(ManagedSizeProgress) {}
			var verifiedChild string
			for range 5 {
				more, err := service.RefreshManagedSizeBatch(t.Context(), work, "verify", report, save)
				if err != nil || !more {
					t.Fatalf("verification should pause before completing the root: more=%v, %v", more, err)
				}
				for _, name := range []string{"films", "tv"} {
					child := scope + "/" + name
					entry, found, err := service.managedSizeEntry(t.Context(), filepath.Join(disk, "media", name), time.Now())
					if err == nil && found && entry.VerificationStart == work.verification.Started.UnixNano() && entry.Size == 8 {
						verifiedChild = child
					}
				}
				if verifiedChild != "" {
					break
				}
			}
			view, err := service.ManagedSizeStatus(t.Context(), scope)
			if verifiedChild == "" || err != nil || view.Size == nil || *view.Size != 11 || view.Status == "up_to_date" {
				var size int64
				if view.Size != nil {
					size = *view.Size
				}
				t.Fatalf("expected one child adjustment and pending verification: child=%q, root=%+v, size=%d, %v", verifiedChild, view, size, err)
			}
			generation := work.verification.Generation
			changeVerifiedFile := func(notify bool) {
				file := filepath.Join(disk, "media", filepath.Base(verifiedChild), "nested", "video")
				if err := os.WriteFile(file, []byte("twelve bytes"), 0600); err != nil {
					t.Fatal(err)
				}
				if notify {
					service.InvalidateFolderSizes(verifiedChild + "/nested/video")
				}
			}
			if test.changeFile == "before" {
				changeVerifiedFile(true)
				if checkpoint, err := manager.LoadFolderSizeVerification(t.Context(), scope); err != nil || len(checkpoint) != 0 {
					t.Fatalf("a known change left a saved checkpoint: %d bytes, %v", len(checkpoint), err)
				}
			}
			service.Close()
			if err := manager.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			if test.changeFile == "offline" {
				changeVerifiedFile(false)
			}
			service, manager = open()
			defer manager.Close(t.Context())
			defer service.Close()
			expectedSize := int64(16)
			if test.changeFile == "after" {
				changeVerifiedFile(true)
			}
			changed := test.changeFile != ""
			if changed {
				expectedSize = 20
			}
			work = service.nextManagedSize(time.Now().Add(time.Minute))
			if err := service.RefreshManagedSize(t.Context(), work, "resume", report, save); err != nil {
				t.Fatal(err)
			}
			service.FinishManagedSize(work, nil)
			view, err = service.ManagedSizeStatus(t.Context(), scope)
			if err != nil || view.Size == nil || *view.Size != expectedSize || view.Status != "up_to_date" || work.verification.Generation == generation {
				var size int64
				if view.Size != nil {
					size = *view.Size
				}
				t.Fatalf("reverified root: %+v, size=%d, generation=%s, previous=%s, updated=%d, %v",
					view, size, work.verification.Generation, generation, work.verification.Updated, err)
			}
			checkpoint, err := manager.LoadFolderSizeVerification(t.Context(), scope)
			if err != nil || len(checkpoint) != 0 {
				t.Fatalf("completed checkpoint was retained: %d bytes, %v", len(checkpoint), err)
			}
		})
	}
}

func TestManagedVerificationPrioritizesKnownChangesOnCompleteRoot(t *testing.T) {
	t.Parallel()
	service, _ := testService(t)
	defer service.Close()
	const scope = "/Files/media"
	service.RestoreManagedSizes(ManagedSizeSettings{Enabled: true, Roots: []string{scope}})
	root := service.managedSizes.roots[scope]
	root.complete, root.resuming = true, true
	root.verifyAt = time.Now().Add(-time.Minute)
	service.InvalidateFolderSizes(scope + "/later/changed-file")
	work := service.nextManagedSize(time.Now().Add(time.Minute))
	if work == nil || work.full || len(work.changes) != 1 || work.changes[0] != scope+"/later/changed-file" {
		t.Fatalf("pending periodic scan blocked the targeted refresh: %+v", work)
	}
	service.FinishManagedSize(work, nil)
	work = service.nextManagedSize(time.Now().Add(time.Minute))
	if work == nil || !work.full {
		t.Fatalf("periodic verification was not scheduled after the targeted refresh: %+v", work)
	}
}

func TestManagedRefreshReportsUnreadableDescendantsAndClearsAfterRepair(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged user to enforce directory permissions")
	}
	service, disk := testService(t)
	blocked := filepath.Join(disk, "media", "tv", "blocked")
	healthy := filepath.Join(disk, "media", "films")
	for _, directory := range []string{blocked, healthy} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "entry"), []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const scope = "/Files/media"
	const affected = scope + "/tv/blocked"
	var saved ManagedSizeSettings
	save := func(settings ManagedSizeSettings) error { saved = settings; return nil }
	if err := service.SetManagedSizesEnabled(true, save); err != nil {
		t.Fatal(err)
	}
	details, err := service.CalculateFolderSizes(t.Context(), scope, "manual")
	if err != nil || details.Size != 6 {
		t.Fatalf("initial total: %+v, %v", details, err)
	}
	if err := service.EnrollManagedSize(scope, false, details.ScanReport.Issues, save); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	refresh := func() error {
		t.Helper()
		service.InvalidateFolderSizes(affected)
		work := service.nextManagedSize(time.Now().Add(managedSizeDebounce + time.Second))
		if work == nil {
			t.Fatal("changed folder was not scheduled")
		}
		err := service.RefreshManagedSize(t.Context(), work, "refresh", func(ManagedSizeProgress) {}, save)
		service.FinishManagedSize(work, err)
		return err
	}
	if err := os.Chmod(blocked, 0); err != nil {
		t.Fatal(err)
	}
	if err := refresh(); err == nil {
		t.Fatal("refresh should report the incomplete result")
	}
	for _, selected := range []string{scope, scope + "/tv"} {
		status, err := service.ManagedSizeStatus(t.Context(), selected)
		if err != nil || status.Status != "attention" || len(status.Issues) != 1 ||
			status.Issues[0].Path != affected || !strings.Contains(status.Issues[0].Reason, "permission denied") ||
			status.Diagnostic != "Showing the last complete total." {
			t.Fatalf("status for %s: %+v, %v", selected, status, err)
		}
	}
	if report := saved.Issues[scope]; len(report.Entries) != 1 || report.Entries[0].Path != affected {
		t.Fatalf("saved issue report: %+v", report)
	}
	if status, err := service.ManagedSizeStatus(t.Context(), scope+"/films"); err != nil || status.Status == "attention" || len(status.Issues) != 0 {
		t.Fatalf("unaffected sibling: %+v, %v", status, err)
	}
	if err := os.Chmod(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	if status, err := service.ManagedSizeStatus(t.Context(), scope); err != nil || status.Status != "up_to_date" ||
		len(status.Issues) != 0 || len(saved.Issues[scope].Entries) != 0 {
		t.Fatalf("repaired folder: %+v, %v", status, err)
	}
}
