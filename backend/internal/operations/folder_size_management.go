package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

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
	_, err = m.store.db.ExecContext(ctx, `INSERT INTO folder_size_management (singleton, settings_json) VALUES (1, ?)
ON CONFLICT(singleton) DO UPDATE SET settings_json=excluded.settings_json`, data)
	return err
}
