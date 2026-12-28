package filesystem

import (
	"slices"
	"testing"
	"time"
)

func TestManagedSizeScheduleListsTheNextFiveJobsBeforeTheyStart(t *testing.T) {
	service, _ := testService(t)
	now := time.Now()
	m := &service.managedSizes
	m.enabled.Store(true)
	m.roots = map[string]*managedSizeRoot{
		"/Files/active":   {due: now.Add(-time.Hour), work: &ManagedSizeWork{}},
		"/Files/changed":  {due: now.Add(-time.Minute), changes: map[string]struct{}{"/Files/changed": {}}},
		"/Files/periodic": {due: now.Add(-2 * time.Minute)},
		"/Files/alpha":    {due: now.Add(time.Hour)},
		"/Files/beta":     {due: now.Add(time.Hour)},
		"/Files/later":    {due: now.Add(2 * time.Hour), changes: map[string]struct{}{"/Files/later": {}}},
		"/Files/last":     {due: now.Add(3 * time.Hour)},
	}
	assertSchedule := func(want []string) {
		t.Helper()
		jobs, err := service.ManagedSizeSchedule(t.Context(), now)
		if err != nil {
			t.Fatal(err)
		}
		var roots []string
		for _, job := range jobs {
			roots = append(roots, job.Root)
			if !job.DueAt.Equal(m.roots[job.Root].due) {
				t.Fatalf("unexpected due time for %s: %s", job.Root, job.DueAt)
			}
		}
		if !slices.Equal(roots, want) {
			t.Fatalf("schedule = %v, want %v", roots, want)
		}
	}
	assertSchedule([]string{"/Files/changed", "/Files/periodic", "/Files/alpha", "/Files/beta", "/Files/later"})
	work := service.nextManagedSize(now)
	if work == nil || work.Path != "/Files/changed" {
		t.Fatalf("scheduler chose a different job: %+v", work)
	}
	assertSchedule([]string{"/Files/periodic", "/Files/alpha", "/Files/beta", "/Files/later", "/Files/last"})
	m.enabled.Store(false)
	assertSchedule(nil)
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
	jobs, err := service.ManagedSizeSchedule(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	gate := service.managedSizes.roots[overdue].due
	if len(jobs) != 2 || jobs[0].Root != overdue || !jobs[0].DueAt.Equal(gate) ||
		jobs[1].Root != queuedTestScope || !jobs[1].DueAt.Equal(future) {
		t.Fatalf("unexpected restored schedule: %+v", jobs)
	}
	if work := service.nextManagedSize(now); work != nil {
		t.Fatalf("reading the schedule should not release the startup gate: %+v", work)
	}
}
