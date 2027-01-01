package filesystem

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/foldersizecache"
)

const managedSizeDebounce = 10 * time.Second
const managedSizeStartupDelay = 30 * time.Second
const maxManagedChanges = 1024

var errManagedSizeChanged = errors.New("managed folder changed during refresh")

type managedFolderSizes struct {
	mu         sync.Mutex
	enabled    atomic.Bool
	suspended  atomic.Bool
	roots      map[string]*managedSizeRoot
	permit     func(context.Context, int) error
	store      ManagedSizeVerificationStore
	queue      ManagedSizeQueueStore
	generation string
	manualID   uint64
	listing    atomic.Pointer[map[string]managedListingRoot]

	updatesMu   sync.Mutex
	subscribers map[chan ManagedSizeUpdate]struct{}
}

type managedListingRoot struct {
	issueDirs map[string]struct{}
	failed    bool
}

type managedSizeRoot struct {
	due      time.Time
	verifyAt time.Time
	changes  map[string]struct{}
	version  uint64
	work     *ManagedSizeWork
	current  string
	jobID    string
	failure  string
	failures int
	complete bool
	started  time.Time

	issues        foldersizecache.ScanIssues
	issueDirs     map[string]struct{}
	issuesDirty   bool
	resuming      bool
	checkpoint    bool
	queueLoaded   bool
	queueUrgent   bool
	replayAt      time.Time
	restoreMemory bool
	manualScans   map[*managedManualSize]struct{}

	cachedRollups  map[string]cachedSizeRollup
	pendingRollups map[string]foldersizecache.Update
}

type ManagedSizeSettings struct {
	Enabled bool                                  `json:"enabled"`
	Roots   []string                              `json:"roots"`
	Issues  map[string]foldersizecache.ScanIssues `json:"issues,omitempty"`
}

type ManagedSizeStatus struct {
	Path         string                      `json:"path"`
	Root         string                      `json:"root,omitempty"`
	Status       string                      `json:"status"`
	Size         *int64                      `json:"size,omitempty"`
	CalculatedAt *time.Time                  `json:"calculated_at,omitempty"`
	Diagnostic   string                      `json:"diagnostic,omitempty"`
	JobID        string                      `json:"job_id,omitempty"`
	Issues       []foldersizecache.ScanIssue `json:"issues,omitempty"`
	MoreIssues   bool                        `json:"more_issues,omitempty"`
}

type ManagedSizeWork struct {
	Path         string
	version      uint64
	changes      []string
	full         bool
	verification *managedVerification
	queueReady   bool
	nextDue      time.Time
	checked      int64
	failed       int64
	unreadable   int64
	tickets      int
	lastPublish  time.Time
	publishCount int
}

type ManagedSizeQueueStore interface {
	EnsureManagedSizeQueue(context.Context, string, string, time.Time) error
	MarkManagedSizeChange(context.Context, string, string, time.Time) error
	AddManagedSizeFolders(context.Context, string, foldersizecache.AddedFolders, time.Time, string) (bool, error)
	NextManagedSizeFolder(context.Context, string, time.Time) (foldersizecache.CheckFolder, error)
	NextManagedSizeFolders(context.Context, string, time.Time, int) ([]foldersizecache.CheckFolder, error)
	NextManagedSizeDue(context.Context, string) (time.Time, error)
	ManagedSizeFolderSchedule(context.Context, string, string, int) ([]foldersizecache.ScheduledCheck, error)
	SaveManagedSizeBatch(context.Context, string, foldersizecache.CheckBatch) error
	ManagedSizeDiagnosticsCheckedSince(context.Context, string, int64) (bool, error)
	ManagedSizeMissingFolders(context.Context, string, []string) (map[string]bool, error)
	ManagedSizeTotalsToPublish(context.Context, string, string, int) ([]foldersizecache.CheckedTotal, error)
	ManagedSizeTotalsToRestore(context.Context, string, int) ([]foldersizecache.CheckedTotal, error)
	AckManagedSizeTotals(context.Context, string, []string) error
	StageManagedSizeScan(context.Context, string, []foldersizecache.CheckedTotal) error
	ApplyManagedSizeScan(context.Context, foldersizecache.ManualSizeScan) error
	DiscardManagedSizeScan(context.Context, string) error
}

