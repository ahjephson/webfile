package filesystem

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const uploadRetention = 7 * 24 * time.Hour

// SetExpiryHandler coordinates staging expiry with task history. It runs
// outside the upload lock and receives a callback that rechecks the snapshot.
func (m *UploadManager) SetExpiryHandler(expire func(string, func() (bool, error)) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire = expire
}

func (m *UploadManager) pruneIfDue(now time.Time) error {
	m.mu.Lock()
	if now.Before(m.nextPrune) {
		m.mu.Unlock()
		return nil
	}
	m.nextPrune = now.Add(time.Hour)
	m.mu.Unlock()
	return m.Prune(now)
}

// RunCleanup expires idle staging at startup and hourly, including workers that
// stay running without receiving another upload. Active writers are preserved.
func (m *UploadManager) RunCleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if err := m.pruneIfDue(time.Now()); err != nil {
			slog.Warn("clean abandoned uploads", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *UploadManager) Prune(now time.Time) error {
	entries, err := os.ReadDir(m.baseDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	referenced := make(map[string]bool)
	var result error
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		m.mu.Lock()
		record, readErr := m.readRecordLocked(id)
		expire := m.expire
		m.mu.Unlock()
		if readErr == nil {
			referenced[record.TempName] = true
			if now.Sub(record.UpdatedAt) < uploadRetention {
				continue
			}
			discard := func() (bool, error) { return m.expireCheckpoint(id, record, now) }
			if expire != nil {
				result = errors.Join(result, expire(record.OperationID, discard))
			} else {
				_, err := discard()
				result = errors.Join(result, err)
			}
		}
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".part") || referenced[entry.Name()] {
			continue
		}
		id, _, _ := strings.Cut(entry.Name(), "-")
		m.mu.Lock()
		if m.active[id] == nil {
			info, statErr := entry.Info()
			if statErr == nil && now.Sub(info.ModTime()) >= uploadRetention {
				result = errors.Join(result, removeUploadFile(filepath.Join(m.baseDir, entry.Name())))
			}
		}
		m.mu.Unlock()
	}
	return result
}

func (m *UploadManager) expireCheckpoint(id string, snapshot uploadRecord, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	record, err := m.readRecordLocked(id)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if m.active[id] != nil || record.TempName != snapshot.TempName || !record.UpdatedAt.Equal(snapshot.UpdatedAt) {
		return false, nil
	}
	info, err := os.Stat(filepath.Join(m.baseDir, record.TempName))
	if !errors.Is(err, os.ErrNotExist) {
		if err != nil || now.Sub(info.ModTime()) < uploadRetention {
			return false, err
		}
	}
	if err := m.discardLocked(id, record); err != nil {
		return false, err
	}
	return true, nil
}

func removeUploadFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (m *UploadManager) discardLocked(id string, record uploadRecord) error {
	if cancel := m.active[id]; cancel != nil {
		cancel()
	}
	if err := removeUploadFile(filepath.Join(m.baseDir, record.TempName)); err != nil {
		return err
	}
	return removeUploadFile(m.recordPath(id))
}

// Discard is also used when failed/interrupted task history is explicitly removed.
func (m *UploadManager) Discard(id string) error {
	return m.discard(id, time.Time{})
}

// DiscardBefore protects a checkpoint already claimed by a newer upload init
// while the previous attempt is still visible in task history.
func (m *UploadManager) DiscardBefore(id string, updatedAt time.Time) error {
	return m.discard(id, updatedAt)
}

func (m *UploadManager) discard(id string, updatedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	record, err := m.readRecordLocked(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !updatedAt.IsZero() && (record.UpdatedAt.After(updatedAt) || m.active[id] != nil) {
		return nil
	}
	return m.discardLocked(id, record)
}
