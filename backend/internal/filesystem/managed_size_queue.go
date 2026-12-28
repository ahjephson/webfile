package filesystem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/foldersizecache"
	"webfile/internal/taskcontrol"
)

// Bound each history item without losing any of the queued checks.
const managedFoldersPerJob = 64
const managedSizePreviewLimit = 5

type folderCheckCheckpoint struct {
	Generation string
	Restarted  bool
	Visit      int64
	Started    time.Time
	Frame      verificationDirectory
	Issues     foldersizecache.ScanIssues
	Failed     int64
}

func (scan *managedSizeScan) checkQueuedFolder(ctx context.Context, base string, save func(ManagedSizeSettings) error) (bool, error) {
	s, work := scan.service, scan.work
	m := &s.managedSizes
	now := time.Now()
	if !work.queueReady {
		if err := scan.prepareQueuedSizes(ctx, base, now); err != nil {
			return false, err
		}
		work.queueReady = true
	}
	folders, err := m.queue.NextManagedSizeFolders(ctx, work.Path, now, 1+managedSizePreviewLimit)
	if err != nil {
		return false, verificationStoreError("Could not select the next folder.", err)
	}
	if len(folders) == 0 || work.checked >= managedFoldersPerJob {
		m.mu.Lock()
		defer m.mu.Unlock()
		root := m.roots[work.Path]
		if !m.enabled.Load() || root == nil || root.work != work || root.version != work.version {
			return false, errManagedSizeChanged
		}
		if since := root.issues.LegacyOverflowSince; since > 0 {
			checked, err := m.queue.ManagedSizeDiagnosticsCheckedSince(ctx, work.Path, since)
			if err != nil {
				return false, verificationStoreError("Could not check diagnostic coverage.", err)
			}
			if checked {
				report := root.issues
				report.LegacyOverflowSince = 0
				report.More = len(report.OverflowFolders) != 0
				if _, err := m.saveIssuesLocked(work.Path, root, report, save); err != nil {
					return false, verificationStoreError("Could not save the folder check diagnostics.", err)
				}
			}
		}
		if work.publishCount > 0 {
			if err := scan.publishQueuedSizes(ctx, base); err != nil {
				return false, err
			}
		}
		work.nextDue, err = m.queue.NextManagedSizeDue(ctx, work.Path)
		if err != nil {
			return false, verificationStoreError("Could not read the next folder check time.", err)
		}
		if work.failed != 0 {
			return false, clienterror.WithDiagnostic(clienterror.New("managed size refresh incomplete", clienterror.FolderSizeFailed),
				fmt.Sprintf("%d entries could not be read. Previously calculated totals are retained where available.", work.failed))
		}
		return false, nil
	}
	folder := folders[0]
	var checkpoint folderCheckCheckpoint
	if len(folder.Checkpoint) != 0 {
		if err := json.Unmarshal(folder.Checkpoint, &checkpoint); err != nil {
			return false, verificationStoreError("Could not read the saved folder position.", err)
		}
		if checkpoint.Generation != m.generation {
			// File lengths can change while the worker is offline without
			// changing the directory identity. Recheck only this folder.
			checkpoint = folderCheckCheckpoint{Generation: m.generation, Restarted: true,
				Started: now, Visit: max(now.UnixNano(), checkpoint.Visit+1)}
		}
	} else {
		checkpoint = folderCheckCheckpoint{Generation: m.generation, Started: now, Visit: now.UnixNano()}
	}
	reason := "periodic"
	switch {
	case folder.Changed != "":
		reason = "change"
	case checkpoint.Restarted:
		reason = "restart"
	case folder.Unchecked:
		reason = "discovery"
	}
	scan.progress = ManagedSizeProgress{Updated: work.checked - work.unreadable, Failed: work.failed + checkpoint.Failed,
		Folder: folder.Path, Reason: reason, Changed: folder.Changed}
	for _, upcoming := range folders[1:] {
		scan.progress.Upcoming = append(scan.progress.Upcoming, upcoming.Path)
	}
	scan.started, scan.issues = checkpoint.Started, checkpoint.Issues
	if err := scan.setCurrent(folder.Path); err != nil {
		return false, err
	}
	scan.report(scan.progress)
	if err := scan.waitForForeground(ctx); err != nil {
		return false, err
	}
	if err := taskcontrol.Wait(ctx); err != nil {
		return false, err
	}
	if !virtualWithin(work.Path, folder.Path) {
		return false, verificationStoreError("The folder check is outside the managed root.", fs.ErrInvalid)
	}
	if err := scan.permitQueuedMetadata(ctx); err != nil {
		return false, err
	}
	_, absolute, openErr := s.BackgroundFolder(folder.Path)
	delay := s.folderSizeCache.Policy.FreshFor
	update := foldersizecache.CheckBatch{Generation: m.generation, Folder: folder.Path, Changed: folder.Changed, Discovered: now}
	missing := false
	if openErr == nil {
		policy := s.folderSizeCache.Policy
		state := managedVerification{Started: scan.started, Stack: []verificationDirectory{checkpoint.Frame}}
		batch := verificationBatch{scan: scan, state: &state, base: absolute, folder: folder.Path,
			deadline: time.Now().Add(policy.RefreshBatchDuration), duration: policy.RefreshBatchDuration,
			remaining: managedVerificationBatch, grantSize: scan.grantSize(), tickets: work.tickets}
		if err := batch.walkDirectory(ctx); err != nil {
			return false, err
		}
		work.tickets = batch.tickets
		checkpoint.Frame = state.Stack[0]
		// A new directory identity invalidates names observed before its
		// cursor was reset. A visit ID fences the discovery rows accordingly.
		if batch.reset || batch.retry {
			checkpoint.Visit = max(time.Now().UnixNano(), checkpoint.Visit+1)
		}
		if batch.retry {
			batch.children = nil
		}
		update.Visit, update.Children = checkpoint.Visit, batch.children
		switch {
		case batch.entry == nil:
			checkpoint.Issues = scan.issues
			checkpoint.Failed = scan.progress.Failed - work.failed
			data, err := json.Marshal(checkpoint)
			if err != nil {
				return false, verificationStoreError("Could not encode the folder position.", err)
			}
			update.Checkpoint = data
		case batch.entry.Incomplete:
			delay = min(delay, 15*time.Minute)
		default:
			batch.entry.CalculatedAt = scan.started
			update.Entry = batch.entry
		}
	} else {
		missing = folder.Path != work.Path && (errors.Is(openErr, fs.ErrNotExist) || errors.Is(openErr, syscall.ENOTDIR))
		if !missing {
			scan.issue(folder.Path, openErr)
		}
		delay = min(delay, 15*time.Minute)
	}
	update.NextDue = time.Now().Add(delay)
	update.RecheckParent = missing
	if err := scan.commitQueuedFolder(ctx, base, update, save); err != nil {
		return false, err
	}
	if update.Checkpoint == nil {
		work.checked++
		work.failed = scan.progress.Failed
		if update.Entry != nil {
			scan.progress.Updated++
		} else {
			work.unreadable++
		}
		scan.report(scan.progress)
	}
	return true, nil
}

