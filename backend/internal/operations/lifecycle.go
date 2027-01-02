package operations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/taskcontrol"
)

func (m *Manager) execute(ctx context.Context, id, kind string, run RunFunc, early bool) {
	defer m.wg.Done()
	err := taskError(func() error {
		if err := taskcontrol.Wait(ctx); err != nil {
			return err
		}
		if err := run(ctx, Reporter{manager: m, id: id, ctx: ctx}); err != nil {
			return err
		}
		return taskcontrol.Wait(ctx)
	})

	m.mu.Lock()
	rec := m.records[id]
	if rec == nil {
		m.releaseSlotLocked(id, kind, early, false)
		m.scheduleLocked()
		m.mu.Unlock()
		return
	}
	cancelled := errors.Is(err, context.Canceled) || rec.op.State == StateCancelling || ctx.Err() != nil
	yielded := kind == ManagedSizeJobKind && errors.Is(err, ErrYieldMaintenance)
	if !m.acceptsWorkLocked() && (yielded || errors.Is(err, ErrUseRegularQueue) || errors.Is(err, ErrAwaitingInput)) {
		cancelled = true
	}
	if yielded && !cancelled {
		rec.cancel()
		rec.cancel = nil
		rec.op.State, rec.op.Phase = StateQueued, "queued"
		rec.op.MaintenanceYielded = true
		rec.op.advanceUpdatedAt(time.Now())
		m.queue = append(m.queue, id)
		m.releaseSlotLocked(id, kind, early, true)
		m.refreshQueuePositionsLocked()
		m.persistLocked(rec, false)
		m.broadcastLocked(rec.op)
		m.scheduleLocked()
		m.mu.Unlock()
		return
	}
	if early && !cancelled && errors.Is(err, ErrUseRegularQueue) {
		rec.cancel()
		rec.cancel = nil
		rec.op.State = StateQueued
		rec.op.Phase = "queued"
		rec.op.Message = "Queued"
		resetTransferRate(rec)
		rec.op.advanceUpdatedAt(time.Now())
		m.releaseSlotLocked(id, kind, early, true)
		m.refreshQueuePositionsLocked()
		m.persistLocked(rec, true)
		m.broadcastLocked(rec.op)
		m.scheduleLocked()
		m.mu.Unlock()
		return
	}
	if !cancelled && errors.Is(err, ErrAwaitingInput) && rec.inputHandler != nil && len(rec.op.Input) > 0 {
		if rec.cancel != nil {
			rec.cancel()
		}
		rec.cancel = nil
		rec.op.State = StateAwaitingInput
		rec.op.Phase = "conflict"
		rec.op.Message = "Waiting for your decision"
		rec.op.advanceUpdatedAt(time.Now())
		resetTransferRate(rec)
		m.persistLocked(rec, true)
		m.broadcastLocked(rec.op)
		m.releaseSlotLocked(id, kind, early, false)
		m.scheduleLocked()
		m.mu.Unlock()
		return
	}
	cleanup := rec.cleanup
	if cancelled && cleanup != nil {
		rec.op.State = StateCleaningUp
		rec.op.Phase = "cleaning_up"
		rec.op.Message = "Cleaning up"
		resetTransferRate(rec)
		rec.op.advanceUpdatedAt(time.Now())
		rec.op.Cancellable = false
		rec.cancel = nil
		snapshot := cloneOperation(rec.op)
		m.persistLocked(rec, true)
		m.broadcastLocked(rec.op)
		m.mu.Unlock()

		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		cleanupErr := taskError(func() error { return cleanup(cleanupCtx, snapshot) })
		cancel()

		m.mu.Lock()
		rec = m.records[id]
		if rec != nil && cleanupErr != nil {
			slog.Error("task cleanup failed", "id", id, "kind", kind, "err", cleanupErr)
			rec.op.CleanupError = string(clienterror.Cleanup)
			err = cleanupErr
			cancelled = false
		}
	}
	if rec != nil {
		rec.op.Paused = false
		rec.op.Input = nil
		rec.op.UpcomingFolderChecks = nil
		rec.op.MaintenanceYielded = false
		now := time.Now().UTC()
		rec.op.FinishedAt = timePointer(rec.op.advanceUpdatedAt(now))
		rec.op.Cancellable = false
		resetTransferRate(rec)
		rec.cancel = nil
		switch {
		case cancelled:
			rec.op.State = StateCancelled
			rec.op.Phase = "cancelled"
			rec.op.Message = "Cancelled"
		case err != nil:
			rec.op.State = StateFailed
			rec.op.Diagnostics = append(rec.op.Diagnostics, Diagnostic{Phase: rec.op.Phase, Detail: clienterror.Diagnostic(err)})
			rec.op.Phase = "failed"
			slog.Error("task failed", "id", id, "kind", kind, "err", err)
			rec.op.Error = clienterror.Text(err)
			rec.op.ErrorCode = clienterror.Code(err)
			var retry *elevationRetryError
			if !rec.op.Elevated && rec.op.CleanupError == "" && errors.As(err, &retry) {
				rec.op.ElevationRetry = retry.request
			}
		default:
			rec.op.State = StateCompleted
			rec.op.Phase = "completed"
			if rec.op.Message == "" || rec.op.Message == "Starting" {
				rec.op.Message = "Completed"
			}
		}
		rec.run, rec.cleanup, rec.inputHandler, rec.paths = nil, nil, nil, nil
		if rec.onFinish != nil {
			rec.onFinish()
			rec.onFinish = nil
		}
		rec.op.UndoAvailable = rec.op.State == StateCompleted && rec.op.ID == m.undoOwner && len(rec.op.UndoData) > 0
		if rec.op.UndoAvailable {
			rec.op.UndoExpiresAt = timePointer(now.Add(UndoLifetime))
			m.armUndoTimerLocked()
		} else {
			m.discardJournalLocked(rec)
			rec.op.UndoData = nil
			rec.op.UndoExpiresAt = nil
		}
		m.persistLocked(rec, true)
		m.broadcastLocked(rec.op)
	}
	m.releaseSlotLocked(id, kind, early, false)
	m.trimLocked()
	m.scheduleLocked()
	m.mu.Unlock()
}

