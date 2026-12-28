package operations

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/clienterror"
)

func TestAdmissionRequiresDurableHistoryAndPreservesPreviousUndo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	manager, err := Open(path, 50, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	first := manager.Start("copy", []string{"/Files/one"}, "/Files/two", func(_ context.Context, r Reporter) error {
		journal, err := r.UndoJournalPath()
		if err != nil {
			return err
		}
		if err := os.WriteFile(journal, []byte("test journal"), 0600); err != nil {
			return err
		}
		return r.SetUndo(map[string]string{"output": "/Files/two/one"}, "")
	})
	waitForState(t, manager, first.ID, StateCompleted)
	if _, err := manager.store.db.Exec(`CREATE TRIGGER refuse_admission BEFORE INSERT ON tasks
WHEN NEW.state = 'queued' BEGIN SELECT RAISE(ABORT, 'task insert unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	move := manager.Start("move", []string{"/Files/three"}, "/Files/two", func(context.Context, Reporter) error {
		t.Error("a move ran without durable admission")
		return nil
	})
	if move.State != StateFailed || len(move.Diagnostics) != 1 || !strings.Contains(move.Diagnostics[0].Detail, "could not save the task") {
		t.Fatalf("task admission failure was not surfaced: %+v", move)
	}
	upload, _ := manager.QueueExternal("upload-test", "upload", []string{"/Files/new"}, "/Files/new", 0, 4, "attempt")
	if upload.State != StateFailed {
		t.Fatalf("an upload was queued without durable admission: %+v", upload)
	}
	undo := manager.StartTask("undo_copy", first.Sources, first.Destination, TaskOptions{UndoSource: first.ID}, func(context.Context, Reporter) error {
		t.Error("Undo ran without durable admission")
		return nil
	})
	if undo.State != StateFailed || undo.Error == UndoUnavailable {
		t.Fatalf("Undo admission did not expose the persistence failure: %+v", undo)
	}
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path, 50, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close(t.Context())
	if saved, ok := reopened.Get(move.ID); !ok || saved.State != StateFailed {
		t.Fatalf("rejected move history did not survive restart: %+v", saved)
	}
	if saved, ok := reopened.Get(first.ID); !ok || !saved.UndoAvailable {
		t.Fatalf("rejected work cleared previously available Undo: %+v", saved)
	}
}

func TestCalculateSizeUsesJobRetentionAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	manager, err := Open(path, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	run := func(context.Context, Reporter) error { return nil }
	fileTask := manager.Start("delete", []string{"/Files/old"}, "", run)
	waitForState(t, manager, fileTask.ID, StateCompleted)
	ids := []string{fileTask.ID}
	for _, source := range []string{"/Files/one", "/Files/two", "/Files/three"} {
		job := manager.Start(FolderSizeJobKind, []string{source}, "", run)
		waitForState(t, manager, job.ID, StateCompleted)
		ids = append(ids, job.ID)
	}
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close(t.Context())
	for _, id := range ids {
		if _, ok := reopened.Get(id); !ok {
			t.Errorf("count-based trimming removed %s", id)
		}
	}
}

func TestCalculateSizeExpiresOnReadWithoutWorkerActivity(t *testing.T) {
	manager := New(100)
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	now := time.Now()
	for _, kind := range []string{FolderSizeJobKind, ThumbnailScanJobKind, ManagedSizeJobKind} {
		manager.records[kind] = &record{op: Operation{ID: kind, Kind: kind, State: StateCompleted, UpdatedAt: now.Add(-31 * 24 * time.Hour)}}
	}
	manager.records["recent"] = &record{op: Operation{ID: "recent", Kind: FolderSizeJobKind, State: StateCompleted, UpdatedAt: now}}
	if result := manager.List(); len(result) != 1 || result[0].ID != "recent" {
		t.Fatalf("expected only the recent calculation: %+v", result)
	}
}

func TestHistoryLimitCountsOnlyFinishedTasks(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		t.Run(fmt.Sprintf("persistent=%v", persistent), func(t *testing.T) {
			manager := New(3)
			if persistent {
				var err error
				manager, err = Open(filepath.Join(t.TempDir(), "tasks.db"), 3, 2)
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { _ = manager.Close(context.Background()) })
			for index := 0; index < 3; index++ {
				manager.UpsertExternal(fmt.Sprintf("finished-%d", index), "upload", nil, "", StateCompleted, 1, 1, 1, 1, "done", "")
			}
			for index := 0; index < 7; index++ {
				manager.UpsertExternal(fmt.Sprintf("active-%d", index), "upload", nil, "", StateRunning, 0, 1, 0, 1, "active", "")
			}
			if got := len(manager.List()); got != 10 {
				t.Fatalf("active tasks consumed history allowance: got %d records, want 10", got)
			}
			manager.UpsertExternal("newest", "upload", nil, "", StateCompleted, 1, 1, 1, 1, "done", "")
			if _, exists := manager.Get("finished-0"); exists {
				t.Fatal("oldest finished task was not evicted")
			}
			if got := len(manager.List()); got != 10 {
				t.Fatalf("retained %d records, want 3 finished plus 7 active", got)
			}
			if persistent {
				stored, err := manager.store.List(100)
				if err != nil || len(stored) != 10 {
					t.Fatalf("persistent retention disagrees: %d %v", len(stored), err)
				}
			}
		})
	}
}

func TestRestartRecoversAllActiveTasksBeyondHistoryLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	states := []State{StateQueued, StatePreparing, StateAwaitingInput, StateRunning, StateCancelling, StateCleaningUp}
	for index := 0; index < 115; index++ {
		state := StateCompleted
		if index < 105 {
			state = states[index%len(states)]
		}
		started := now.Add(time.Duration(index) * time.Second)
		op := Operation{ID: fmt.Sprintf("task-%d", index), Kind: "upload", State: state, StartedAt: started, UpdatedAt: started, Cancellable: true}
		if state == StateAwaitingInput {
			op.Input = []byte(`{"revision":1}`)
		}
		if err := store.Upsert(op, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err := Open(path, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	stored, err := manager.store.List(1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range stored {
		if activeState(operation.State) {
			t.Fatalf("task %s was left %s after restart", operation.ID, operation.State)
		}
		if operation.State == StateInterrupted && (operation.Cancellable || operation.FinishedAt == nil || len(operation.Input) != 0) {
			t.Fatalf("invalid interrupted task: %#v", operation)
		}
	}
	if len(stored) != 100 || len(manager.List()) != 100 {
		t.Fatalf("finished retention after recovery: database=%d memory=%d", len(stored), len(manager.List()))
	}
	if manager.automaticID != "" || manager.manualID != "" || len(manager.queue) != 0 {
		t.Fatal("recovered tasks were scheduled for replay")
	}
}

func TestHistoryCleanupFailureRetainsPersistentRecordForRetry(t *testing.T) {
	manager, err := Open(filepath.Join(t.TempDir(), "tasks.db"), 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	failed := true
	manager.SetHistoryCleanup(func(operation Operation) error {
		if failed {
			return errors.New("temporary cleanup failure")
		}
		return nil
	})
	manager.UpsertExternal("old", "archive", nil, "", StateCompleted, 1, 1, 1, 1, "done", "")
	manager.UpsertExternal("new", "upload", nil, "", StateCompleted, 1, 1, 1, 1, "done", "")
	if _, ok := manager.Get("old"); !ok {
		t.Fatal("failed cleanup lost its record")
	}
	stored, err := manager.store.List(10)
	if err != nil || len(stored) != 2 {
		t.Fatalf("persistent retry records: %v %v", stored, err)
	}
	failed = false
	manager.UpsertExternal("new", "upload", nil, "", StateCompleted, 1, 1, 1, 1, "done", "")
	if _, ok := manager.Get("old"); ok {
		t.Fatal("successful retry did not evict old record")
	}
	stored, err = manager.store.List(10)
	if err != nil || len(stored) != 1 || stored[0].ID != "new" {
		t.Fatalf("persistent eviction: %v %v", stored, err)
	}
}

func TestOperationCompletesAndReportsProgress(t *testing.T) {
	manager := New(10)
	updates, cancel := manager.Subscribe()
	defer cancel()

	op := manager.Start("copy", []string{"/a"}, "/b", func(ctx context.Context, reporter Reporter) error {
		reporter.Update(5, 10, 1, 2, "copying")
		reporter.Update(10, 10, 2, 2, "done")
		return nil
	})

	deadline := time.After(2 * time.Second)
	for {
		select {
		case update := <-updates:
			if update.ID == op.ID && update.State == StateCompleted {
				if update.BytesDone != 10 || update.ItemsDone != 2 {
					t.Fatalf("unexpected progress: %#v", update)
				}
				return
			}
		case <-deadline:
			t.Fatal("operation did not complete")
		}
	}
}

func TestCopyingOperationRetainsTransferRateThroughFlush(t *testing.T) {
	manager := New(10)
	updates, cancel := manager.Subscribe()
	defer cancel()

	op := manager.Start("copy", []string{"/a"}, "/b", func(_ context.Context, reporter Reporter) error {
		reporter.UpdatePhase("copying", 0, 100, 0, 1, "Copying a")
		manager.mu.Lock()
		manager.records[reporter.ID()].rateSamples[0].at = time.Now().Add(-time.Second)
		manager.mu.Unlock()
		reporter.UpdatePhase("copying", 50, 100, 0, 1, "Copying a")
		// Simulate the next broadcast interval without a wall-clock sleep.
		manager.mu.Lock()
		manager.records[reporter.ID()].lastBroadcast = time.Time{}
		manager.mu.Unlock()
		reporter.UpdatePhase("copying", 100, 100, 0, 1, "Copying a")
		manager.mu.Lock()
		manager.records[reporter.ID()].lastBroadcast = time.Time{}
		manager.mu.Unlock()
		reporter.UpdatePhase("flushing", 100, 100, 0, 1, "Copying a")
		return nil
	})

	foundRate := false
	foundFlushRate := false
	deadline := time.After(2 * time.Second)
	for {
		select {
		case update := <-updates:
			if update.ID != op.ID {
				continue
			}
			if update.Phase == "copying" && update.BytesPerSecond != nil {
				foundRate = *update.BytesPerSecond > 0
			}
			if update.Phase == "flushing" && update.BytesPerSecond != nil {
				foundFlushRate = true
			}
			if update.State == StateCompleted {
				if !foundRate || !foundFlushRate || update.BytesPerSecond != nil {
					t.Fatalf("rate lifecycle missing: copying=%v flushing=%v completed=%v", foundRate, foundFlushRate, update.BytesPerSecond)
				}
				return
			}
		case <-deadline:
			t.Fatal("operation did not complete")
		}
	}
}

func TestProgressUnitAndPhaseChangesBroadcastAtomically(t *testing.T) {
	manager := New(10)
	updates, cancel := manager.Subscribe()
	defer cancel()
	manager.Start("extract", []string{"/archive"}, "/output", func(_ context.Context, reporter Reporter) error {
		reporter.Report(ProgressUpdate{
			Phase: "extracting", Message: "Extracting archive",
			ProgressDone: 64, ProgressTotal: 100, ProgressUnit: ProgressUnitPercent,
		})
		reporter.Report(ProgressUpdate{Phase: "validating", Message: "Validating extracted files"})
		return nil
	})
	foundPercent := false
	foundValidation := false
	deadline := time.After(2 * time.Second)
	for {
		select {
		case update := <-updates:
			if update.Phase == "extracting" {
				foundPercent = true
				if update.ProgressDone != 64 || update.ProgressTotal != 100 || update.ProgressUnit != ProgressUnitPercent {
					t.Fatalf("unexpected extraction progress: %#v", update)
				}
				if update.BytesDone != 0 || update.BytesTotal != 0 {
					t.Fatalf("percentage was reported as bytes: %#v", update)
				}
			}
			if update.Phase == "validating" {
				foundValidation = true
				if update.ProgressTotal != 0 || update.ProgressUnit != "" {
					t.Fatalf("validation retained stale progress: %#v", update)
				}
			}
			if update.State == StateCompleted {
				if !foundPercent || !foundValidation {
					t.Fatalf("missing phase broadcasts: percent=%v validation=%v", foundPercent, foundValidation)
				}
				return
			}
		case <-deadline:
			t.Fatal("operation did not complete")
		}
	}
}

func TestOperationCanBeCancelled(t *testing.T) {
	manager := New(10)
	started := make(chan struct{})
	op := manager.Start("copy", nil, "", func(ctx context.Context, reporter Reporter) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	if !manager.Cancel(op.ID) {
		t.Fatal("expected cancel to succeed")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, current := range manager.List() {
			if current.ID == op.ID && current.State == StateCancelled {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("operation did not become cancelled")
}

func TestCancellationCleanupFailureReportsRecoveryInsteadOfCancelled(t *testing.T) {
	manager, err := Open(filepath.Join(t.TempDir(), "tasks.db"), 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background())
	started := make(chan struct{})
	recovery := errors.New("rollback incomplete; recovery files retained at /private/stage")
	op := manager.StartTask("extract", nil, "", TaskOptions{
		Cancellable: true,
		Cleanup:     func(context.Context, Operation) error { return recovery },
	}, func(ctx context.Context, reporter Reporter) error {
		close(started)
		<-ctx.Done()
		return errors.Join(ctx.Err(), recovery)
	})
	<-started
	if !manager.Cancel(op.ID) {
		t.Fatal("cancel failed")
	}
	finished := waitForState(t, manager, op.ID, StateFailed)
	if finished.Error != string(clienterror.Unknown) || finished.CleanupError != string(clienterror.Cleanup) {
		t.Fatalf("unsafe or missing recovery message: %#v", finished)
	}
	stored, err := manager.store.List(10)
	if err != nil || len(stored) != 1 || stored[0].Error != finished.Error || stored[0].CleanupError != finished.CleanupError {
		t.Fatalf("recovery details not persisted: %#v %v", stored, err)
	}
}

func TestFailedOperationStoresError(t *testing.T) {
	manager := New(10)
	want := errors.New("boom")
	op := manager.Start("copy", nil, "", func(context.Context, Reporter) error { return want })
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, current := range manager.List() {
			if current.ID == op.ID && current.State == StateFailed {
				if current.Error != string(clienterror.Unknown) {
					t.Fatalf("got error %q", current.Error)
				}
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("operation did not fail")
}

func TestTasksQueueAtConfiguredConcurrency(t *testing.T) {
	manager := newManager(nil, 10, 1)
	firstStarted := make(chan struct{})
	firstRelease := make(chan struct{})
	secondStarted := make(chan struct{})
	manager.Start("copy", nil, "", func(context.Context, Reporter) error {
		close(firstStarted)
		<-firstRelease
		return nil
	})
	<-firstStarted
	second := manager.Start("copy", nil, "", func(context.Context, Reporter) error {
		close(secondStarted)
		return nil
	})

	for _, operation := range manager.List() {
		if operation.ID == second.ID && operation.State != StateQueued {
			t.Fatalf("second task state is %q, want %q", operation.State, StateQueued)
		}
	}
	select {
	case <-secondStarted:
		t.Fatal("second task started before the first completed")
	default:
	}

	close(firstRelease)
	select {
	case <-secondStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("second task did not start after capacity became available")
	}
}

func TestEarlyTaskKeepsItsQueuePositionOnFallback(t *testing.T) {
	manager := newManager(nil, 10, 1)
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	block := func(ctx context.Context, _ Reporter) error {
		<-ctx.Done()
		return ctx.Err()
	}
	options := TaskOptions{Paths: []string{"/copy"}, Cancellable: true}
	first := manager.StartTask("copy", nil, "", options, block)
	second := manager.StartTask("copy", nil, "", options, block)
	fallback := make(chan struct{})
	early := manager.StartTask("move", nil, "", TaskOptions{
		Paths: []string{"/move"},
		RunEarly: func(ctx context.Context, _ Reporter) error {
			select {
			case <-fallback:
				return ErrUseRegularQueue
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}, block)
	last := manager.StartTask("move", nil, "", TaskOptions{Paths: []string{"/later"}}, block)
	if early.State != StateRunning || last.QueuePosition != 2 {
		t.Fatalf("early move should run without occupying a queue position: early=%+v last=%+v", early, last)
	}
	close(fallback)
	if op := waitForState(t, manager, early.ID, StateQueued); op.QueuePosition != 2 {
		t.Fatalf("move did not return to its original queue position: %+v", op)
	}
	if op, _ := manager.Get(last.ID); op.QueuePosition != 3 {
		t.Fatalf("later task jumped the queue: %+v", op)
	}
	if !manager.Cancel(first.ID) {
		t.Fatal("could not release the regular slot")
	}
	waitForState(t, manager, second.ID, StateRunning)
	if !manager.Cancel(second.ID) {
		t.Fatal("could not release the regular slot again")
	}
	waitForState(t, manager, early.ID, StateRunning)
}

func TestOnlyOneRegularTaskStartsAutomatically(t *testing.T) {
	manager := newManager(nil, 10, 2)
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	block := func(ctx context.Context, _ Reporter) error {
		<-ctx.Done()
		return ctx.Err()
	}
	copy := manager.StartTask("copy", nil, "", TaskOptions{Paths: []string{"/copy"}, Cancellable: true}, block)
	earlier := manager.StartTask("copy", nil, "", TaskOptions{Paths: []string{"/archive/file"}}, block)
	extract := manager.StartTask("extract", nil, "", TaskOptions{Paths: []string{"/extract"}}, block)
	archive := manager.StartTask("archive", nil, "", TaskOptions{Paths: []string{"/archive"}, Cancellable: true}, block)
	if copy.State != StateRunning || earlier.State != StateQueued || earlier.QueuePosition != 1 || extract.State != StateQueued || extract.QueuePosition != 2 || archive.State != StateQueued || archive.QueuePosition != 3 {
		t.Fatalf("expected one running task and three queued tasks: %s, %s, %s, %s", copy.State, earlier.State, extract.State, archive.State)
	}
	if op, err := manager.StartNow(archive.ID); err != nil || op.State != StateRunning {
		t.Fatalf("could not explicitly start the queued archive: %+v %v", op, err)
	}
	if _, err := manager.StartNow(extract.ID); !errors.Is(err, errTaskSlotsBusy) {
		t.Fatalf("both regular slots should be occupied: %v", err)
	}
	if !manager.Cancel(copy.ID) {
		t.Fatal("could not free the automatic slot")
	}
	waitForState(t, manager, extract.ID, StateRunning)
	waitForState(t, manager, archive.ID, StateRunning)
	if op, _ := manager.Get(earlier.ID); op.State != StateQueued || op.QueuePosition != 1 {
		t.Fatalf("earlier task should wait for the running archive and keep its queue position: %+v", op)
	}
}

func TestQueuedTasksCanBeReordered(t *testing.T) {
	manager := newManager(nil, 10, 2)
	firstStarted := make(chan struct{})
	firstRelease := make(chan struct{})
	secondStarted := make(chan struct{})
	thirdStarted := make(chan struct{})
	manager.Start("extract", nil, "", func(context.Context, Reporter) error {
		close(firstStarted)
		<-firstRelease
		return nil
	})
	<-firstStarted
	second := manager.Start("extract", []string{"/second"}, "", func(context.Context, Reporter) error {
		close(secondStarted)
		return nil
	})
	job := manager.Start(FolderSizeJobKind, []string{"/size"}, "", func(context.Context, Reporter) error {
		return nil
	})
	third := manager.Start("extract", []string{"/third"}, "", func(context.Context, Reporter) error {
		close(thirdStarted)
		return nil
	})

	if third.QueuePosition != 2 || job.QueuePosition != 1 {
		t.Fatalf("file tasks and jobs must have their own queue positions: task=%d job=%d", third.QueuePosition, job.QueuePosition)
	}
	if _, moved := manager.MoveQueued(second.ID, -1); moved {
		t.Fatal("first file task moved ahead of its queue")
	}
	if _, moved := manager.MoveQueued(third.ID, -1); !moved {
		t.Fatal("third task was not moved up")
	}
	if _, moved := manager.MoveQueued(second.ID, 1); moved {
		t.Fatal("last file task moved past its queue")
	}
	if op, _ := manager.Get(job.ID); op.QueuePosition != 1 {
		t.Fatalf("moving a file task changed the job's queue position: %d", op.QueuePosition)
	}
	for _, operation := range manager.List() {
		if operation.ID == third.ID && operation.QueuePosition != 1 {
			t.Fatalf("third queue position=%d, want 1", operation.QueuePosition)
		}
		if operation.ID == second.ID && operation.QueuePosition != 2 {
			t.Fatalf("second queue position=%d, want 2", operation.QueuePosition)
		}
	}
	close(firstRelease)
	select {
	case <-thirdStarted:
	case <-secondStarted:
		t.Fatal("second task started before reordered third task")
	case <-time.After(2 * time.Second):
		t.Fatal("reordered task did not start")
	}
}

func TestLargeQueuePositionsDoNotCrowdOutTaskCompletions(t *testing.T) {
	manager := New(100)
	defer manager.Close(t.Context())
	release := make(chan struct{})
	first := manager.Start("extract", nil, "", func(ctx context.Context, _ Reporter) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	block := func(ctx context.Context, _ Reporter) error {
		<-ctx.Done()
		return ctx.Err()
	}
	next := manager.Start("extract", nil, "", block)
	var last Operation
	for range 398 {
		last = manager.Start("extract", nil, "", block)
	}
	if last.QueuePosition != 399 {
		t.Fatalf("last archive has queue position %d, want 399", last.QueuePosition)
	}
	updates, queueChanged, overflow, unsubscribe := manager.SubscribeRealtime()
	defer unsubscribe()

	close(release)
	waitForState(t, manager, next.ID, StateRunning)
	select {
	case completed := <-updates:
		if completed.ID != first.ID || completed.State != StateCompleted {
			t.Fatalf("expected the first archive's completion, got %s (%s)", completed.ID, completed.State)
		}
	default:
		t.Fatal("missing completion event")
	}
	select {
	case started := <-updates:
		if started.ID != next.ID || started.State != StateRunning {
			t.Fatalf("expected the next archive to start, got %s (%s)", started.ID, started.State)
		}
	default:
		t.Fatal("missing next archive's start event")
	}
	if len(updates) != 0 || len(overflow) != 0 || len(queueChanged) != 1 {
		t.Fatalf("expected a single queue invalidation, got %d task updates, %d overflow signals and %d queue signals",
			len(updates), len(overflow), len(queueChanged))
	}
	if current, _ := manager.Get(last.ID); current.QueuePosition != 398 {
		t.Fatalf("last archive's live queue position = %d, want 398", current.QueuePosition)
	}
}

func TestTaskSubscriberSignalsOverflow(t *testing.T) {
	manager := New(100)
	defer manager.Close(t.Context())
	updates, _, overflow, unsubscribe := manager.SubscribeRealtime()
	defer unsubscribe()
	manager.mu.Lock()
	for index := range cap(updates) + 10 {
		manager.broadcastLocked(Operation{ID: fmt.Sprint(index), State: StateCompleted})
	}
	manager.mu.Unlock()
	select {
	case <-overflow:
	default:
		t.Fatal("subscriber was not notified of dropped task updates")
	}
	if len(overflow) != 0 || len(updates) != cap(updates) {
		t.Fatalf("expected bounded updates and one coalesced overflow signal, got %d updates and %d more signals",
			len(updates), len(overflow))
	}
}

func TestQueuedTaskCanBeCancelledWithoutRunning(t *testing.T) {
	manager := newManager(nil, 10, 1)
	firstStarted := make(chan struct{})
	firstRelease := make(chan struct{})
	secondStarted := make(chan struct{})
	manager.Start("copy", nil, "", func(context.Context, Reporter) error {
		close(firstStarted)
		<-firstRelease
		return nil
	})
	<-firstStarted
	second := manager.Start("copy", nil, "", func(context.Context, Reporter) error {
		close(secondStarted)
		return nil
	})

	if !manager.Cancel(second.ID) {
		t.Fatal("expected queued cancellation to succeed")
	}
	close(firstRelease)
	time.Sleep(50 * time.Millisecond)
	select {
	case <-secondStarted:
		t.Fatal("cancelled queued task was run")
	default:
	}
	for _, operation := range manager.List() {
		if operation.ID == second.ID && operation.State != StateCancelled {
			t.Fatalf("cancelled task state is %q, want %q", operation.State, StateCancelled)
		}
	}
}

func TestTaskHistoryPersistsAndRunningTasksBecomeInterrupted(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "tasks.db")
	store, err := OpenStore(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)
	operation := Operation{
		ID:          "ID",
		Kind:        "copy",
		Sources:     []string{"/Source"},
		Destination: "/Destination",
		State:       StateRunning,
		Phase:       "transferring",
		Message:     "Copying",
		Cancellable: true,
		StartedAt:   now,
		UpdatedAt:   now,
	}
	if err := store.Upsert(operation, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err := Open(databasePath, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	operations := manager.List()
	if len(operations) != 1 {
		t.Fatalf("got %d operations, want 1", len(operations))
	}
	if operations[0].State != StateInterrupted {
		t.Fatalf("state is %q, want %q", operations[0].State, StateInterrupted)
	}
	if operations[0].FinishedAt == nil {
		t.Fatal("interrupted task has no finished time")
	}
	closeContext, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := manager.Close(closeContext); err != nil {
		t.Fatal(err)
	}
}

func TestClearHistoryPreservesActiveTasks(t *testing.T) {
	manager := newManager(nil, 10, 1)
	manager.Start("copy", nil, "", func(context.Context, Reporter) error {
		return nil
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		operations := manager.List()
		if len(operations) == 1 && operations[0].State == StateCompleted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	active := manager.Start("move", nil, "", func(context.Context, Reporter) error {
		close(started)
		<-release
		return nil
	})
	<-started

	removed, err := manager.ClearHistory()
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed %d tasks, want 1", removed)
	}
	operations := manager.List()
	if len(operations) != 1 {
		t.Fatalf("got %d tasks after clearing history, want 1", len(operations))
	}
	if operations[0].ID != active.ID || operations[0].State != StateRunning {
		t.Fatalf("active task was not preserved: %#v", operations[0])
	}
	removedActive, err := manager.RemoveHistory(active.ID)
	if err != nil {
		t.Fatal(err)
	}
	if removedActive {
		t.Fatal("active task was removed individually")
	}
	close(release)
}

func TestStoreClearHistoryDeletesTerminalTasksOnly(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)
	finished := now
	completed := Operation{ID: "Completed", Kind: "copy", State: StateCompleted, StartedAt: now, UpdatedAt: now, FinishedAt: &finished}
	cancelled := Operation{ID: "Cancelled", Kind: "extract", State: StateCancelled, StartedAt: now, UpdatedAt: now, FinishedAt: &finished}
	running := Operation{ID: "Running", Kind: "move", State: StateRunning, Cancellable: true, StartedAt: now, UpdatedAt: now}
	if err := store.Upsert(completed, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(running, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(cancelled, true); err != nil {
		t.Fatal(err)
	}
	removedOne, err := store.RemoveHistory(completed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !removedOne {
		t.Fatal("completed task was not removed individually")
	}
	removedActive, err := store.RemoveHistory(running.ID)
	if err != nil {
		t.Fatal(err)
	}
	if removedActive {
		t.Fatal("active task was removed individually")
	}

	removed, err := store.ClearHistory()
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed %d tasks, want 1", removed)
	}
	operations, err := store.List(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 1 || operations[0].ID != running.ID {
		t.Fatalf("active task was not preserved: %#v", operations)
	}
}