func (scan *managedSizeScan) permitQueuedMetadata(ctx context.Context) error {
	if err := taskcontrol.Wait(ctx); err != nil {
		return err
	}
	if scan.work.tickets != 0 {
		scan.work.tickets--
		return nil
	}
	return scan.permitEntries(ctx, 1)
}

func (scan *managedSizeScan) prepareQueuedSizes(ctx context.Context, base string, now time.Time) error {
	m := &scan.service.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	root := m.roots[scan.work.Path]
	if !m.enabled.Load() || root == nil || root.work != scan.work || root.version != scan.work.version {
		return errManagedSizeChanged
	}
	if err := m.queue.EnsureManagedSizeQueue(ctx, scan.work.Path, scan.root.cacheID, now); err != nil {
		return verificationStoreError("Could not open the folder check queue.", err)
	}
	return scan.publishQueuedSizes(ctx, base)
}

func (scan *managedSizeScan) commitQueuedFolder(ctx context.Context, base string, update foldersizecache.CheckBatch, save func(ManagedSizeSettings) error) error {
	m := &scan.service.managedSizes
	rootPath := scan.work.Path
	m.mu.Lock()
	defer m.mu.Unlock()
	root := m.roots[rootPath]
	if !m.enabled.Load() || root == nil || root.work != scan.work || root.version != scan.work.version {
		return errManagedSizeChanged
	}
	if err := m.queue.SaveManagedSizeBatch(ctx, rootPath, update); err != nil {
		return verificationStoreError("Could not save the folder check.", err)
	}
	if update.Checkpoint != nil {
		if root.issuesDirty {
			if _, err := m.saveIssuesLocked(rootPath, root, root.issues, save); err != nil {
				return verificationStoreError("Could not save the folder check diagnostics.", err)
			}
		}
		if scan.work.publishCount > 0 && time.Since(scan.work.lastPublish) >= scan.service.folderSizeCache.Policy.RefreshBatchDuration {
			return scan.publishQueuedSizes(ctx, base)
		}
		return nil
	}
	report := root.issues.Clone()
	if update.Entry != nil {
		report.Entries = slices.DeleteFunc(report.Entries, func(issue foldersizecache.ScanIssue) bool {
			if issue.Folder != "" {
				return issue.Folder == update.Folder
			}
			return issue.Path == update.Folder || path.Dir(issue.Path) == update.Folder
		})
		delete(report.OverflowFolders, update.Folder)
		if err := pruneRemovedSizeDiagnostics(ctx, m.queue, rootPath, update.Folder, &report); err != nil {
			return verificationStoreError("Could not check folders with saved diagnostics.", err)
		}
	}
	for _, issue := range scan.issues.Entries {
		issue.Folder = update.Folder
		if index := slices.IndexFunc(report.Entries, func(saved foldersizecache.ScanIssue) bool { return saved.Path == issue.Path }); index >= 0 {
			report.Entries[index] = issue
		} else {
			report.Add(issue)
		}
	}
	if scan.issues.More {
		report.AddOverflow(update.Folder)
	}
	if update.RecheckParent {
		report.Entries = slices.DeleteFunc(report.Entries, func(issue foldersizecache.ScanIssue) bool {
			return virtualWithin(update.Folder, issue.Path)
		})
		for folder := range report.OverflowFolders {
			if virtualWithin(update.Folder, folder) {
				delete(report.OverflowFolders, folder)
			}
		}
	}
	if report.LegacyOverflowSince < 0 {
		report.LegacyOverflowSince = update.Discovered.UnixNano()
	}
	report.More = report.LegacyOverflowSince != 0 || len(report.OverflowFolders) != 0
	if _, err := m.saveIssuesLocked(rootPath, root, report, save); err != nil {
		return verificationStoreError("Could not save the folder check diagnostics.", err)
	}
	if update.Entry != nil {
		scan.work.publishCount++
	}
	if scan.work.publishCount > 0 && (update.Changed != "" || scan.work.publishCount >= managedSizeWriteBatch ||
		time.Since(scan.work.lastPublish) >= scan.service.folderSizeCache.Policy.RefreshBatchDuration) {
		return scan.publishQueuedSizes(ctx, base)
	}
	return nil
}

