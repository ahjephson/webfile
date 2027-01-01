package operations

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"webfile/internal/taskcontrol"
)

func TestPausedManualFolderSizeReleasesTheRegularQueue(t *testing.T) {
	manager := New(1)
	defer manager.Close(t.Context())
	started, checkpoint := make(chan struct{}), make(chan struct{})
	job := manager.StartTask(FolderSizeJobKind, []string{"/Files/media"}, "", TaskOptions{
		Cancellable: true, Paths: []string{"/data/media"},
	}, func(ctx context.Context, _ Reporter) error {
		close(started)
		select {
		case <-checkpoint:
		case <-ctx.Done():
			return ctx.Err()
		}
		local := taskcontrol.SharePause(context.Background(), ctx)
		return taskcontrol.Wait(taskcontrol.OnPark(local, func() {}))
	})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("manual calculation did not start")
	}
	if _, err := manager.SetPaused(job.ID, true); err != nil {
		t.Fatal(err)
	}
	defer manager.SetPaused(job.ID, false)
	close(checkpoint)
	copy := manager.StartTask("copy", []string{"/Files/documents"}, "", TaskOptions{
		Paths: []string{"/data/documents"},
	}, func(context.Context, Reporter) error { return nil })
	waitForState(t, manager, copy.ID, StateCompleted)
	if op, _ := manager.Get(job.ID); !op.Paused || op.State != StateRunning {
		t.Fatalf("manual calculation should still be paused: %+v", op)
	}
	if _, err := manager.SetPaused(job.ID, false); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, job.ID, StateCompleted)
}

func TestFolderCheckDetailsSurviveJobHistoryReload(t *testing.T) {
	database := filepath.Join(t.TempDir(), "tasks.db")
	manager, err := Open(database, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	check := FolderCheck{Folder: "/Files/media/TV", Reason: "change", Changed: "/Files/media/TV/episode"}
	upcoming := []string{"/Files/media/Films"}
	reported, finish := make(chan struct{}), make(chan struct{})
	job := manager.Start(ManagedSizeJobKind, []string{"/Files/media"}, "", func(ctx context.Context, reporter Reporter) error {
		reporter.Report(ProgressUpdate{Phase: "refreshing", FolderCheck: &check, UpcomingFolderChecks: upcoming})
		close(reported)
		select {
		case <-finish:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	select {
	case <-reported:
	case <-time.After(2 * time.Second):
		t.Fatal("folder check did not report progress")
	}
	live, _ := manager.Get(job.ID)
	close(finish)
	if !slices.Equal(live.UpcomingFolderChecks, upcoming) {
		t.Errorf("upcoming folder checks missing from live job: %+v", live)
	}
	waitForState(t, manager, job.ID, StateCompleted)
	if finished, _ := manager.Get(job.ID); len(finished.UpcomingFolderChecks) != 0 {
		t.Errorf("completed job still shows upcoming folder checks: %+v", finished)
	}
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(database, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close(t.Context())
	stored, ok := reopened.Get(job.ID)
	if !ok || stored.FolderCheck == nil || *stored.FolderCheck != check {
		t.Fatalf("folder check details did not survive history reload: %+v", stored)
	}
	if len(stored.UpcomingFolderChecks) != 0 {
		t.Fatalf("upcoming folder checks survived history reload: %+v", stored)
	}
}

func TestManagedSizeBatchesYieldToAnotherRootUnderTheSameJobID(t *testing.T) {
	manager, err := Open(filepath.Join(t.TempDir(), "tasks.db"), 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	getOrder := make(chan string, 3)
	resume := make(chan struct{})
	first := manager.Start(ManagedSizeJobKind, []string{"/Files/first"}, "", func(ctx context.Context, reporter Reporter) error {
		current, _ := manager.Get(reporter.ID())
		if current.ItemsDone == 1 {
			getOrder <- "first finished"
			return nil
		}
		getOrder <- "first checkpoint"
		select {
		case <-resume:
		case <-ctx.Done():
			return ctx.Err()
		}
		if !reporter.ManagedSizeJobWaiting() {
			t.Error("the other root wasn't waiting for this batch")
		}
		reporter.Report(ProgressUpdate{Phase: "refreshing", ItemsDone: 1, Message: "1 directory updated"})
		return ErrYieldMaintenance
	})
	second := manager.Start(ManagedSizeJobKind, []string{"/Files/second"}, "", func(context.Context, Reporter) error {
		waiting, _ := manager.Get(first.ID)
		if waiting.State != StateQueued || !waiting.MaintenanceYielded {
			t.Errorf("waiting refresh should still be described as started: %+v", waiting)
		}
		getOrder <- "second finished"
		return nil
	})
	close(resume)
	waitForState(t, manager, first.ID, StateCompleted)
	waitForState(t, manager, second.ID, StateCompleted)
	if got := []string{<-getOrder, <-getOrder, <-getOrder}; !slices.Equal(got, []string{"first checkpoint", "second finished", "first finished"}) {
		t.Fatalf("managed size execution order: %v", got)
	}
	var transitions int
	if err := manager.store.db.QueryRow("SELECT count(*) FROM task_events WHERE task_id=? AND phase IN ('queued','running')", first.ID).Scan(&transitions); err != nil {
		t.Fatal(err)
	}
	if transitions != 2 {
		t.Fatalf("internal batch transition added a lifecycle event: %d", transitions)
	}
}

func TestMaintenanceJobsUseSeparateSlotsAndFileHistoryClearPreservesThem(t *testing.T) {
	manager := New(1)
	defer manager.Close(t.Context())
	release := make(chan struct{})
	hold := func(ctx context.Context, _ Reporter) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	thumb := manager.Start(ThumbnailScanJobKind, []string{"/Files/videos"}, "", hold)
	duplicate := manager.Start(ThumbnailScanJobKind, []string{"/Files/videos"}, "", hold)
	queued := manager.Start(ThumbnailScanJobKind, []string{"/Files/other"}, "", hold)
	sizes := manager.Start(ManagedSizeJobKind, []string{"/Files/videos"}, "", hold)
	move := manager.Start("move", []string{"/Files/videos"}, "/Files/archive", hold)
	if duplicate.ID != thumb.ID || queued.State != StateQueued || thumb.State != StateRunning ||
		sizes.State != StateRunning || move.State != StateRunning {
		t.Fatalf("unexpected slot state: thumbnail=%s duplicate=%s queued=%s sizes=%s move=%s",
			thumb.State, duplicate.State, queued.State, sizes.State, move.State)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		finished := 0
		for _, operation := range manager.List() {
			if operation.State == StateCompleted {
				finished++
			}
		}
		if finished == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("all jobs and the file task should have completed")
		}
		time.Sleep(time.Millisecond)
	}
	if count, err := manager.ClearFileTaskHistory(); count != 1 || err != nil {
		t.Fatalf("cleared %d file tasks, err=%v", count, err)
	}
	if got := manager.List(); len(got) != 3 {
		t.Fatalf("file-task history clearing removed a maintenance job: %+v", got)
	}
}
