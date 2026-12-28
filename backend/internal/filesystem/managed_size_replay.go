package filesystem

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"webfile/internal/foldersizecache"
)

type ManagedSizeUpdate struct {
	Scope string   `json:"scope"`
	Paths []string `json:"paths,omitempty"`
}

// Cache publication can lag queue commits during a manual scan or restart.
// Replay it independently of checks, including while the worker is suspended.
func (s *Service) replayManagedSizeCache(ctx context.Context, now time.Time) {
	m := &s.managedSizes
	if m.queue == nil || !m.enabled.Load() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var scope string
	var next *managedSizeRoot
	for p, root := range m.roots {
		if root.replayAt.IsZero() || root.replayAt.After(now) {
			continue
		}
		if next == nil || root.replayAt.Before(next.replayAt) || root.replayAt.Equal(next.replayAt) && p < scope {
			scope, next = p, root
		}
	}
	if next == nil {
		return
	}
	if err := s.replayManagedRoot(ctx, scope, next); err != nil && ctx.Err() == nil {
		next.replayAt = now.Add(time.Minute)
		slog.Warn("replay managed folder sizes", "path", scope, "err", err)
	}
}

func (m *managedFolderSizes) publishSizeUpdate(update ManagedSizeUpdate) {
	m.updatesMu.Lock()
	defer m.updatesMu.Unlock()
	for subscriber := range m.subscribers {
		select {
		case subscriber <- update:
		default:
		}
	}
}

func (s *Service) publishManagedSizePaths(scope, base string, published map[string]bool) {
	paths := make([]string, 0, len(published))
	for absolute := range published {
		if relative, err := filepath.Rel(base, absolute); err == nil && isSameOrDescendant(base, absolute) {
			paths = append(paths, VirtualJoin(scope, filepath.ToSlash(relative)))
		}
	}
	if len(paths) != 0 {
		s.managedSizes.publishSizeUpdate(ManagedSizeUpdate{Scope: scope, Paths: paths})
	}
}

func (s *Service) SubscribeManagedSizeUpdates() (<-chan ManagedSizeUpdate, func()) {
	m := &s.managedSizes
	subscriber := make(chan ManagedSizeUpdate, 16)
	m.updatesMu.Lock()
	if m.subscribers == nil {
		m.subscribers = make(map[chan ManagedSizeUpdate]struct{})
	}
	m.subscribers[subscriber] = struct{}{}
	m.updatesMu.Unlock()
	return subscriber, func() {
		m.updatesMu.Lock()
		defer m.updatesMu.Unlock()
		if _, present := m.subscribers[subscriber]; present {
			delete(m.subscribers, subscriber)
			close(subscriber)
		}
	}
}

func (s *Service) replayManagedRoot(ctx context.Context, scope string, root *managedSizeRoot) error {
	configured, base, err := s.BackgroundFolder(scope)
	if err != nil {
		return err
	}
	m := &s.managedSizes
	if err := m.queue.EnsureManagedSizeQueue(ctx, scope, configured.cacheID, time.Unix(0, 0)); err != nil {
		return err
	}
	if root.restoreMemory {
		totals, err := m.queue.ManagedSizeTotalsToRestore(ctx, scope, s.folderSizeCache.Policy.MaxEntries)
		if err != nil {
			return err
		}
		updates := make([]foldersizecache.Update, 0, len(totals))
		for _, total := range totals {
			if update, ok := managedQueueCacheUpdate(base, scope, total, true); ok {
				updates = append(updates, update)
			}
		}
		publication, err := s.persistManagedSizeUpdatesWithDeferred(ctx, updates, true)
		if err != nil {
			return err
		}
		root.restoreMemory = len(publication.waiting) != 0
		if len(publication.published) != 0 {
			m.publishSizeUpdate(ManagedSizeUpdate{Scope: scope})
		}
	}
	publisher := managedSizeScan{service: s, work: &ManagedSizeWork{Path: scope}}
	if err := publisher.publishQueuedSizes(ctx, base); err != nil {
		return err
	}
	return s.replayCachedSizeRollups(ctx, scope, base, root)
}

// A cached-only ancestor can also have a pending foreground calculation.
// Replay its proven adjustment unless another calculation replaced its base.
func (s *Service) replayCachedSizeRollups(ctx context.Context, scope, base string, root *managedSizeRoot) error {
	updates := make([]foldersizecache.Update, 0, len(root.pendingRollups))
	for absolute, update := range root.pendingRollups {
		current, found, err := s.managedSizeEntry(ctx, absolute, time.Now())
		if err != nil {
			return err
		}
		if !found || !current.CalculatedAt.Equal(update.NotAfter) {
			delete(root.pendingRollups, absolute)
			delete(root.cachedRollups, absolute)
			continue
		}
		updates = append(updates, update)
	}
	publication, err := s.persistManagedSizeUpdatesWithDeferred(ctx, updates, false)
	if err != nil {
		return err
	}
	for absolute := range root.pendingRollups {
		if !publication.waiting[absolute] {
			delete(root.pendingRollups, absolute)
		}
	}
	s.publishManagedSizePaths(scope, base, publication.published)
	return nil
}