type ManagedSizeVerificationStore interface {
	LoadFolderSizeVerification(context.Context, string) ([]byte, error)
	LoadFolderSizeVerificationTotals(context.Context, string, int) ([]foldersizecache.VerificationTotal, error)
	SaveFolderSizeVerification(context.Context, string, []byte, bool, []foldersizecache.VerificationTotal, int) error
	InvalidateFolderSizeVerification(context.Context, string) error
}

func (s *Service) SetManagedSizeVerificationStore(store ManagedSizeVerificationStore) {
	s.managedSizes.store = store
}

func (s *Service) SetManagedSizeQueueStore(store ManagedSizeQueueStore) {
	s.managedSizes.queue = store
}

func virtualWithin(parent, child string) bool {
	return parent == child || strings.HasPrefix(child, parent+"/")
}

func (m *managedFolderSizes) scopeLocked(p string) (string, *managedSizeRoot) {
	for p != "/" && p != "." {
		if root := m.roots[p]; root != nil {
			return p, root
		}
		p = path.Dir(p)
	}
	return "", nil
}

// Listings need only the tracked scope and its warnings. Publish an immutable
// view so reads don't wait for checkpoint or cache transactions.
func (m *managedFolderSizes) publishListingLocked() {
	listing := make(map[string]managedListingRoot, len(m.roots))
	for scope, root := range m.roots {
		listing[scope] = managedListingRoot{issueDirs: root.issueDirs, failed: root.failure != ""}
	}
	m.listing.Store(&listing)
}

func (m *managedFolderSizes) settingsLocked() ManagedSizeSettings {
	settings := ManagedSizeSettings{Enabled: m.enabled.Load(), Roots: make([]string, 0, len(m.roots)),
		Issues: make(map[string]foldersizecache.ScanIssues)}
	for p, root := range m.roots {
		settings.Roots = append(settings.Roots, p)
		if len(root.issues.Entries) > 0 || root.issues.More {
			settings.Issues[p] = root.issues
		}
	}
	slices.Sort(settings.Roots)
	return settings
}

func (s *Service) ManagedSizeSettings() ManagedSizeSettings {
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	settings := m.settingsLocked()
	settings.Issues = nil
	return settings
}

func (s *Service) SetManagedSizeSuspended(suspended bool) {
	s.managedSizes.suspended.Store(suspended)
}

func (root *managedSizeRoot) setIssues(scope string, report foldersizecache.ScanIssues) {
	if report.More && len(report.OverflowFolders) == 0 && report.LegacyOverflowSince == 0 {
		report.LegacyOverflowSince = -1
	}
	root.issues = report
	root.issueDirs = make(map[string]struct{})
	addIssuePath := func(issuePath string) {
		for p := issuePath; virtualWithin(scope, p); p = path.Dir(p) {
			root.issueDirs[p] = struct{}{}
			if p == scope {
				break
			}
		}
	}
	for _, issue := range report.Entries {
		addIssuePath(issue.Path)
	}
	for folder := range report.OverflowFolders {
		addIssuePath(folder)
	}
	if report.More {
		root.issueDirs[scope] = struct{}{}
	}
}

func (m *managedFolderSizes) saveIssuesLocked(scope string, root *managedSizeRoot, report foldersizecache.ScanIssues, save func(ManagedSizeSettings) error) (bool, error) {
	changed := root.updateIssues(scope, report)
	if changed {
		m.publishListingLocked()
	}
	if !root.issuesDirty {
		return changed, nil
	}
	if err := save(m.settingsLocked()); err != nil {
		return changed, err
	}
	root.issuesDirty = false
	return changed, nil
}

func (root *managedSizeRoot) updateIssues(scope string, report foldersizecache.ScanIssues) bool {
	if slices.Equal(root.issues.Entries, report.Entries) && root.issues.More == report.More &&
		root.issues.LegacyOverflowSince == report.LegacyOverflowSince && maps.Equal(root.issues.OverflowFolders, report.OverflowFolders) {
		return false
	}
	root.setIssues(scope, report)
	root.issuesDirty = true
	return true
}

func (root *managedSizeRoot) scheduleChange(p string, due time.Time) {
	root.version++
	if len(root.changes) < maxManagedChanges {
		if root.changes == nil {
			root.changes = make(map[string]struct{})
		}
		root.changes[p] = struct{}{}
	} else {
		root.complete = false
	}
	root.due = due
}

