package operations

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	FolderSizeJobKind     = "calculate_size"
	VideoThumbnailJobKind = "video_thumbnail"
	ThumbnailScanJobKind  = "generate_thumbnails"
	ManagedSizeJobKind    = "refresh_folder_sizes"
)

func IsMaintenanceJob(kind string) bool {
	return kind == ThumbnailScanJobKind || kind == ManagedSizeJobKind
}

func IsOperationJob(kind string) bool {
	return kind == FolderSizeJobKind || IsMaintenanceJob(kind)
}

// JobHistoryRef identifies the version of a finished job that the user confirmed.
type JobHistoryRef struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updated_at"`
	Path      string    `json:"path,omitempty"`
}

func (m *Manager) RemoveJobHistory(ctx context.Context, targets []JobHistoryRef) ([]JobHistoryRef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	matches := make([]JobHistoryRef, 0, len(targets))
	for _, target := range targets {
		switch target.Kind {
		case FolderSizeJobKind, ThumbnailScanJobKind, ManagedSizeJobKind:
			rec := m.records[target.ID]
			if rec != nil && rec.op.Kind == target.Kind && terminalState(rec.op.State) && rec.op.UpdatedAt.Equal(target.UpdatedAt) {
				matches = append(matches, target)
			}
		case VideoThumbnailJobKind:
			if m.store != nil {
				matches = append(matches, target)
			}
		}
	}

	removed := matches
	if m.store != nil && len(matches) != 0 {
		var err error
		removed, err = m.store.removeJobHistory(ctx, matches)
		if err != nil {
			return nil, err
		}
	}
	for _, target := range removed {
		if IsOperationJob(target.Kind) {
			delete(m.records, target.ID)
		}
	}
	return removed, nil
}

func (s *Store) removeJobHistory(ctx context.Context, targets []JobHistoryRef) ([]JobHistoryRef, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	folderSizes, err := tx.PrepareContext(ctx, `
DELETE FROM tasks WHERE id = ? AND kind = ? AND updated_at = ?
AND state IN ('completed', 'failed', 'cancelled', 'interrupted')`)
	if err != nil {
		return nil, err
	}
	defer folderSizes.Close()
	thumbnails, err := tx.PrepareContext(ctx, `
DELETE FROM thumbnail_failures WHERE id = ? AND updated_at = ? RETURNING path`)
	if err != nil {
		return nil, err
	}
	defer thumbnails.Close()
	removed := make([]JobHistoryRef, 0, len(targets))
	for _, target := range targets {
		if target.Kind == VideoThumbnailJobKind {
			err := thumbnails.QueryRowContext(ctx, target.ID, target.UpdatedAt.UnixNano()).Scan(&target.Path)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			removed = append(removed, target)
			continue
		}
		result, err := folderSizes.ExecContext(ctx, target.ID, target.Kind, formatTime(target.UpdatedAt))
		if err != nil {
			return nil, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if count > 0 {
			removed = append(removed, target)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return removed, nil
}
