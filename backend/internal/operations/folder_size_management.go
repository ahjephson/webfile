package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"webfile/internal/foldersizecache"
)

type FolderSizeManagement struct {
	Enabled bool                                  `json:"enabled"`
	Roots   []string                              `json:"roots"`
	Issues  map[string]foldersizecache.ScanIssues `json:"issues,omitempty"`
}

func (m *Manager) LoadFolderSizeManagement(ctx context.Context) (FolderSizeManagement, error) {
	var settings FolderSizeManagement
	if m.store == nil {
		return settings, nil
	}
	var data []byte
	err := m.store.db.QueryRowContext(ctx, `SELECT settings_json FROM folder_size_management WHERE singleton=1`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &settings)
	}
	return settings, err
}

func (m *Manager) SaveFolderSizeManagement(ctx context.Context, settings FolderSizeManagement) error {
	if m.store == nil {
		return nil
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO folder_size_management (singleton, settings_json) VALUES (1, ?)
ON CONFLICT(singleton) DO UPDATE SET settings_json=excluded.settings_json`, data)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT root FROM folder_size_verification`)
	if err != nil {
		return err
	}
	var removed []string
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			rows.Close()
			return err
		}
		if !settings.Enabled || !slices.Contains(settings.Roots, root) {
			removed = append(removed, root)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, root := range removed {
		if _, err := tx.ExecContext(ctx, `DELETE FROM folder_size_verification WHERE root=?`, root); err != nil {
			return err
		}
	}
	if err := removeUnmanagedQueues(ctx, tx, settings.Roots); err != nil {
		return err
	}
	return tx.Commit()
}

func (m *Manager) LoadFolderSizeVerification(ctx context.Context, root string) ([]byte, error) {
	if m.store == nil {
		return nil, nil
	}
	var data []byte
	err := m.store.db.QueryRowContext(ctx, `SELECT checkpoint_json FROM folder_size_verification WHERE root=?`, root).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return data, err
}

// Invalidate the resume position without deleting the per-folder rows on a
// file operation's path. The next fresh verification replaces those rows.
func (m *Manager) InvalidateFolderSizeVerification(ctx context.Context, root string) error {
	if m.store == nil {
		return nil
	}
	_, err := m.store.db.ExecContext(ctx, "UPDATE folder_size_verification SET checkpoint_json = X'' WHERE root = ?", root)
	return err
}

func (m *Manager) LoadFolderSizeVerificationTotals(ctx context.Context, root string, limit int) ([]foldersizecache.VerificationTotal, error) {
	if m.store == nil {
		return nil, nil
	}
	rows, err := m.store.db.QueryContext(ctx, `SELECT relative, entry_json FROM folder_size_verification_totals
WHERE root=? ORDER BY updated_at DESC, relative LIMIT ?`, root, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var totals []foldersizecache.VerificationTotal
	for rows.Next() {
		var total foldersizecache.VerificationTotal
		var data []byte
		if err := rows.Scan(&total.Relative, &data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &total.Entry); err != nil {
			return nil, err
		}
		totals = append(totals, total)
	}
	return totals, rows.Err()
}

func (m *Manager) SaveFolderSizeVerification(ctx context.Context, root string, data []byte, replace bool, totals []foldersizecache.VerificationTotal, limit int) error {
	if m.store == nil {
		return nil
	}
	if data == nil {
		_, err := m.store.db.ExecContext(ctx, `DELETE FROM folder_size_verification WHERE root=?`, root)
		return err
	}
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if replace {
		if _, err := tx.ExecContext(ctx, `DELETE FROM folder_size_verification WHERE root=?`, root); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO folder_size_verification (root, checkpoint_json) VALUES (?, ?)
ON CONFLICT(root) DO UPDATE SET checkpoint_json=excluded.checkpoint_json`, root, data)
	if err != nil {
		return err
	}
	if limit > 0 && len(totals) > 0 {
		if err := saveFolderSizeVerificationTotals(ctx, tx, root, totals, limit); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func saveFolderSizeVerificationTotals(ctx context.Context, tx *sql.Tx, root string, totals []foldersizecache.VerificationTotal, limit int) error {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO folder_size_verification_totals (root, relative, entry_json, updated_at)
VALUES (?, ?, ?, ?) ON CONFLICT(root, relative) DO UPDATE SET entry_json=excluded.entry_json, updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := time.Now().UnixNano()
	for _, total := range totals {
		data, err := json.Marshal(total.Entry)
		if err != nil {
			return err
		}
		relative := total.Relative
		if relative == nil {
			relative = []byte{}
		}
		if _, err := stmt.ExecContext(ctx, root, relative, data, now); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM folder_size_verification_totals WHERE root=? AND relative IN (
SELECT relative FROM folder_size_verification_totals WHERE root=? ORDER BY updated_at DESC, relative LIMIT -1 OFFSET ?)`, root, root, limit)
	return err
}