func (s *Service) RestoreManagedSizes(settings ManagedSizeSettings) {
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range settings.Roots {
		root := &managedSizeRoot{due: time.Now().Add(managedSizeStartupDelay), checkpoint: true,
			replayAt: time.Now(), restoreMemory: !s.folderSizeCache.Persistent()}
		root.setIssues(p, settings.Issues[p])
		m.roots[p] = root
	}
	m.publishListingLocked()
	m.enabled.Store(settings.Enabled)
}

func (s *Service) RestoreManagedSizeJob(scope, id string) {
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	if root := m.roots[scope]; root != nil && root.jobID == "" {
		root.jobID = id
	}
}

func (s *Service) SetManagedSizesEnabled(enabled bool, save func(ManagedSizeSettings) error) error {
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	settings := m.settingsLocked()
	settings.Enabled = enabled
	if enabled && !m.enabled.Load() {
		for scope, root := range m.roots {
			if err := m.invalidateVerificationLocked(scope, root); err != nil {
				return err
			}
		}
	}
	if err := save(settings); err != nil {
		return err
	}
	if m.enabled.Swap(enabled) != enabled {
		for _, root := range m.roots {
			root.version++
			root.complete = false
			root.due = time.Now().Add(managedSizeStartupDelay)
			root.resuming, root.checkpoint = false, false
		}
	}
	return nil
}

func (s *Service) EnrollManagedSize(p string, incomplete bool, report foldersizecache.ScanIssues, save func(ManagedSizeSettings) error) error {
	return s.enrollManagedSize(p, incomplete, report, "", save)
}

func (s *Service) RecordManagedSizeCalculation(details Details, save func(ManagedSizeSettings) error) error {
	return s.enrollManagedSize(details.Path, details.SizeIncomplete, details.ScanReport.Issues, details.ScanReport.RollupRoot, save)
}

func (s *Service) enrollManagedSize(p string, incomplete bool, report foldersizecache.ScanIssues, rollupRoot string, save func(ManagedSizeSettings) error) error {
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.enabled.Load() {
		return nil
	}
	if scope, root := m.scopeLocked(p); root != nil {
		if p != scope {
			report = report.Clone()
			if report.LegacyOverflowSince == 0 {
				report.LegacyOverflowSince = root.issues.LegacyOverflowSince
			}
			for folder := range root.issues.OverflowFolders {
				if !virtualWithin(p, folder) {
					report.AddOverflow(folder)
				}
			}
			for _, issue := range root.issues.Entries {
				if !virtualWithin(p, issue.Path) {
					report.Add(issue)
				}
			}
			report.More = report.More || report.LegacyOverflowSince != 0
		}
		changed, err := m.saveIssuesLocked(scope, root, report, save)
		if p == scope && !incomplete {
			hadFailure := root.failure != ""
			root.failure, root.failures = "", 0
			if hadFailure {
				m.publishListingLocked()
			}
		}
		if changed && scope != rollupRoot && (p != scope || root.work != nil || root.checkpoint) {
			m.scheduleChangeLocked(scope, root, p, time.Now().Add(managedSizeDebounce))
		}
		return err
	}
	settings := m.settingsLocked()
	settings.Roots = slices.DeleteFunc(settings.Roots, func(existing string) bool { return virtualWithin(p, existing) })
	for scope := range settings.Issues {
		if virtualWithin(p, scope) {
			delete(settings.Issues, scope)
		}
	}
	settings.Issues[p] = report
	settings.Roots = append(settings.Roots, p)
	if err := save(settings); err != nil {
		return err
	}
	for existing := range m.roots {
		if virtualWithin(p, existing) {
			delete(m.roots, existing)
		}
	}
	due := time.Now().Add(s.folderSizeCache.Policy.FreshFor)
	root := &managedSizeRoot{complete: !incomplete, due: due, verifyAt: due}
	root.setIssues(p, report)
	m.roots[p] = root
	m.publishListingLocked()
	return nil
}

func (s *Service) StopManagedSize(p string, save func(ManagedSizeSettings) error) error {
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	settings := m.settingsLocked()
	settings.Roots = slices.DeleteFunc(settings.Roots, func(root string) bool { return root == p })
	delete(settings.Issues, p)
	if err := save(settings); err != nil {
		return err
	}
	delete(m.roots, p)
	m.publishListingLocked()
	return nil
}

