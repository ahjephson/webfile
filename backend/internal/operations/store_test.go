package operations

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestClearFileTaskHistoryPreservesJobsAndActiveTasks(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	for _, operation := range []Operation{
		{ID: "finished-copy", Kind: "copy", State: StateCompleted, StartedAt: now, UpdatedAt: now},
		{ID: "active-copy", Kind: "copy", State: StateRunning, StartedAt: now, UpdatedAt: now},
		{ID: "folder-size", Kind: "calculate_size", State: StateCompleted, StartedAt: now, UpdatedAt: now},
	} {
		if err := store.Upsert(operation, false); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := store.clearHistory(true)
	if err != nil || removed != 1 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
	operations, err := store.List(10)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, operation := range operations {
		ids = append(ids, operation.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"active-copy", "folder-size"}) {
		t.Fatalf("remaining operation IDs = %v", ids)
	}
}

func TestReadElevatedTaskHistoryRetainsFilesAndMarksInterruptedTransfers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, operation := range []Operation{
		{ID: "finished", Kind: "copy", State: StateCompleted, StartedAt: now, UpdatedAt: now, FinishedAt: &now},
		{ID: "draining", Kind: "move", State: StateRunning, Cancellable: true, StartedAt: now, UpdatedAt: now},
		{ID: "job", Kind: "calculate_size", State: StateCompleted, StartedAt: now, UpdatedAt: now, FinishedAt: &now},
	} {
		if err := store.Upsert(operation, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	history, err := ReadElevatedTaskHistory(t.Context(), path)
	if err != nil || len(history) != 2 {
		t.Fatalf("history: %+v, %v", history, err)
	}
	for _, task := range history {
		if !task.Elevated || !task.ElevationEnded || task.Cancellable {
			t.Fatalf("unexpected archived task controls: %+v", task)
		}
		if task.ID == "draining" && (task.State != StateInterrupted || task.FinishedAt == nil || task.Message == "") {
			t.Fatalf("interrupted transfer has no terminal result: %+v", task)
		}
		if task.ID == "finished" && task.State != StateCompleted {
			t.Fatalf("completed copy lost outcome: %+v", task)
		}
	}
}

func TestOpenStoreMigratesLegacyProgress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE tasks (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    sources_json TEXT NOT NULL,
    destination TEXT NOT NULL,
    state TEXT NOT NULL,
    phase TEXT NOT NULL,
    message TEXT NOT NULL,
    error TEXT NOT NULL,
    bytes_done INTEGER NOT NULL,
    bytes_total INTEGER NOT NULL,
    items_done INTEGER NOT NULL,
    items_total INTEGER NOT NULL,
    cancellable INTEGER NOT NULL,
    cleanup_policy TEXT NOT NULL,
    cleanup_error TEXT NOT NULL,
    started_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    finished_at TEXT
);
INSERT INTO tasks (
    id, kind, sources_json, destination, state, phase, message, error,
    bytes_done, bytes_total, items_done, items_total, cancellable,
    cleanup_policy, cleanup_error, started_at, updated_at, finished_at
) VALUES (
    'legacy', 'copy', '["/source"]', '/destination', 'running', 'transferring', 'Copying', '',
    5, 10, 1, 2, 1, '', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', NULL
);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	operations, err := store.List(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 1 {
		t.Fatalf("operations=%d", len(operations))
	}
	operation := operations[0]
	if operation.ProgressDone != 5 || operation.ProgressTotal != 10 || operation.ProgressUnit != ProgressUnitBytes {
		t.Fatalf("progress=%d/%d %q", operation.ProgressDone, operation.ProgressTotal, operation.ProgressUnit)
	}
	operation.QueuePosition = 3
	operation.SkippedSources = []string{"/missing", "/nested/also missing"}
	operation.UpdatedAt = time.Now().UTC()
	if err := store.Upsert(operation, false); err != nil {
		t.Fatalf("upsert migrated task: %v", err)
	}
	operations, err = store.List(10)
	if err != nil {
		t.Fatal(err)
	}
	if operations[0].QueuePosition != 3 {
		t.Fatalf("queue_position=%d", operations[0].QueuePosition)
	}
	if !slices.Equal(operations[0].SkippedSources, operation.SkippedSources) {
		t.Fatalf("skipped_sources=%v", operations[0].SkippedSources)
	}
}