type elevationRetryError struct {
	error
	request json.RawMessage
}

func (err *elevationRetryError) Unwrap() error { return err.error }

// WithElevationRetry attaches a credential-free request to a filesystem
// permission failure. The next admission still goes through the normal API.
func WithElevationRetry(err error, request json.RawMessage) error {
	if len(request) == 0 || clienterror.Code(err) != clienterror.FilesystemPermissionDenied {
		return err
	}
	return &elevationRetryError{error: err, request: request}
}

// Keep unexpected handler failures inside the task lifecycle so they cannot
// strand a task, consume a worker slot forever, or terminate the worker process.
func taskError(run func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("task handler panicked", "panic", recovered)
			err = errors.New("task handler failed unexpectedly")
		}
	}()
	return run()
}

func (m *Manager) Cancel(id string) bool {
	m.mu.Lock()
	rec := m.records[id]
	if rec == nil || !rec.op.Cancellable || !activeState(rec.op.State) {
		m.mu.Unlock()
		return false
	}
	rec.op.Paused = false
	if !rec.external && (rec.op.State == StateQueued || rec.op.State == StateAwaitingInput && rec.cancel == nil) {
		m.releaseUnstartedTaskLocked(rec)
		rec.op.Input = nil
		rec.op.UpcomingFolderChecks = nil
		started := rec.op.MaintenanceYielded
		rec.op.MaintenanceYielded = false
		rec.op.State = StateCancelled
		rec.op.Phase = "cancelled"
		rec.op.Message = "Cancelled before starting"
		if started {
			rec.op.Message = "Cancelled"
		}
		rec.op.Cancellable = false
		rec.op.FinishedAt = timePointer(rec.op.advanceUpdatedAt(time.Now()))
		rec.op.QueuePosition = 0
		m.removeFromQueueLocked(id)
		m.persistLocked(rec, true)
		m.broadcastLocked(rec.op)
		m.refreshQueuePositionsLocked()
		m.scheduleLocked()
		m.mu.Unlock()
		return true
	}
	cancel := rec.cancel
	external := rec.external
	rec.op.State = StateCancelling
	rec.op.Phase = "cancelling"
	rec.op.Message = "Cancelling"
	rec.op.Cancellable = false
	resetTransferRate(rec)
	rec.op.advanceUpdatedAt(time.Now())
	m.persistLocked(rec, true)
	m.broadcastLocked(rec.op)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if external {
		m.finishExternalCancellation(id)
	}
	return true
}

