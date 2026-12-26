package operations

import (
	"errors"
	"os"
)

// Compression staging is independent of task history retention so trimming an
// interrupted task cannot lose the receipt before worker startup cleanup.
func (m *Manager) TrackCompressionStage(directory string, receipt []byte) (func() error, error) {
	if m.store == nil {
		return nil, nil
	}
	_, err := m.store.db.Exec("INSERT INTO compression_staging(directory, receipt) VALUES (?, ?)", directory, receipt)
	if err != nil {
		return nil, err
	}
	return func() error { return m.store.forgetCompressionStage(directory) }, nil
}

func (s *Store) forgetCompressionStage(directory string) error {
	_, err := s.db.Exec("DELETE FROM compression_staging WHERE directory = ?", directory)
	return err
}

func (m *Manager) RecoverCompressionStages(clean func([]byte) error) error {
	if m.store == nil {
		return nil
	}
	return m.store.recoverCompressionStages(clean)
}

// RecoverStoredCompressionStages is used after an elevated worker has exited,
// before the launcher discards its isolated state directory.
func RecoverStoredCompressionStages(database string, clean func([]byte) error) error {
	if _, err := os.Stat(database); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	store, err := OpenStore(database)
	if err != nil {
		return err
	}
	defer store.Close()
	return store.recoverCompressionStages(clean)
}

func (s *Store) recoverCompressionStages(clean func([]byte) error) error {
	rows, err := s.db.Query("SELECT directory, receipt FROM compression_staging")
	if err != nil {
		return err
	}
	defer rows.Close()
	receipts := make(map[string][]byte)
	for rows.Next() {
		var directory string
		var receipt []byte
		if err := rows.Scan(&directory, &receipt); err != nil {
			return err
		}
		receipts[directory] = receipt
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var result error
	for directory, receipt := range receipts {
		if err := clean(receipt); err != nil {
			result = errors.Join(result, err)
			continue
		}
		result = errors.Join(result, s.forgetCompressionStage(directory))
	}
	return result
}
