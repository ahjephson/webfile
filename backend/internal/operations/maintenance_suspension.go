package operations

import (
	"context"
	"errors"
	"time"
)

type MaintenanceSuspension struct {
	Thumbnails  bool `json:"thumbnails"`
	FolderSizes bool `json:"folder_sizes"`
}

func (s MaintenanceSuspension) paused(kind string) bool {
	return kind == ThumbnailScanJobKind && s.Thumbnails || kind == ManagedSizeJobKind && s.FolderSizes
}

func (m *Manager) loadMaintenanceSuspension() error {
	rows, err := m.store.db.Query(`SELECT kind FROM maintenance_suspensions`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			return err
		}
		if IsMaintenanceJob(kind) {
			m.recordMaintenanceSuspensionLocked(kind, true)
		}
	}
	return rows.Err()
}

func (m *Manager) MaintenanceSuspension() MaintenanceSuspension {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.maintenanceSuspension
}

func (m *Manager) SetMaintenanceSuspension(ctx context.Context, kind string, suspended bool) (MaintenanceSuspension, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.acceptsWorkLocked() || !IsMaintenanceJob(kind) {
		return m.maintenanceSuspension, errors.New("background worker is unavailable")
	}
	if m.maintenanceSuspension.paused(kind) == suspended {
		return m.maintenanceSuspension, nil
	}
	if m.store != nil {
		query := `DELETE FROM maintenance_suspensions WHERE kind = ?`
		if suspended {
			query = `INSERT INTO maintenance_suspensions (kind) VALUES (?) ON CONFLICT(kind) DO NOTHING`
		}
		if _, err := m.store.db.ExecContext(ctx, query, kind); err != nil {
			return m.maintenanceSuspension, err
		}
	}
	for _, rec := range m.records {
		if rec.op.Kind == kind && (rec.op.State == StateQueued || rec.op.State == StateRunning) {
			paused := suspended || rec.individuallyPaused
			if err := rec.control.SetPaused(paused); err != nil {
				return m.maintenanceSuspension, err
			}
			rec.op.WorkerPaused, rec.op.Paused = suspended, paused
			rec.op.advanceUpdatedAt(time.Now())
			m.broadcastLocked(rec.op)
		}
	}
	m.recordMaintenanceSuspensionLocked(kind, suspended)
	if !suspended {
		m.scheduleLocked()
	}
	return m.maintenanceSuspension, nil
}

func (m *Manager) recordMaintenanceSuspensionLocked(kind string, suspended bool) {
	if kind == ThumbnailScanJobKind {
		m.maintenanceSuspension.Thumbnails = suspended
	} else {
		m.maintenanceSuspension.FolderSizes = suspended
	}
}
