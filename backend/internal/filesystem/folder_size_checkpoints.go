package filesystem

import (
	"log/slog"
	"time"

	"webfile/internal/foldersizecache"
)

const folderSizeCheckpointBatch = 512
const folderSizeCheckpointInterval = time.Second

// folderSizeCheckpoints publishes completed subtrees only. The final scan still
// writes the root and refreshes its nearest descendants in cache priority order.
func (s *Service) folderSizeCheckpoints(root string, job *folderSizeJob, started time.Time) (func(string, foldersizecache.Entry), func()) {
	updates := make(chan foldersizecache.Update, folderSizeCheckpointBatch)
	done := make(chan struct{})
	go func() {
		defer close(done)
		batch := make([]foldersizecache.Update, 0, folderSizeCheckpointBatch)
		timer := time.NewTicker(folderSizeCheckpointInterval)
		defer timer.Stop()
		first := true
		flush := func() {
			if len(batch) == 0 {
				return
			}
			if err := s.publishFolderSizeCheckpoints(root, job, started, batch); err != nil && job.checkpointError == nil {
				job.checkpointError = err
			}
			clear(batch)
			batch = batch[:0]
		}
		for {
			select {
			case <-job.checkpointCtx.Done():
				return
			case update, ok := <-updates:
				if !ok {
					flush()
					return
				}
				batch = append(batch, update)
				if first || !s.folderSizeCache.Persistent() || len(batch) == cap(batch) {
					first = false
					flush()
				}
			case <-timer.C:
				flush()
			}
		}
	}()
	checkpoint := func(path string, entry foldersizecache.Entry) {
		s.folderSizeMu.Lock()
		// A completed subtree may arrive at the callback as its manual lease is cancelled.
		manual := job.hasManualLease(time.Now()) || job.flushOnCancel
		s.folderSizeMu.Unlock()
		if !manual {
			return
		}
		// An invalidation or another scan after this scan began must win over
		// its partial results, regardless of when a batch reaches SQLite.
		entry.CalculatedAt, entry.Successful = started, true
		select {
		case updates <- foldersizecache.Update{Path: path, Entry: entry, NotAfter: started}:
		case <-job.checkpointCtx.Done():
		}
	}
	finish := func() {
		close(updates)
		<-done
	}
	return checkpoint, finish
}

func (job *folderSizeJob) hasManualLease(now time.Time) bool {
	for _, lease := range job.leases {
		if lease.cacheDescendants && now.Before(lease.until) {
			return true
		}
	}
	return false
}

func (s *Service) publishFolderSizeCheckpoints(root string, job *folderSizeJob, started time.Time, batch []foldersizecache.Update) error {
	now := time.Now()
	s.folderSizeMu.Lock()
	if s.folderSizePending[root] != job || job.checkpointCtx.Err() != nil {
		s.folderSizeMu.Unlock()
		return nil
	}
	cache := s.folderSizeCache
	persisted := batch[:0]
	for _, update := range batch {
		if s.folderSizePending[update.Path] != nil {
			continue
		}
		if !cache.Direct() {
			existing, _ := cache.Get(update.Path, now)
			if existing.CalculatedAt.After(started) {
				continue
			}
		}
		if cache.Persistent() {
			persisted = append(persisted, update)
		} else {
			cache.Set(update.Path, update.Entry)
		}
	}
	s.folderSizeMu.Unlock()
	if len(persisted) == 0 {
		return nil
	}
	if err := cache.Persist(job.checkpointCtx, persisted); err != nil {
		if job.checkpointCtx.Err() == nil {
			slog.Warn("persist folder-size checkpoints", "err", err)
			return err
		}
		return nil
	}
	if cache.Direct() {
		return nil
	}
	// Preload mode only advertises a checkpoint after the disk commit.
	s.folderSizeMu.Lock()
	defer s.folderSizeMu.Unlock()
	if s.folderSizePending[root] != job || job.checkpointCtx.Err() != nil {
		return nil
	}
	now = time.Now()
	for _, update := range persisted {
		existing, _ := cache.Get(update.Path, now)
		if s.folderSizePending[update.Path] == nil && !existing.CalculatedAt.After(started) {
			cache.Set(update.Path, update.Entry)
		}
	}
	return nil
}