func (m *Manager) finishExternalCancellation(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if rec == nil || rec.op.State != StateCancelling {
		return
	}
	rec.op.State = StateCancelled
	rec.op.Phase = "cancelled"
	rec.op.Message = "Cancelled"
	resetTransferRate(rec)
	rec.op.FinishedAt = timePointer(rec.op.advanceUpdatedAt(time.Now()))
	rec.cancel = nil
	m.persistLocked(rec, true)
	m.broadcastLocked(rec.op)
}

// DrainElevatedTransfers stops admission and waits for already running transfers.
// A transfer that needs a new decision or a new scheduler slot cannot continue.
func (m *Manager) DrainElevatedTransfers(ctx context.Context) error {
	m.mu.Lock()
	m.elevationDeadline = time.Now()
	m.interruptTasksLocked(true, "Elevated access expired before the task finished.", "Interrupted by elevation expiry")
	m.mu.Unlock()
	return m.waitForTasks(ctx)
}

// SealIdleElevation stops new work atomically with the running-task check.
// An acknowledged revocation is handled separately by the launcher.
func (m *Manager) SealIdleElevation(ctx context.Context) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	for _, rec := range m.records {
		if rec.op.State != StateQueued && activeState(rec.op.State) {
			return false
		}
	}
	m.elevationDeadline = time.Now()
	return true
}

func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	if m.undoTimer != nil {
		m.undoTimer.Stop()
		m.undoTimer = nil
	}
	m.interruptTasksLocked(false, "The worker shut down before the task finished.", "Interrupted by worker shutdown")
	m.mu.Unlock()

	if err := m.waitForTasks(ctx); err != nil {
		return err
	}
	if m.store != nil {
		return m.store.Close()
	}
	if m.undoTemporary {
		_ = os.RemoveAll(m.undoDir)
	}
	return nil
}

func (m *Manager) interruptTasksLocked(keepTransfers bool, reason, message string) {
	now := time.Now().UTC()
	for _, rec := range m.records {
		if rec.finalizing {
			continue
		}
		if keepTransfers && rec.op.State == StateRunning && !rec.op.Paused && !rec.external &&
			(rec.op.Kind == "copy" || rec.op.Kind == "move") {
			continue
		}
		if rec.op.State == StateQueued || rec.op.State == StateAwaitingInput && rec.cancel == nil {
			m.releaseUnstartedTaskLocked(rec)
			rec.op.interrupt(now, reason, message)
			m.persistLocked(rec, true)
			m.broadcastLocked(rec.op)
		} else if rec.cancel != nil && activeState(rec.op.State) {
			rec.cancel()
		}
	}
}

func (m *Manager) waitForTasks(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func (m *Manager) releaseUnstartedTaskLocked(rec *record) {
	m.discardJournalLocked(rec)
	if rec.onFinish != nil {
		rec.onFinish()
		rec.onFinish = nil
	}
	rec.run, rec.runEarly, rec.cleanup, rec.inputHandler, rec.paths = nil, nil, nil, nil, nil
}

func (m *Manager) restoreTaskHistory() error {
	stored, err := m.store.listForRecovery(m.maxKeep)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, operation := range stored {
		if operation.Error != clienterror.Stored(operation.Error) || operation.CleanupError != clienterror.Stored(operation.CleanupError) {
			slog.Error("legacy task failure", "id", operation.ID, "err", operation.Error, "cleanup_err", operation.CleanupError)
			operation.Error = clienterror.Stored(operation.Error)
			if operation.CleanupError != "" {
				operation.CleanupError = string(clienterror.Cleanup)
			}
		}
		if activeState(operation.State) {
			operation.interrupt(now, "The worker restarted before the task finished.", "Interrupted by worker restart")
			if err := m.store.Upsert(operation, true); err != nil {
				return err
			}
		}
		m.records[operation.ID] = &record{op: operation, lastPersistence: now}
	}
	return nil
}

func (op *Operation) interrupt(now time.Time, reason, message string) {
	op.Paused = false
	op.Input = nil
	op.UpcomingFolderChecks = nil
	op.MaintenanceYielded = false
	op.State = StateInterrupted
	op.Diagnostics = append(op.Diagnostics, Diagnostic{Phase: op.Phase, Detail: reason})
	op.Phase = "interrupted"
	op.Message = message
	op.Cancellable = false
	op.QueuePosition = 0
	op.FinishedAt = timePointer(op.advanceUpdatedAt(now))
}