func (s *Service) noteManagedSizeChanges(paths []string) {
	m := &s.managedSizes
	if !m.enabled.Load() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	due := time.Now().Add(managedSizeDebounce)
	for _, raw := range paths {
		p := CleanVirtual(raw)
		if scope, root := m.scopeLocked(p); root != nil {
			m.scheduleChangeLocked(scope, root, p, due)
			continue
		}
		for scope, root := range m.roots {
			if p == "/" || virtualWithin(p, scope) {
				m.scheduleChangeLocked(scope, root, scope, due)
				root.complete = false
			}
		}
	}
}

func (s *Service) InvalidateAddedFolders(parent string, names []string, previous, modified time.Time) {
	added := foldersizecache.AddedFolders{Parent: CleanVirtual(parent), PreviousModified: previous, Modified: modified}
	for _, name := range names {
		added.Paths = append(added.Paths, VirtualJoin(added.Parent, name))
	}
	if !s.queueAddedFolders(added) {
		s.noteManagedSizeChanges(added.Paths)
	}
	s.invalidateFolderSizeEntries(added.Paths)
}

func (s *Service) queueAddedFolders(added foldersizecache.AddedFolders) bool {
	m := &s.managedSizes
	if m.queue == nil || !m.enabled.Load() || len(added.Paths) == 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	scope, root := m.scopeLocked(added.Parent)
	if root == nil || !m.enabled.Load() {
		return false
	}
	_, base, err := s.BackgroundFolder(scope)
	if err != nil {
		return false
	}
	parent := filepath.Join(base, strings.TrimPrefix(strings.TrimPrefix(added.Parent, scope), "/"))
	info, err := s.resolver.disk.Lstat(parent)
	if err != nil || !info.IsDir() || !info.ModTime().Equal(added.Modified) {
		return false
	}
	allQueued := root.work == nil
	for _, folder := range added.Paths {
		_, absolute, err := s.BackgroundFolder(folder)
		if err != nil || path.Dir(folder) != added.Parent || filepath.Dir(absolute) != parent {
			return false
		}
		if childScope, _ := m.scopeLocked(folder); childScope != scope {
			return false
		}
		_, queued := root.changes[folder]
		allQueued = allQueued && queued
	}
	if allQueued {
		return true
	}
	due, previous := time.Now().Add(managedSizeDebounce), root.due
	ctx, cancel := context.WithTimeout(s.folderSizeContext, 2*time.Second)
	defer cancel()
	queued, err := m.queue.AddManagedSizeFolders(ctx, scope, added, due, m.generation)
	if err != nil {
		slog.Warn("queue added folders for size refresh", "path", scope, "err", err)
		return false
	}
	if !queued {
		return false
	}
	for _, folder := range added.Paths {
		root.scheduleChange(folder, due)
	}
	if !previous.IsZero() && previous.Before(due) {
		root.due = previous
	}
	return true
}

func (m *managedFolderSizes) scheduleChangeLocked(scope string, root *managedSizeRoot, changed string, due time.Time) {
	if m.queue != nil {
		if _, queued := root.changes[changed]; queued && root.work == nil {
			return
		}
		previous := root.due
		root.scheduleChange(changed, due)
		if !previous.IsZero() && previous.Before(due) {
			root.due = previous
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := m.queue.MarkManagedSizeChange(ctx, scope, changed, due); err != nil {
			delete(root.changes, changed)
			slog.Warn("queue managed folder-size change", "path", scope, "err", err)
		}
		return
	}
	root.scheduleChange(changed, due)
	if err := m.invalidateVerificationLocked(scope, root); err != nil {
		slog.Warn("invalidate managed folder-size checkpoint", "path", scope, "err", err)
	}
}

func (m *managedFolderSizes) invalidateVerificationLocked(scope string, root *managedSizeRoot) error {
	if root.checkpoint && m.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := m.store.InvalidateFolderSizeVerification(ctx, scope); err != nil {
			return err
		}
	}
	root.checkpoint = false
	return nil
}

