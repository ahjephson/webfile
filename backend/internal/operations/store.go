package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"webfile/internal/clienterror"
)

const taskSchema = `
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS folder_size_management (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    settings_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS maintenance_suspensions (
    kind TEXT PRIMARY KEY
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS folder_size_verification (
    root TEXT PRIMARY KEY,
    checkpoint_json BLOB NOT NULL
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS folder_size_verification_totals (
    root TEXT NOT NULL REFERENCES folder_size_verification(root) ON DELETE CASCADE,
    relative BLOB NOT NULL,
    entry_json BLOB NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY(root, relative)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS folder_size_verification_totals_age
    ON folder_size_verification_totals(root, updated_at DESC, relative);

CREATE TABLE IF NOT EXISTS managed_size_queues (
    root TEXT PRIMARY KEY,
    identity TEXT NOT NULL DEFAULT ''
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS managed_size_queue (
    root TEXT NOT NULL REFERENCES managed_size_queues(root) ON DELETE CASCADE,
    path TEXT NOT NULL,
    parent TEXT NOT NULL,
    attached INTEGER NOT NULL DEFAULT 0,
    seen INTEGER NOT NULL DEFAULT 0,
    due INTEGER NOT NULL,
    priority INTEGER NOT NULL DEFAULT 0,
    changed TEXT NOT NULL DEFAULT '',
    checkpoint BLOB,
    size INTEGER NOT NULL DEFAULT 0,
    pending INTEGER NOT NULL DEFAULT 1,
    direct_bytes INTEGER,
    directory_modified INTEGER NOT NULL DEFAULT 0,
    diagnostic_checked_at INTEGER NOT NULL DEFAULT 0,
    revision INTEGER NOT NULL DEFAULT 0,
    publication_generation TEXT NOT NULL DEFAULT '',
    publish INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY(root, path)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS managed_size_queue_next
    ON managed_size_queue(root, priority DESC, due, path) WHERE attached=1;
CREATE INDEX IF NOT EXISTS managed_size_queue_children ON managed_size_queue(root, parent, seen);
CREATE INDEX IF NOT EXISTS managed_size_queue_publish ON managed_size_queue(root, path) WHERE publish=1;
CREATE INDEX IF NOT EXISTS managed_size_queue_restore
    ON managed_size_queue(root, revision DESC, path) WHERE pending=0 AND direct_bytes IS NOT NULL;

CREATE TABLE IF NOT EXISTS managed_size_changes (
    root TEXT NOT NULL,
    folder TEXT NOT NULL,
    target TEXT NOT NULL,
    PRIMARY KEY(root, folder, target),
    FOREIGN KEY(root, folder) REFERENCES managed_size_queue(root, path) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS managed_size_manual_totals (
    scan TEXT NOT NULL,
    path TEXT NOT NULL,
    parent TEXT NOT NULL,
    size INTEGER NOT NULL,
    direct_bytes INTEGER NOT NULL,
    directory_modified INTEGER NOT NULL,
    PRIMARY KEY(scan, path)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS tasks (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    sources_json TEXT NOT NULL,
    skipped_sources_json TEXT NOT NULL DEFAULT '[]',
    diagnostics_json TEXT NOT NULL DEFAULT '[]',
    destination TEXT NOT NULL,
    state TEXT NOT NULL,
    phase TEXT NOT NULL,
    message TEXT NOT NULL,
    error TEXT NOT NULL,
    error_code TEXT NOT NULL DEFAULT '',
    progress_done INTEGER NOT NULL DEFAULT 0,
    progress_total INTEGER NOT NULL DEFAULT 0,
    progress_unit TEXT NOT NULL DEFAULT '',
    bytes_done INTEGER NOT NULL,
    bytes_total INTEGER NOT NULL,
    items_done INTEGER NOT NULL,
    items_total INTEGER NOT NULL,
    queue_position INTEGER NOT NULL DEFAULT 0,
    cancellable INTEGER NOT NULL,
    paused INTEGER NOT NULL DEFAULT 0,
    cleanup_policy TEXT NOT NULL,
    cleanup_error TEXT NOT NULL,
    started_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    finished_at TEXT
);

CREATE INDEX IF NOT EXISTS tasks_started_at_idx ON tasks(started_at DESC);
CREATE INDEX IF NOT EXISTS tasks_state_idx ON tasks(state);

CREATE TABLE IF NOT EXISTS thumbnail_failures (
    path TEXT PRIMARY KEY,
    id TEXT NOT NULL,
    scan_parent TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL,
    error TEXT NOT NULL,
    diagnostic TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL,
    occurrences INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS thumbnail_failures_page_idx ON thumbnail_failures(updated_at DESC, path DESC);
CREATE INDEX IF NOT EXISTS thumbnail_failures_id_idx ON thumbnail_failures(id);

CREATE TABLE IF NOT EXISTS task_events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    state TEXT NOT NULL,
    phase TEXT NOT NULL,
    message TEXT NOT NULL,
    error TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS task_events_task_idx ON task_events(task_id, sequence);

CREATE TABLE IF NOT EXISTS task_artifacts (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    kind TEXT NOT NULL,
    cleanup_state TEXT NOT NULL,
    PRIMARY KEY(task_id, path)
);

CREATE TABLE IF NOT EXISTS compression_staging (
    directory TEXT PRIMARY KEY,
    receipt BLOB NOT NULL
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS task_checkpoints (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    value_json TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY(task_id, name)
);

CREATE TABLE IF NOT EXISTS undo_slot (
    singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
    task_id TEXT NOT NULL
);
INSERT OR IGNORE INTO undo_slot(singleton, task_id) VALUES(1, '');
DELETE FROM task_checkpoints WHERE name = 'undo' AND task_id != (SELECT task_id FROM undo_slot WHERE singleton = 1);`