// A successful parent check can remove a queued subtree before that subtree
// gets another turn. Use the committed child list to remove its warnings too.
func pruneRemovedSizeDiagnostics(ctx context.Context, queue ManagedSizeQueueStore, scope, folder string, report *foldersizecache.ScanIssues) error {
	child := func(owner string) string {
		relative, under := strings.CutPrefix(owner, folder+"/")
		if under {
			name, _, _ := strings.Cut(relative, "/")
			return VirtualJoin(folder, name)
		}
		return ""
	}
	issueChild := func(issue foldersizecache.ScanIssue) string {
		if issue.Folder != "" {
			return child(issue.Folder)
		}
		return child(path.Dir(issue.Path))
	}
	candidates := make(map[string]bool)
	for _, issue := range report.Entries {
		if name := issueChild(issue); name != "" {
			candidates[name] = true
		}
	}
	for owner := range report.OverflowFolders {
		if name := child(owner); name != "" {
			candidates[name] = true
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	children := make([]string, 0, len(candidates))
	for name := range candidates {
		children = append(children, name)
	}
	missing, err := queue.ManagedSizeMissingFolders(ctx, scope, children)
	if err != nil || len(missing) == 0 {
		return err
	}
	report.Entries = slices.DeleteFunc(report.Entries, func(issue foldersizecache.ScanIssue) bool {
		return missing[issueChild(issue)]
	})
	for owner := range report.OverflowFolders {
		if missing[child(owner)] {
			delete(report.OverflowFolders, owner)
		}
	}
	return nil
}

// The queue commits directory contributions before publishing absolute cache
// replacements. A restart between these steps replays only the pending writes.
func (scan *managedSizeScan) publishQueuedSizes(ctx context.Context, base string) (err error) {
	s, scope := scan.service, scan.work.Path
	m := &s.managedSizes
	root := m.roots[scope]
	deferred := false
	defer func() {
		if root == nil {
			return
		}
		root.replayAt = time.Time{}
		if err != nil || deferred || root.restoreMemory || len(root.pendingRollups) != 0 {
			root.replayAt = time.Now().Add(time.Second)
		}
	}()
	after := ""
	for {
		totals, err := m.queue.ManagedSizeTotalsToPublish(ctx, scope, after, managedSizeWriteBatch)
		if err != nil {
			return verificationStoreError("Could not read completed folder totals.", err)
		}
		if len(totals) == 0 {
			scan.work.lastPublish = time.Now()
			scan.work.publishCount = 0
			return nil
		}
		after = totals[len(totals)-1].Path
		updates := make([]foldersizecache.Update, 0, len(totals))
		absolute := make([]string, len(totals))
		for index, total := range totals {
			if update, ok := managedQueueCacheUpdate(base, scope, total, total.Generation != m.generation); ok {
				absolute[index] = update.Path
				updates = append(updates, update)
			}
		}
		publication, err := s.persistManagedSizeUpdatesWithDeferred(ctx, updates, false)
		if err != nil {
			return verificationStoreError("Could not publish completed folder totals.", err)
		}
		paths := make([]string, 0, len(totals)-len(publication.waiting))
		published := make([]string, 0, len(publication.published))
		for index, total := range totals {
			if publication.waiting[absolute[index]] {
				deferred = true
				continue
			}
			paths = append(paths, total.Path)
			if publication.published[absolute[index]] {
				published = append(published, total.Path)
			}
			if root != nil {
				delete(root.cachedRollups, absolute[index])
				delete(root.pendingRollups, absolute[index])
			}
		}
		if len(published) != 0 {
			m.publishSizeUpdate(ManagedSizeUpdate{Scope: scope, Paths: published})
		}
		if len(paths) == 0 {
			continue
		}
		if err := m.queue.AckManagedSizeTotals(ctx, scope, paths); err != nil {
			return verificationStoreError("Could not acknowledge completed folder totals.", err)
		}
	}
}

func managedQueueCacheUpdate(base, scope string, total foldersizecache.CheckedTotal, restored bool) (foldersizecache.Update, bool) {
	if !virtualWithin(scope, total.Path) {
		return foldersizecache.Update{}, false
	}
	relative := strings.TrimPrefix(strings.TrimPrefix(total.Path, scope), "/")
	absolute := filepath.Join(base, relative)
	if !isSameOrDescendant(base, absolute) {
		return foldersizecache.Update{}, false
	}
	total.Entry.CalculatedAt, total.Entry.Restored = total.Revision, restored
	return foldersizecache.Update{Path: absolute, Entry: total.Entry, NotAfter: total.Revision}, true
}