func (s *Service) ScheduleManagedSizes(start func(*ManagedSizeWork)) {
	s.folderSizeMu.Lock()
	defer s.folderSizeMu.Unlock()
	if s.folderSizeClosed {
		return
	}
	s.folderSizeWait.Add(1)
	go func() {
		defer s.folderSizeWait.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.folderSizeContext.Done():
				return
			case now := <-ticker.C:
				s.replayManagedSizeCache(s.folderSizeContext, now)
				if work := s.nextManagedSize(now); work != nil {
					start(work)
				}
			}
		}
	}()
}

func (s *Service) nextManagedSize(now time.Time) *ManagedSizeWork {
	m := &s.managedSizes
	if !m.enabled.Load() || m.suspended.Load() {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var selected managedSizeCandidate
	var next *managedSizeRoot
	for p, root := range m.roots {
		if root.work != nil || now.Before(root.due) {
			continue
		}
		if m.queue != nil && !root.queueLoaded {
			ctx, cancel := context.WithTimeout(s.folderSizeContext, time.Second)
			due, err := m.queue.NextManagedSizeDue(ctx, p)
			if err == nil && !due.IsZero() {
				root.due = due
				if !now.Before(due) {
					folder, err := m.queue.NextManagedSizeFolder(ctx, p, now)
					root.queueUrgent = err == nil && folder.Changed != ""
				}
			}
			cancel()
			root.queueLoaded = err == nil
			if now.Before(root.due) {
				continue
			}
		}
		candidate := root.candidate(p)
		if next == nil || compareManagedSizeCandidates(candidate, selected) < 0 {
			selected, next = candidate, root
		}
	}
	if next == nil {
		return nil
	}
	full := !next.complete || !now.Before(next.verifyAt) || len(next.changes) == 0
	if next.resuming && next.complete && len(next.changes) != 0 {
		full = false
	}
	work := &ManagedSizeWork{Path: selected.Root, version: next.version, full: full}
	for p := range next.changes {
		work.changes = append(work.changes, p)
	}
	next.work = work
	return work
}

func (s *Service) FinishManagedSize(work *ManagedSizeWork, runErr error) {
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	root := m.roots[work.Path]
	if root == nil || root.work != work {
		return
	}
	root.work, root.current, root.started = nil, "", time.Time{}
	root.queueUrgent = false
	if root.version != work.version {
		return
	}
	now := time.Now()
	failure := root.failure
	if m.queue != nil && !work.nextDue.IsZero() {
		root.due, root.changes = work.nextDue, nil
		root.complete = runErr == nil
		if runErr == nil {
			root.failures, root.failure = 0, ""
		}
	} else if runErr == nil {
		root.complete, root.failure, root.changes = true, "", nil
		root.failures = 0
		if work.full {
			root.verifyAt = now.Add(s.folderSizeCache.Policy.FreshFor)
			root.resuming = false
		}
		root.due = root.verifyAt
		if root.resuming {
			root.due = now
		}
	} else if errors.Is(runErr, errManagedSizeChanged) {
		root.complete = false
		root.due = now.Add(managedSizeDebounce)
	} else if !errors.Is(runErr, context.Canceled) {
		root.failures++
		if root.failures >= 3 {
			root.failure = "Automatic refresh has failed repeatedly. See the job for details."
		}
		root.due = now.Add(min(15*time.Minute, s.folderSizeCache.Policy.FreshFor))
	} else {
		root.due = now.Add(s.folderSizeCache.Policy.FreshFor)
	}
	if root.failure != failure {
		m.publishListingLocked()
	}
}

func (s *Service) managedSizeEntry(ctx context.Context, absolute string, now time.Time) (foldersizecache.Entry, bool, error) {
	if s.folderSizeCache.Direct() {
		entries, err := s.folderSizeCache.Lookup(ctx, []string{absolute}, now)
		entry, found := entries[absolute]
		return entry, found, err
	}
	s.folderSizeMu.Lock()
	defer s.folderSizeMu.Unlock()
	entry, found := s.folderSizeCache.Get(absolute, now)
	return entry, found, nil
}

func managedPathDirty(root *managedSizeRoot, p string) bool {
	for changed := range root.changes {
		if virtualWithin(p, changed) || virtualWithin(changed, p) {
			return true
		}
	}
	return false
}

func (s *Service) ManagedSizeStatus(ctx context.Context, p string) (ManagedSizeStatus, error) {
	p = CleanVirtual(p)
	view := ManagedSizeStatus{Path: p, Status: "unmanaged"}
	m := &s.managedSizes
	m.mu.Lock()
	scope, root := m.scopeLocked(p)
	if root == nil {
		m.mu.Unlock()
		return view, nil
	}
	view.Root, view.JobID = scope, root.jobID
	var diagnostic string
	if p == scope {
		diagnostic = root.failure
	}
	const maxShownIssues = 20
	for _, issue := range root.issues.Entries {
		if virtualWithin(p, issue.Path) {
			if len(view.Issues) == maxShownIssues {
				view.MoreIssues = true
				break
			}
			view.Issues = append(view.Issues, issue)
		}
	}
	view.MoreIssues = view.MoreIssues || root.issues.More && p == scope
	for folder := range root.issues.OverflowFolders {
		if virtualWithin(p, folder) {
			view.MoreIssues = true
			break
		}
	}
	active, current, due, dirty := root.work != nil, root.current, root.due, managedPathDirty(root, p)
	full := m.queue == nil && root.work != nil && root.work.full
	started := root.started
	startup := m.queue == nil && root.verifyAt.IsZero()
	m.mu.Unlock()
	_, absolute, err := s.BackgroundFolder(p)
	if err != nil {
		if p != scope {
			return view, err
		}
		view.Status, view.Diagnostic = "attention", clienterror.Diagnostic(err)
		if view.Diagnostic == "" {
			view.Diagnostic = "The tracked folder is unavailable."
		}
		return view, nil
	}
	now := time.Now()
	entry, found, err := s.managedSizeEntry(ctx, absolute, now)
	if err != nil {
		return view, err
	}
	ready := found && entry.Successful
	info, statErr := s.resolver.disk.Lstat(absolute)
	if statErr != nil {
		return view, statErr
	}
	if ready {
		view.Size, view.CalculatedAt = &entry.Size, &entry.CalculatedAt
	}
	switch {
	case !m.enabled.Load():
		view.Status = "paused"
	case m.suspended.Load():
		view.Status = "suspended"
	case diagnostic != "" || len(view.Issues) != 0 || view.MoreIssues || ready && entry.Incomplete:
		view.Status, view.Diagnostic = "attention", diagnostic
		if view.Diagnostic == "" {
			switch {
			case ready && !entry.Incomplete:
				view.Diagnostic = "Showing the last complete total."
			case len(view.Issues) == 0 && !view.MoreIssues:
				view.Diagnostic = "This total is incomplete. Calculate the size again to record which entries could not be included."
			}
		}
	case current == p:
		view.Status = "refreshing"
	case current != "" && virtualWithin(p, current):
		view.Status = "waiting_for_subfolders"
	case active && full && (!ready || started.IsZero() || entry.VerificationStart != started.UnixNano()):
		view.Status = "queued"
	case startup && p == scope && !active:
		view.Status = "queued"
	case (!dirty || !started.IsZero() && !entry.CalculatedAt.Before(started)) && ready && !entry.Dirty && !entry.Restored &&
		entry.DirectoryModified.Equal(info.ModTime()) && now.Sub(entry.CalculatedAt) < s.folderSizeCache.Policy.FreshFor:
		view.Status = "up_to_date"
	case dirty || active && full || p == scope && (active || !now.Before(due) || entry.Restored):
		view.Status = "queued"
	case !ready:
		view.Status = "no_cached_total"
	default:
		view.Status = "stale"
	}
	return view, nil
}

func (s *Service) SetManagedSizeJob(work *ManagedSizeWork, id string) {
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	if root := m.roots[work.Path]; root != nil && root.work == work {
		root.jobID = id
	}
}

func (s *Service) decorateManagedSize(p string, state *folderSizeState) {
	m := &s.managedSizes
	if !m.enabled.Load() {
		return
	}
	listing := m.listing.Load()
	if listing == nil {
		return
	}
	for scope := p; scope != "/" && scope != "."; scope = path.Dir(scope) {
		if root, ok := (*listing)[scope]; ok {
			state.SizeManaged = true
			_, hasIssues := root.issueDirs[p]
			state.SizeNeedsAttention = hasIssues || p == scope && root.failed
			return
		}
	}
}
