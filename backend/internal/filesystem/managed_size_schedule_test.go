package filesystem

import (
	"testing"
	"time"

	"webfile/internal/foldersizecache"
)

func TestManagedSizeScheduleListsFiveSubfoldersUnderOneManagedRoot(t *testing.T) {
	disk := t.TempDir()
	for _, folder := range []string{"changed", "periodic", "albums", "films", "photos", "series", "later-change"} {
		writeManagedQueueFile(t, disk, folder+"/sample", 1)
	}
	service, manager, save := openManagedQueueTest(t, disk, t.TempDir(), true)
	defer closeManagedQueueTest(t, service, manager)
	runManagedQueueTest(t, service, save, func(ManagedSizeProgress) {})

	now := time.Now()
	dueTimes := map[string]time.Time{
		"changed": now.Add(-time.Minute), "periodic": now.Add(-2 * time.Minute), "albums": now.Add(time.Hour),
		"films": now.Add(2 * time.Hour), "photos": now.Add(3 * time.Hour), "series": now.Add(4 * time.Hour), "later-change": now.Add(5 * time.Hour),
	}
	for name, due := range dueTimes {
		path := queuedTestScope + "/" + name
		if err := manager.SaveManagedSizeBatch(t.Context(), queuedTestScope, foldersizecache.CheckBatch{Folder: path, NextDue: due}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"changed", "later-change"} {
		if err := manager.MarkManagedSizeChange(t.Context(), queuedTestScope, queuedTestScope+"/"+name+"/sample", dueTimes[name]); err != nil {
			t.Fatal(err)
		}
	}
	service.managedSizes.roots[queuedTestScope].due = dueTimes["periodic"]

	assertSchedule := func(want ...string) {
		t.Helper()
		checks, err := service.ManagedSizeSchedule(t.Context(), now)
		if err != nil {
			t.Fatal(err)
		}
		if len(checks) != len(want) {
			t.Fatalf("schedule = %+v, want folders %v", checks, want)
		}
		for i, folder := range want {
			if check := checks[i]; check.Path != queuedTestScope+"/"+folder || !check.DueAt.Equal(dueTimes[folder]) {
				t.Fatalf("check %d = %+v, want %s at %s", i, check, folder, dueTimes[folder])
			}
		}
	}
	assertSchedule("changed", "periodic", "albums", "films", "photos")
	work := service.nextManagedSize(now)
	if work == nil {
		t.Fatal("refresh did not start")
	}
	first, err := manager.NextManagedSizeFolder(t.Context(), work.Path, now)
	if err != nil || first.Path != queuedTestScope+"/changed" {
		t.Fatalf("preview disagreed with the worker: %+v, %v", first, err)
	}
	scan := managedSizeScan{service: service, work: work}
	if err := scan.setCurrent(first.Path); err != nil {
		t.Fatal(err)
	}
	assertSchedule("periodic", "albums", "films", "photos", "series")
	service.managedSizes.enabled.Store(false)
	assertSchedule()
}

func TestManagedSizeScheduleReadsPersistedDueTimesBeforeStartup(t *testing.T) {
	service, manager, _ := openManagedQueueTest(t, t.TempDir(), t.TempDir(), true)
	defer closeManagedQueueTest(t, service, manager)
	const overdue = "/Files/overdue"
	service.RestoreManagedSizes(ManagedSizeSettings{Enabled: true, Roots: []string{queuedTestScope, overdue}})
	now := time.Now()
	future := now.Add(4 * time.Hour)
	if err := manager.EnsureManagedSizeQueue(t.Context(), queuedTestScope, "media", future); err != nil {
		t.Fatal(err)
	}
	if err := manager.EnsureManagedSizeQueue(t.Context(), overdue, "overdue", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	checks, err := service.ManagedSizeSchedule(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	gate := service.managedSizes.roots[overdue].due
	if len(checks) != 2 || checks[0].Path != overdue || !checks[0].DueAt.Equal(gate) ||
		checks[1].Path != queuedTestScope || !checks[1].DueAt.Equal(future) {
		t.Fatalf("unexpected restored schedule: %+v", checks)
	}
	if work := service.nextManagedSize(now); work != nil {
		t.Fatalf("reading the schedule should not release the startup gate: %+v", work)
	}
}
