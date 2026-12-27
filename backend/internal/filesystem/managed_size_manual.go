package filesystem

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"webfile/internal/foldersizecache"
)

type managedManualSize struct {
	service  *Service
	ctx      context.Context
	scan     foldersizecache.ManualSizeScan
	root     *managedSizeRoot
	version  uint64
	base     string
	absolute string
	started  time.Time
	batch    []foldersizecache.CheckedTotal
	err      error
	baseline foldersizecache.Entry
	obsolete bool
}

// Until the queue knows all of an ancestor's contributions, keep the
// provenance of adjustments to its last complete cached total.
type cachedSizeRollup struct {
	original time.Time
	current  time.Time
	branches map[string]time.Time
}

func (rollup cachedSizeRollup) includes(folder string, calculated time.Time) bool {
	expected := rollup.original
	depth := 0
	for branch, revision := range rollup.branches {
		// A covering scan cannot use an older cached contribution when a
		// descendant has already been adjusted independently.
		if branch != folder && virtualWithin(folder, branch) {
			return false
		}
		if len(branch) > depth && virtualWithin(branch, folder) {
			depth, expected = len(branch), revision
		}
	}
	return expected.Equal(calculated)
}

func (s *Service) beginManagedManualSize(ctx context.Context, folder, absolute string, started time.Time) (*managedManualSize, error) {
	m := &s.managedSizes
	if folder == "" || m.queue == nil || !m.enabled.Load() {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	scope, root := m.scopeLocked(folder)
	if root == nil || !m.enabled.Load() {
		return nil, nil
	}
	configured, base, err := s.BackgroundFolder(scope)
	if err != nil {
		return nil, err
	}
	if !isSameOrDescendant(base, absolute) {
		return nil, fmt.Errorf("calculated folder is outside managed scope %q", scope)
	}
	relative := strings.TrimPrefix(strings.TrimPrefix(folder, scope), "/")
	if filepath.Join(base, filepath.FromSlash(relative)) != absolute {
		// The walk can follow symlinks in ancestors of the selected folder.
		// The managed hierarchy counts the actual branch, never the alias.
		return nil, nil
	}
	if err := m.queue.EnsureManagedSizeQueue(ctx, scope, configured.cacheID, time.Unix(0, 0)); err != nil {
		return nil, err
	}
	m.manualID++
	manual := &managedManualSize{service: s, ctx: ctx, root: root, version: root.version, base: base, absolute: absolute, started: started,
		scan:  foldersizecache.ManualSizeScan{ID: fmt.Sprintf("%s/%d", m.generation, m.manualID), Root: scope, Folder: folder},
		batch: make([]foldersizecache.CheckedTotal, 0, folderSizeCheckpointBatch)}
	if root.manualScans == nil {
		root.manualScans = make(map[*managedManualSize]struct{})
	}
	root.manualScans[manual] = struct{}{}
	manual.captureCachedBaseline()
	return manual, nil
}

// Before the queue's first verification, a manual calculation can still
// update a cached ancestor that demonstrably included the old contribution.
func (manual *managedManualSize) captureCachedBaseline() {
	entry, found, err := manual.service.managedSizeEntry(manual.ctx, manual.absolute, manual.started)
	if err != nil || !found || !entry.Successful || entry.Incomplete || entry.Restored {
		return
	}
	manual.baseline = entry
}

func (manual *managedManualSize) observe(absolute string, entry foldersizecache.Entry) {
	if manual.err != nil || entry.Incomplete || !entry.DirectBytesKnown {
		return
	}
	relative, err := filepath.Rel(manual.absolute, absolute)
	if err != nil {
		manual.err = err
		return
	}
	folder := manual.scan.Folder
	if relative != "." {
		folder = VirtualJoin(folder, filepath.ToSlash(relative))
	}
	manual.batch = append(manual.batch, foldersizecache.CheckedTotal{Path: folder, Entry: entry})
	if len(manual.batch) == cap(manual.batch) {
		manual.flush()
	}
}

func (manual *managedManualSize) flush() {
	if manual.err == nil && len(manual.batch) != 0 {
		manual.err = manual.service.managedSizes.queue.StageManagedSizeScan(manual.ctx, manual.scan.ID, manual.batch)
		manual.batch = manual.batch[:0]
	}
}

func (manual *managedManualSize) commit(size int64) (bool, error) {
	manual.flush()
	if manual.err != nil {
		return false, manual.err
	}
	s, scan := manual.service, manual.scan
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	scope, root := m.scopeLocked(scan.Folder)
	if !m.enabled.Load() || scope != scan.Root || root != manual.root || root.version != manual.version || manual.obsolete {
		return false, nil
	}
	scan.Generation = m.generation
	scan.Finished = managedSizeCalculatedAt(time.Now(), manual.baseline)
	scan.Due = scan.Finished.Add(s.folderSizeCache.Policy.FreshFor)
	if err := m.queue.ApplyManagedSizeScan(manual.ctx, scan); err != nil {
		return false, err
	}
	manual.scan = scan
	manual.scan.ID = ""
	root.version++
	for other := range root.manualScans {
		if other == manual || other.version != manual.version {
			continue
		}
		overlap := virtualWithin(scan.Folder, other.scan.Folder) || virtualWithin(other.scan.Folder, scan.Folder)
		if overlap && other.started.Before(manual.started) {
			other.obsolete = true
		}
		other.version = root.version
	}
	for changed := range root.changes {
		if virtualWithin(scan.Folder, changed) {
			delete(root.changes, changed)
		}
	}
	root.due = time.Unix(0, 0)
	publisher := managedSizeScan{service: s, work: &ManagedSizeWork{Path: scan.Root}}
	if err := publisher.publishQueuedSizes(manual.ctx, manual.base); err != nil {
		return true, err
	}
	if err := manual.publishCachedBaseline(size); err != nil {
		return true, err
	}
	due, err := m.queue.NextManagedSizeDue(manual.ctx, scan.Root)
	if err == nil {
		root.due = due
	}
	return true, err
}

func (manual *managedManualSize) publishCachedBaseline(size int64) error {
	if !manual.baseline.Successful {
		return nil
	}
	delta := size - manual.baseline.Size
	s := manual.service
	var updates []foldersizecache.Update
	rollups := make(map[string]cachedSizeRollup)
	for folder, absolute := manual.scan.Folder, manual.absolute; folder != manual.scan.Root; {
		folder, absolute = path.Dir(folder), filepath.Dir(absolute)
		current, found, err := s.managedSizeEntry(manual.ctx, absolute, time.Now())
		if err != nil {
			return err
		}
		if !found || !current.Successful || current.Incomplete || current.Restored {
			continue
		}
		previous := current.CalculatedAt
		rollup, tracked := manual.root.cachedRollups[absolute]
		if pending, ok := manual.root.pendingRollups[absolute]; ok && previous.Equal(pending.NotAfter) {
			current = pending.Entry
		}
		if !tracked || !rollup.current.Equal(current.CalculatedAt) {
			rollup = cachedSizeRollup{original: current.CalculatedAt}
		}
		if current.Size < manual.baseline.Size || !rollup.includes(manual.scan.Folder, manual.baseline.CalculatedAt) {
			continue
		}
		current.Size += delta
		current.CalculatedAt = managedSizeCalculatedAt(manual.scan.Finished, current)
		rollup.current = current.CalculatedAt
		rollup.branches = maps.Clone(rollup.branches)
		if rollup.branches == nil {
			rollup.branches = make(map[string]time.Time)
		}
		for branch := range rollup.branches {
			if virtualWithin(manual.scan.Folder, branch) {
				delete(rollup.branches, branch)
			}
		}
		rollup.branches[manual.scan.Folder] = manual.scan.Finished
		rollups[absolute] = rollup
		updates = append(updates, foldersizecache.Update{Path: absolute, Entry: current, NotAfter: previous})
	}
	publication, err := s.persistManagedSizeUpdatesWithDeferred(manual.ctx, slices.Clone(updates), false)
	if err != nil {
		return err
	}
	if len(rollups) != 0 && manual.root.cachedRollups == nil {
		manual.root.cachedRollups = make(map[string]cachedSizeRollup)
	}
	for _, update := range updates {
		manual.root.cachedRollups[update.Path] = rollups[update.Path]
		if publication.waiting[update.Path] {
			if manual.root.pendingRollups == nil {
				manual.root.pendingRollups = make(map[string]foldersizecache.Update)
			}
			manual.root.pendingRollups[update.Path] = update
		} else {
			delete(manual.root.pendingRollups, update.Path)
		}
	}
	if len(manual.root.pendingRollups) != 0 && manual.root.replayAt.IsZero() {
		manual.root.replayAt = time.Now().Add(time.Second)
	}
	return nil
}

func (manual *managedManualSize) discard() {
	m := &manual.service.managedSizes
	m.mu.Lock()
	delete(manual.root.manualScans, manual)
	m.mu.Unlock()
	if manual.scan.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(manual.service.folderSizeContext, 2*time.Second)
	defer cancel()
	if err := manual.service.managedSizes.queue.DiscardManagedSizeScan(ctx, manual.scan.ID); err != nil && ctx.Err() == nil {
		slog.Warn("discard staged managed folder sizes", "path", manual.scan.Folder, "err", err)
	}
}
