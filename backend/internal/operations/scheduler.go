package operations

import (
	"context"
	"errors"
	"strings"
	"time"

	"webfile/internal/taskcontrol"
)

func (m *Manager) scheduleLocked() {
	for m.acceptsWorkLocked() {
		var next *record
		var run RunFunc
		early := false
		for _, id := range m.queue {
			rec := m.records[id]
			if rec == nil || rec.op.State != StateQueued || rec.op.Paused || rec.run == nil {
				continue
			}
			if IsMaintenanceJob(rec.op.Kind) {
				if m.maintenance[rec.op.Kind] == "" {
					next, run = rec, rec.run
					break
				}
				continue
			}
			if rec.runEarly != nil && m.canRunEarlyLocked(rec) {
				next, run, early = rec, rec.runEarly, true
				break
			}
			if m.automaticID == "" &&
				!m.hasActivePathConflictLocked(rec, true) {
				next, run = rec, rec.run
				break
			}
		}
		if next == nil || !m.acceptsWorkLocked() {
			return
		}
		m.startQueuedLocked(next, run, early)
	}
}

func (m *Manager) startQueuedLocked(rec *record, run RunFunc, early bool) {
	id, kind := rec.op.ID, rec.op.Kind
	ctx, cancel := context.WithCancel(context.Background())
	ctx = taskcontrol.With(ctx, rec.control)
	// Keep the early task's place until it is done or needs a regular slot.
	if early {
		m.earlyID = id
	} else {
		m.removeFromQueueLocked(id)
		if IsMaintenanceJob(kind) {
			m.maintenance[kind] = id
			ctx = taskcontrol.OnPark(ctx, func() { m.maintenanceParked(id) })
		} else {
			m.acquireRegularSlotLocked(id)
		}
		if kind == FolderSizeJobKind || (kind == "copy" || kind == "move") && len(rec.paths) > 0 {
			ctx = taskcontrol.OnPark(ctx, func() { m.regularTaskParked(id) })
		}
	}
	rec.runEarly = nil
	rec.op.QueuePosition = 0
	rec.cancel = cancel
	rec.op.State = StateRunning
	resumed := rec.op.MaintenanceYielded
	rec.op.MaintenanceYielded = false
	if resumed {
		rec.op.Phase = "refreshing"
	} else {
		rec.op.Phase = "running"
		rec.op.Message = "Starting"
	}
	rec.op.advanceUpdatedAt(time.Now())
	m.persistLocked(rec, !resumed)
	m.broadcastLocked(rec.op)
	m.refreshQueuePositionsLocked()
	m.wg.Add(1)
	go m.execute(ctx, id, kind, run, early)
}

// StartNow admits an eligible queued task into a free regular slot.
func (m *Manager) StartNow(id string) (Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if !m.acceptsWorkLocked() || rec == nil || rec.op.State != StateQueued || rec.op.Paused || rec.run == nil {
		return Operation{}, errors.New("only an unpaused queued task can be started now")
	}
	if IsMaintenanceJob(rec.op.Kind) {
		return Operation{}, errors.New("background jobs use their own queue")
	}
	if !m.hasFreeRegularSlotLocked() {
		return Operation{}, errTaskSlotsBusy
	}
	if m.hasActivePathConflictLocked(rec, false) {
		return Operation{}, errors.New("this task uses paths needed by an active task")
	}
	if !m.acceptsWorkLocked() {
		return Operation{}, errors.New("the worker is no longer accepting tasks")
	}
	m.startQueuedLocked(rec, rec.run, false)
	return cloneOperation(rec.op), nil
}

func (m *Manager) canRunEarlyLocked(rec *record) bool {
	return m.earlyID == "" && len(rec.paths) > 0 && !m.hasActivePathConflictLocked(rec, false)
}

func (m *Manager) hasActivePathConflictLocked(rec *record, reservedOnly bool) bool {
	for id, other := range m.records {
		if other == rec || other.external || IsMaintenanceJob(other.op.Kind) || other.op.State == StateQueued || !activeState(other.op.State) {
			continue
		}
		if (!reservedOnly || id == m.earlyID || id == m.manualID || other.yieldedSlot) &&
			(taskPathsOverlap(rec.paths, other.paths) || rec.matchesRelatedPath(other.paths) || other.matchesRelatedPath(rec.paths)) {
			return true
		}
	}
	return false
}

