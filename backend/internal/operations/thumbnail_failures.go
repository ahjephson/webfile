package operations

import (
	"context"
	"time"

	"webfile/internal/clienterror"
)

const thumbnailFailureLimit = 200
const thumbnailFailureLifetime = 30 * 24 * time.Hour

type ThumbnailFailure struct {
	ID          string    `json:"id"`
	Path        string    `json:"path"`
	Phase       string    `json:"phase"`
	Error       string    `json:"error"`
	UpdatedAt   time.Time `json:"updated_at"`
	Occurrences int       `json:"occurrences"`
}

func (m *Manager) RecordThumbnailFailure(failure ThumbnailFailure) error {
	if m.store == nil {
		return nil
	}
	tx, err := m.store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM thumbnail_failures WHERE updated_at < ?`,
		failure.UpdatedAt.Add(-thumbnailFailureLifetime).UnixNano()); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO thumbnail_failures (path, id, phase, error, updated_at, occurrences)
VALUES (?, ?, ?, ?, ?, 1)
ON CONFLICT(path) DO UPDATE SET id = excluded.id, phase = excluded.phase, error = excluded.error,
    updated_at = excluded.updated_at, occurrences = thumbnail_failures.occurrences + 1
WHERE excluded.updated_at > thumbnail_failures.updated_at`,
		failure.Path, failure.ID, failure.Phase, clienterror.Stored(failure.Error), failure.UpdatedAt.UnixNano()); err != nil {
		return err
	}
	if _, err := tx.Exec(`
DELETE FROM thumbnail_failures WHERE path IN (
    SELECT path FROM thumbnail_failures ORDER BY updated_at DESC LIMIT -1 OFFSET ?
)`, thumbnailFailureLimit); err != nil {
		return err
	}
	return tx.Commit()
}

func (m *Manager) ListThumbnailFailures(ctx context.Context) ([]ThumbnailFailure, error) {
	failures := []ThumbnailFailure{}
	if m.store == nil {
		return failures, nil
	}
	rows, err := m.store.db.QueryContext(ctx, `
SELECT id, path, phase, error, updated_at, occurrences FROM thumbnail_failures
WHERE updated_at >= ? ORDER BY updated_at DESC`, time.Now().Add(-thumbnailFailureLifetime).UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var failure ThumbnailFailure
		var timestamp int64
		if err := rows.Scan(&failure.ID, &failure.Path, &failure.Phase, &failure.Error, &timestamp, &failure.Occurrences); err != nil {
			return nil, err
		}
		failure.UpdatedAt = time.Unix(0, timestamp).UTC()
		failure.Error = clienterror.Stored(failure.Error)
		failures = append(failures, failure)
	}
	return failures, rows.Err()
}

func (m *Manager) DismissThumbnailFailure(ctx context.Context, id string, updatedAt time.Time) error {
	if m.store == nil {
		return nil
	}
	_, err := m.store.db.ExecContext(ctx, `DELETE FROM thumbnail_failures WHERE id = ? AND updated_at <= ?`, id, updatedAt.UnixNano())
	return err
}
