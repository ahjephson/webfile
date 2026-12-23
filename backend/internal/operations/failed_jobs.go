package operations

import (
	"context"
	"time"
)

const (
	FolderSizeJobKind     = "calculate_size"
	VideoThumbnailJobKind = "video_thumbnail"
)

// FailedJobRef identifies the version of a failure that the user confirmed.
type FailedJobRef struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (m *Manager) RemoveFailedJobs(ctx context.Context, targets []FailedJobRef) ([]FailedJobRef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	matches := make([]FailedJobRef, 0, len(targets))
	for _, target := range targets {
		switch target.Kind {
		case FolderSizeJobKind:
			rec := m.records[target.ID]
			if rec != nil && rec.op.Kind == FolderSizeJobKind && rec.op.State == StateFailed && rec.op.UpdatedAt.Equal(target.UpdatedAt) {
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
		removed, err = m.store.removeFailedJobs(ctx, matches)
		if err != nil {
			return nil, err
		}
	}
	for _, target := range removed {
		if target.Kind == FolderSizeJobKind {
			delete(m.records, target.ID)
		}
	}
	return removed, nil
}

func (s *Store) removeFailedJobs(ctx context.Context, targets []FailedJobRef) ([]FailedJobRef, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	folderSizes, err := tx.PrepareContext(ctx, `
DELETE FROM tasks WHERE id = ? AND kind = 'calculate_size' AND state = 'failed' AND updated_at = ?`)
	if err != nil {
		return nil, err
	}
	defer folderSizes.Close()
	thumbnails, err := tx.PrepareContext(ctx, `
DELETE FROM thumbnail_failures WHERE id = ? AND updated_at = ?`)
	if err != nil {
		return nil, err
	}
	defer thumbnails.Close()
	removed := make([]FailedJobRef, 0, len(targets))
	for _, target := range targets {
		statement, timestamp := thumbnails, any(target.UpdatedAt.UnixNano())
		if target.Kind == FolderSizeJobKind {
			statement, timestamp = folderSizes, formatTime(target.UpdatedAt)
		}
		result, err := statement.ExecContext(ctx, target.ID, timestamp)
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