func (rec *record) matchesRelatedPath(paths []string) bool {
	if rec.relatedPath != nil {
		for _, path := range paths {
			if rec.relatedPath(path) {
				return true
			}
		}
	}
	return false
}

func taskPathsOverlap(first, second []string) bool {
	if len(first) == 0 || len(second) == 0 {
		return true
	}
	for _, a := range first {
		for _, b := range second {
			if a == b || strings.HasPrefix(a, strings.TrimSuffix(b, "/")+"/") || strings.HasPrefix(b, strings.TrimSuffix(a, "/")+"/") {
				return true
			}
		}
	}
	return false
}

func (m *Manager) hasFreeRegularSlotLocked() bool {
	return m.automaticID == "" || (m.maxConcurrent > 1 && m.manualID == "")
}

func (m *Manager) acquireRegularSlotLocked(id string) {
	if m.automaticID == "" {
		m.automaticID = id
	} else {
		m.manualID = id
	}
}

func (m *Manager) releaseRegularSlotLocked(id string) {
	if m.automaticID == id {
		m.automaticID = ""
	} else if m.manualID == id {
		m.manualID = ""
	}
}

func (m *Manager) releaseSlotLocked(id, kind string, early, requeue bool) {
	if IsMaintenanceJob(kind) {
		if m.maintenance[kind] == id {
			delete(m.maintenance, kind)
		}
		return
	}
	if early {
		m.earlyID = ""
		if !requeue {
			m.removeFromQueueLocked(id)
		}
		return
	}
	m.releaseRegularSlotLocked(id)
}

func (m *Manager) MoveQueued(id string, direction int) (Operation, bool) {
	if direction != -1 && direction != 1 {
		return Operation{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if rec == nil || rec.op.State != StateQueued {
		return Operation{}, false
	}
	index := -1
	for current, queuedID := range m.queue {
		if queuedID == id {
			index = current
			break
		}
	}
	target := index + direction
	if index < 0 || id == m.earlyID {
		return cloneOperation(rec.op), false
	}
	isJob := IsOperationJob(rec.op.Kind)
	for ; target >= 0 && target < len(m.queue); target += direction {
		targetID := m.queue[target]
		other := m.records[targetID]
		if targetID == m.earlyID || other == nil || other.op.State != StateQueued || IsOperationJob(other.op.Kind) != isJob {
			continue
		}
		m.queue[index], m.queue[target] = m.queue[target], m.queue[index]
		m.refreshQueuePositionsLocked()
		m.scheduleLocked()
		return cloneOperation(rec.op), true
	}
	return cloneOperation(rec.op), false
}

func (m *Manager) HasQueuedKind(kind string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range m.queue {
		if rec := m.records[id]; rec != nil && rec.op.State == StateQueued && rec.op.Kind == kind {
			return true
		}
	}
	return false
}

func (m *Manager) removeFromQueueLocked(id string) {
	for index, queuedID := range m.queue {
		if queuedID == id {
			m.queue = append(m.queue[:index], m.queue[index+1:]...)
			return
		}
	}
}

func (m *Manager) refreshQueuePositionsLocked() {
	positions := make(map[bool]int, 2)
	changed := false
	for _, id := range m.queue {
		rec := m.records[id]
		if rec == nil || rec.op.State != StateQueued {
			continue
		}
		isJob := IsOperationJob(rec.op.Kind)
		positions[isJob]++
		position := positions[isJob]
		if rec.op.QueuePosition == position {
			continue
		}
		// Newly queued tasks carry their position in their own state update.
		changed = changed || rec.op.QueuePosition != 0
		rec.op.QueuePosition = position
	}
	// Queue positions are live scheduler metadata. The queue is not resumed
	// from history, so shifting it needs neither SQLite writes nor state events.
	if changed {
		for _, sub := range m.subs {
			signalTaskUpdate(sub.queueChanged)
		}
	}
}
