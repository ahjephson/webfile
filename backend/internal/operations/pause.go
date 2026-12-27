package operations

import (
	"errors"
	"time"

	"webfile/internal/taskcontrol"
)

var errTaskSlotsBusy = errors.New("Regular task slots are busy. Pause a copy or move, or wait for a slot.")

func (m *Manager) maintenanceParked(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if rec == nil || rec.op.State != StateRunning || !rec.individuallyPaused || m.maintenance[rec.op.Kind] != id {
		return
	}
	delete(m.maintenance, rec.op.Kind)
	m.scheduleLocked()
}

func (m *Manager) regularTaskParked(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if m.closed || rec == nil || rec.op.State != StateRunning || !rec.op.Paused || rec.yieldedSlot {
		return
	}
	rec.yieldedSlot = true
	m.releaseRegularSlotLocked(id)
	m.scheduleLocked()
}

func (m *Manager) SetPaused(id string, paused bool) (Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if !m.acceptsWorkLocked() || rec == nil || !rec.op.Cancellable ||
		(rec.op.State != StateQueued && rec.op.State != StatePreparing && rec.op.State != StateRunning && rec.op.State != StateAwaitingInput) {
		return Operation{}, errors.New("task cannot be paused or resumed")
	}
	switch rec.op.Kind {
	case "copy", "move", "delete", "extract", "archive", "compress", "upload", "undo_copy", "undo_move", FolderSizeJobKind, ThumbnailScanJobKind, ManagedSizeJobKind:
	default:
		return Operation{}, errors.New("task does not support pause")
	}
	if IsMaintenanceJob(rec.op.Kind) {
		if rec.op.WorkerPaused {
			return Operation{}, errors.New("resume the background worker before changing this job's pause state")
		}
		if !paused && rec.op.State == StateRunning && m.maintenance[rec.op.Kind] != "" && m.maintenance[rec.op.Kind] != id {
			return Operation{}, errors.New("another job of this type is running")
		}
	}
	if rec.op.Paused == paused {
		return cloneOperation(rec.op), nil
	}
	if !paused && rec.yieldedSlot && !m.hasFreeRegularSlotLocked() {
		return Operation{}, errTaskSlotsBusy
	}
	if rec.control == nil {
		rec.control = taskcontrol.New()
	}
	if err := rec.control.SetPaused(paused); err != nil {
		return Operation{}, err
	}
	rec.op.Paused = paused
	if IsMaintenanceJob(rec.op.Kind) {
		rec.individuallyPaused = paused
		if !paused && rec.op.State == StateRunning {
			m.maintenance[rec.op.Kind] = id
		}
	}
	now := time.Now().UTC()
	rec.op.advanceUpdatedAt(now)
	resetTransferRate(rec)
	if !paused {
		if rec.yieldedSlot {
			rec.yieldedSlot = false
			m.acquireRegularSlotLocked(id)
		}
		m.updateTaskMetricsLocked(rec, now)
	}
	m.persistLocked(rec, true)
	m.broadcastLocked(rec.op)
	if !paused {
		m.scheduleLocked()
	}
	return cloneOperation(rec.op), nil
}
