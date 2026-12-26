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
		if m.maintenanceControls[kind] != nil {
			if err := m.applyMaintenanceSuspensionLocked(kind, true); err != nil {
				return err
			}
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
	if !m.acceptsWorkLocked() || m.maintenanceControls[kind] == nil {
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
	if err := m.applyMaintenanceSuspensionLocked(kind, suspended); err != nil {
		return m.maintenanceSuspension, err
	}
	for _, rec := range m.records {
		if rec.op.Kind == kind && (rec.op.State == StateQueued || rec.op.State == StateRunning) {
			rec.op.Paused = suspended
			rec.op.advanceUpdatedAt(time.Now())
			m.broadcastLocked(rec.op)
		}
	}
	if !suspended {
		m.scheduleLocked()
	}
	return m.maintenanceSuspension, nil
}

func (m *Manager) applyMaintenanceSuspensionLocked(kind string, suspended bool) error {
	if err := m.maintenanceControls[kind].SetPaused(suspended); err != nil {
		return err
	}
	if kind == ThumbnailScanJobKind {
		m.maintenanceSuspension.Thumbnails = suspended
	} else {
		m.maintenanceSuspension.FolderSizes = suspended
	}
	return nil
}