type Store struct {
	db *sql.DB
}

func OpenStore(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("task database path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(taskSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize task database: %w", err)
	}
	if err := ensureTaskColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate task progress: %w", err)
	}
	for _, name := range []string{"diagnostic", "scan_parent"} {
		var exists bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('thumbnail_failures') WHERE name = ?)`, name).Scan(&exists); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("inspect thumbnail failure schema: %w", err)
		}
		if exists {
			continue
		}
		if _, err := db.Exec("ALTER TABLE thumbnail_failures ADD COLUMN " + name + " TEXT NOT NULL DEFAULT ''"); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("migrate thumbnail failures: %w", err)
		}
	}
	for name, definition := range map[string]string{
		"publication_generation": "TEXT NOT NULL DEFAULT ''",
		"diagnostic_checked_at":  "INTEGER NOT NULL DEFAULT 0",
	} {
		var exists bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('managed_size_queue') WHERE name = ?)`, name).Scan(&exists); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("inspect managed size queue schema: %w", err)
		}
		if exists {
			continue
		}
		if _, err := db.Exec("ALTER TABLE managed_size_queue ADD COLUMN " + name + " " + definition); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("migrate managed size queue: %w", err)
		}
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func ensureTaskColumns(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(tasks)`)
	if err != nil {
		return err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	added := false
	for name, definition := range map[string]string{
		"progress_done":        "INTEGER NOT NULL DEFAULT 0",
		"progress_total":       "INTEGER NOT NULL DEFAULT 0",
		"progress_unit":        "TEXT NOT NULL DEFAULT ''",
		"queue_position":       "INTEGER NOT NULL DEFAULT 0",
		"paused":               "INTEGER NOT NULL DEFAULT 0",
		"skipped_sources_json": "TEXT NOT NULL DEFAULT '[]'",
		"diagnostics_json":     "TEXT NOT NULL DEFAULT '[]'",
		"error_code":           "TEXT NOT NULL DEFAULT ''",
	} {
		if !columns[name] {
			if _, err := db.Exec("ALTER TABLE tasks ADD COLUMN " + name + " " + definition); err != nil {
				return err
			}
			if name == "progress_done" || name == "progress_total" || name == "progress_unit" {
				added = true
			}
		}
	}
	if added {
		_, err = db.Exec(`UPDATE tasks SET
			progress_done = CASE WHEN bytes_total > 0 THEN bytes_done ELSE items_done END,
			progress_total = CASE WHEN bytes_total > 0 THEN bytes_total ELSE items_total END,
			progress_unit = CASE WHEN bytes_total > 0 THEN 'bytes' WHEN items_total > 0 THEN 'items' ELSE '' END`)
	}
	return err
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Upsert(operation Operation, recordEvent bool) error {
	return s.upsert(operation, recordEvent, nil)
}

var errAdmissionUndo = errors.New("update Undo history")

func (s *Store) upsert(operation Operation, recordEvent bool, undoOwner *string) error {
	sources, err := json.Marshal(operation.Sources)
	if err != nil {
		return err
	}
	skippedSources, err := json.Marshal(operation.SkippedSources)
	if err != nil {
		return err
	}
	diagnostics, err := json.Marshal(operation.Diagnostics)
	if err != nil {
		return err
	}
	finished := any(nil)
	if operation.FinishedAt != nil {
		finished = formatTime(*operation.FinishedAt)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if undoOwner != nil {
		if err := advanceUndo(tx, *undoOwner); err != nil {
			return fmt.Errorf("%w: %w", errAdmissionUndo, err)
		}
	}
	_, err = tx.Exec(`
INSERT INTO tasks (
    id, kind, sources_json, destination, state, phase, message, error,
    progress_done, progress_total, progress_unit, bytes_done, bytes_total, items_done, items_total, queue_position, cancellable,
    cleanup_policy, cleanup_error, started_at, updated_at, finished_at, paused, skipped_sources_json, diagnostics_json, error_code
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    kind = excluded.kind,
    sources_json = excluded.sources_json,
    skipped_sources_json = excluded.skipped_sources_json,
    diagnostics_json = excluded.diagnostics_json,
    destination = excluded.destination,
    state = excluded.state,
    phase = excluded.phase,
    message = excluded.message,
    error = excluded.error,
    error_code = excluded.error_code,
    progress_done = excluded.progress_done,
    progress_total = excluded.progress_total,
    progress_unit = excluded.progress_unit,
    bytes_done = excluded.bytes_done,
    bytes_total = excluded.bytes_total,
    items_done = excluded.items_done,
    items_total = excluded.items_total,
    queue_position = excluded.queue_position,
    cancellable = excluded.cancellable,
    paused = excluded.paused,
    cleanup_policy = excluded.cleanup_policy,
    cleanup_error = excluded.cleanup_error,
    updated_at = excluded.updated_at,
    finished_at = excluded.finished_at`,
		operation.ID, operation.Kind, string(sources), operation.Destination, operation.State, operation.Phase,
		operation.Message, operation.Error, operation.ProgressDone, operation.ProgressTotal, operation.ProgressUnit,
		operation.BytesDone, operation.BytesTotal, operation.ItemsDone, operation.ItemsTotal, operation.QueuePosition,
		operation.Cancellable, operation.CleanupPolicy, operation.CleanupError,
		formatTime(operation.StartedAt), formatTime(operation.UpdatedAt), finished, operation.Paused, string(skippedSources), string(diagnostics), operation.ErrorCode)
	if err != nil {
		return err
	}
	if recordEvent {
		if _, err := tx.Exec(`INSERT INTO task_events (task_id, state, phase, message, error, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			operation.ID, operation.State, operation.Phase, operation.Message, operation.Error, formatTime(operation.UpdatedAt)); err != nil {
			return err
		}
	}
	if len(operation.Input) > 0 {
		_, err = tx.Exec(`INSERT INTO task_checkpoints(task_id,name,value_json,updated_at) VALUES(?,'input',?,?) ON CONFLICT(task_id,name) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`, operation.ID, string(operation.Input), formatTime(operation.UpdatedAt))
	} else {
		_, err = tx.Exec(`DELETE FROM task_checkpoints WHERE task_id=? AND name='input'`, operation.ID)
	}
	if err != nil {
		return err
	}
	if len(operation.ElevationRetry) > 0 {
		if _, err := tx.Exec(`INSERT INTO task_checkpoints(task_id,name,value_json,updated_at)
VALUES(?,'elevation_retry',?,?) ON CONFLICT(task_id,name) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`,
			operation.ID, string(operation.ElevationRetry), formatTime(operation.UpdatedAt)); err != nil {
			return err
		}
	}
	if operation.FolderCheck != nil {
		data, err := json.Marshal(operation.FolderCheck)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO task_checkpoints(task_id,name,value_json,updated_at)
VALUES(?,'folder_check',?,?) ON CONFLICT(task_id,name) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`,
			operation.ID, string(data), formatTime(operation.UpdatedAt)); err != nil {
			return err
		}
	}
	undo, err := json.Marshal(undoCheckpoint{Data: operation.UndoData, Reason: operation.UndoReason, ExpiresAt: operation.UndoExpiresAt})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO task_checkpoints(task_id,name,value_json,updated_at) SELECT ?,'undo',?,? WHERE EXISTS(SELECT 1 FROM undo_slot WHERE singleton=1 AND task_id=?) ON CONFLICT(task_id,name) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`, operation.ID, string(undo), formatTime(operation.UpdatedAt), operation.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) currentUndo() (string, error) {
	var id string
	err := s.db.QueryRow(`SELECT task_id FROM undo_slot WHERE singleton=1`).Scan(&id)
	return id, err
}

func (s *Store) advanceUndo(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := advanceUndo(tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

func advanceUndo(tx *sql.Tx, id string) error {
	if _, err := tx.Exec(`UPDATE undo_slot SET task_id=? WHERE singleton=1`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM task_checkpoints WHERE name='undo'`); err != nil {
		return err
	}
	return nil
}

func (s *Store) List(limit int) ([]Operation, error) {
	return s.list(`ORDER BY started_at DESC LIMIT ?`, limit)
}

// ReadElevatedTaskHistory reads the final task records after the worker exits.
// The launcher's existing recovery remains responsible for its private state.
func ReadElevatedTaskHistory(ctx context.Context, path string) ([]Operation, error) {
	dbPath := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dbPath.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tasks, err := (&Store{db: db}).listContext(ctx, `WHERE tasks.kind NOT IN ('calculate_size', 'generate_thumbnails', 'refresh_folder_sizes')
ORDER BY tasks.updated_at DESC LIMIT ?`, 100)
	now := time.Now().UTC()
	for i := range tasks {
		op := &tasks[i]
		op.Elevated, op.ElevationEnded, op.Cancellable, op.Paused, op.UndoAvailable = true, true, false, false, false
		op.Input, op.UndoData, op.UndoExpiresAt = nil, nil, nil
		op.QueuePosition = 0
		if activeState(op.State) {
			op.State, op.Phase, op.Message = StateInterrupted, "interrupted", "The elevated worker stopped before the task finished."
			op.UpdatedAt, op.FinishedAt = now, &now
		}
	}
	return tasks, err
}

func (s *Store) listForRecovery(limit int) ([]Operation, error) {
	return s.list(`
WHERE tasks.state NOT IN ('completed', 'failed', 'cancelled', 'interrupted')
   OR tasks.kind IN ('calculate_size', 'generate_thumbnails', 'refresh_folder_sizes')
   OR tasks.id = (SELECT task_id FROM undo_slot WHERE singleton=1)
   OR tasks.id IN (
       SELECT id FROM tasks
       WHERE state IN ('completed', 'failed', 'cancelled', 'interrupted')
         AND kind NOT IN ('calculate_size', 'generate_thumbnails', 'refresh_folder_sizes')
       ORDER BY updated_at DESC LIMIT ?
   )
ORDER BY started_at DESC`, limit)
}

func (s *Store) list(tail string, limit int) ([]Operation, error) {
	return s.listContext(context.Background(), tail, limit)
}

func (s *Store) listContext(ctx context.Context, tail string, limit int) ([]Operation, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, kind, sources_json, destination, state, phase, message, error,
       progress_done, progress_total, progress_unit, bytes_done, bytes_total, items_done, items_total, queue_position, cancellable,
       cleanup_policy, cleanup_error, started_at, tasks.updated_at, finished_at, COALESCE(checkpoint.value_json,''), paused, COALESCE(undo_checkpoint.value_json,'{}'), skipped_sources_json, diagnostics_json, COALESCE(folder_check.value_json,'null'), error_code, COALESCE(elevation_retry.value_json,'')
FROM tasks LEFT JOIN task_checkpoints checkpoint ON tasks.id=checkpoint.task_id AND checkpoint.name='input'
LEFT JOIN task_checkpoints undo_checkpoint ON tasks.id=undo_checkpoint.task_id AND undo_checkpoint.name='undo'
LEFT JOIN task_checkpoints folder_check ON tasks.id=folder_check.task_id AND folder_check.name='folder_check'
LEFT JOIN task_checkpoints elevation_retry ON tasks.id=elevation_retry.task_id AND elevation_retry.name='elevation_retry'
`+tail, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	operations := make([]Operation, 0)
	for rows.Next() {
		var operation Operation
		var sources, skippedSources string
		var state string
		var startedAt string
		var updatedAt string
		var finishedAt sql.NullString
		var input string
		var undoJSON string
		var diagnosticsJSON string
		var folderCheckJSON string
		var elevationRetry string
		if err := rows.Scan(
			&operation.ID, &operation.Kind, &sources, &operation.Destination, &state, &operation.Phase,
			&operation.Message, &operation.Error, &operation.ProgressDone, &operation.ProgressTotal,
			&operation.ProgressUnit, &operation.BytesDone, &operation.BytesTotal,
			&operation.ItemsDone, &operation.ItemsTotal, &operation.QueuePosition, &operation.Cancellable, &operation.CleanupPolicy,
			&operation.CleanupError, &startedAt, &updatedAt, &finishedAt, &input, &operation.Paused, &undoJSON, &skippedSources, &diagnosticsJSON, &folderCheckJSON, &operation.ErrorCode, &elevationRetry,
		); err != nil {
			return nil, err
		}
		operation.State = State(state)
		if operation.ErrorCode == clienterror.FilesystemPermissionDenied && json.Valid([]byte(elevationRetry)) {
			operation.ElevationRetry = json.RawMessage(elevationRetry)
		}
		if err := json.Unmarshal([]byte(folderCheckJSON), &operation.FolderCheck); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(diagnosticsJSON), &operation.Diagnostics); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(skippedSources), &operation.SkippedSources); err != nil {
			return nil, err
		}
		var undo undoCheckpoint
		if err := json.Unmarshal([]byte(undoJSON), &undo); err != nil {
			return nil, err
		}
		operation.UndoData, operation.UndoReason, operation.UndoExpiresAt = undo.Data, undo.Reason, undo.ExpiresAt
		operation.UndoAvailable = operation.State == StateCompleted && len(undo.Data) > 0
		if input != "" {
			operation.Input = json.RawMessage(input)
		}
		if err := json.Unmarshal([]byte(sources), &operation.Sources); err != nil {
			return nil, err
		}
		operation.StartedAt, err = parseTime(startedAt)
		if err != nil {
			return nil, err
		}
		operation.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			return nil, err
		}
		if finishedAt.Valid {
			finished, err := parseTime(finishedAt.String)
			if err != nil {
				return nil, err
			}
			operation.FinishedAt = &finished
		}
		operations = append(operations, operation)
	}
	return operations, rows.Err()
}

func (s *Store) Trim(maxKeep int) error {
	if maxKeep <= 0 {
		return nil
	}
	_, err := s.db.Exec(`
DELETE FROM tasks
WHERE id IN (
    SELECT id FROM tasks
    WHERE state IN ('completed', 'failed', 'cancelled', 'interrupted') AND id != (SELECT task_id FROM undo_slot WHERE singleton=1)
      AND kind NOT IN ('calculate_size', 'generate_thumbnails', 'refresh_folder_sizes')
    ORDER BY updated_at DESC
    LIMIT -1 OFFSET ?
)`, maxKeep)
	return err
}

func (s *Store) ClearHistory() (int64, error) {
	return s.clearHistory(false)
}

func (s *Store) clearHistory(fileTasksOnly bool) (int64, error) {
	result, err := s.db.Exec(`
DELETE FROM tasks
WHERE state IN ('completed', 'failed', 'cancelled', 'interrupted')
  AND (NOT ? OR kind NOT IN ('calculate_size', 'generate_thumbnails', 'refresh_folder_sizes'))`, fileTasksOnly)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *Store) RemoveHistory(id string) (bool, error) {
	result, err := s.db.Exec(`
DELETE FROM tasks
WHERE id = ? AND state IN ('completed', 'failed', 'cancelled', 'interrupted')`, id)
	if err != nil {
		return false, err
	}
	removed, err := result.RowsAffected()
	return removed == 1, err
}

func formatTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, value)
}
