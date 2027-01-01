package filesystem

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/foldersizecache"
	"webfile/internal/taskcontrol"
)

type Details struct {
	Path       string    `json:"path"`
	Name       string    `json:"name"`
	IsDir      bool      `json:"is_dir"`
	IsSymlink  bool      `json:"is_symlink"`
	Size       int64     `json:"size"`
	Modified   time.Time `json:"modified"`
	Mode       string    `json:"mode"`
	ModeOctal  string    `json:"mode_octal"`
	UID        uint32    `json:"uid"`
	GID        uint32    `json:"gid"`
	Owner      string    `json:"owner"`
	Group      string    `json:"group"`
	LinkTarget string    `json:"link_target,omitempty"`

	Properties *FileProperties  `json:"properties,omitempty"`
	ScanReport FolderScanReport `json:"-"`
	folderSizeState
}

type folderSizeState struct {
	SizeStatus       string     `json:"size_status,omitempty"`
	SizeError        string     `json:"size_error,omitempty"`
	SizeIncomplete   bool       `json:"size_incomplete,omitempty"`
	SizeRefreshing   bool       `json:"size_refreshing,omitempty"`
	SizeStaleReason  string     `json:"size_stale_reason,omitempty"`
	SizeCalculatedAt *time.Time `json:"size_calculated_at,omitempty"`
	SizeStaleAt      *time.Time `json:"size_stale_at,omitempty"`
	SizeExpiresAt    *time.Time `json:"size_expires_at,omitempty"`
	SizeRetryAt      *time.Time `json:"size_retry_at,omitempty"`

	SizeCacheLimitReached bool `json:"-"`
	SizeManaged           bool `json:"size_managed,omitempty"`
	SizeNeedsAttention    bool `json:"size_needs_attention,omitempty"`
	sizeDiagnostic        string
}

const folderSizeLeaseTTL = 3 * time.Second
const maxFolderSizeJobs = 32

type folderSizeJob struct {
	ctx              context.Context
	cancel           context.CancelFunc
	leases           map[string]folderSizeLease
	timer            *time.Timer
	cacheDescendants bool
	managedPath      string
	checkpointCtx    context.Context
	stopCheckpoints  context.CancelFunc
	flushOnCancel    bool
	calculatedAt     time.Time
	checkpointError  error
}

type folderSizeLease struct {
	until            time.Time
	cacheDescendants bool
	report           chan FolderScanReport
}

type FolderSizeOptions struct {
	Refresh          bool
	Lease            string
	cacheDescendants bool
	managedPath      string
	report           chan FolderScanReport
}

type FolderScanReport struct {
	Skipped          int
	Examples         []string
	Issues           foldersizecache.ScanIssues
	CacheWarning     string
	CacheWriteFailed bool
	RollupRoot       string
	err              error
}

type FolderSizeDiagnostics struct {
	foldersizecache.Diagnostics
	PendingScans    int    `json:"pending_scans"`
	SQLiteDiskBytes *int64 `json:"sqlite_disk_bytes"`
}

func (s *Service) FolderSizeDiagnostics(ctx context.Context) (FolderSizeDiagnostics, error) {
	cache := s.folderSizeCache
	s.folderSizeMu.Lock()
	pending := len(s.folderSizePending)
	var snapshot foldersizecache.Diagnostics
	var err error
	if cache.Direct() {
		s.folderSizeMu.Unlock()
		snapshot, err = cache.DirectDiagnostics(ctx, time.Now())
	} else {
		snapshot = cache.Diagnostics(time.Now())
		s.folderSizeMu.Unlock()
	}
	return FolderSizeDiagnostics{Diagnostics: snapshot, PendingScans: pending, SQLiteDiskBytes: cache.SQLiteDiskBytes()}, err
}

func (s *Service) applyCachedFolderSize(entry *Entry, abs string) {
	now := time.Now()
	s.folderSizeMu.Lock()
	cached, ok := s.folderSizeCache.Get(abs, now)
	refreshing := s.folderSizePending[abs] != nil
	s.folderSizeMu.Unlock()
	if ok || refreshing {
		entry.Size, entry.folderSizeState = s.folderSizeView(cached, ok, refreshing, entry.Modified, now)
		entry.SizeError = ""
	}
	s.decorateManagedSize(entry.Path, &entry.folderSizeState)
}

func (s *Service) applyDirectFolderSizes(ctx context.Context, entries []Entry, paths []string, indexes []int) {
	if len(paths) == 0 {
		return
	}
	now := time.Now()
	totals, err := s.folderSizeCache.Lookup(ctx, paths, now)
	if err != nil && ctx.Err() == nil {
		slog.Warn("read folder-size cache", "err", err)
	}
	s.folderSizeMu.Lock()
	for i, path := range paths {
		index := i
		if indexes != nil {
			index = indexes[i]
		}
		entry := &entries[index]
		cached, found := totals[path]
		refreshing := s.folderSizePending[path] != nil
		if found || refreshing {
			cached, found = s.withFolderSizeFailure(path, cached, found, now)
			entry.Size, entry.folderSizeState = s.folderSizeView(cached, found, refreshing, entry.Modified, now)
			entry.SizeError = ""
		}
	}
	s.folderSizeMu.Unlock()
	for i := range paths {
		index := i
		if indexes != nil {
			index = indexes[i]
		}
		s.decorateManagedSize(entries[index].Path, &entries[index].folderSizeState)
	}
}

type DeferredDirectorySizes struct {
	paths   []string
	folders []Entry
}

type DirectoryFolderSize struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	folderSizeState
}

// ResolveDeferredDirectorySizes retrieves cached totals for a previously authorized listing.
func (s *Service) ResolveDeferredDirectorySizes(ctx context.Context, listing *DeferredDirectorySizes) []DirectoryFolderSize {
	s.applyDirectFolderSizes(ctx, listing.folders, listing.paths, nil)
	sizes := make([]DirectoryFolderSize, 0, len(listing.folders))
	for _, folder := range listing.folders {
		if folder.SizeStatus != "" || folder.SizeManaged {
			sizes = append(sizes, DirectoryFolderSize{Path: folder.Path, Size: folder.Size, folderSizeState: folder.folderSizeState})
		}
	}
	return sizes
}

// Only retry state is held in memory in direct mode. A newer stored total wins.
func (s *Service) withFolderSizeFailure(path string, entry foldersizecache.Entry, found bool, now time.Time) (foldersizecache.Entry, bool) {
	if failure, ok := s.folderSizeFailures.Get(path, now); ok && !failure.CalculatedAt.Before(entry.CalculatedAt) {
		if !found {
			return failure, true
		}
		entry.Dirty, entry.Error, entry.RetryAfter = true, failure.Error, failure.RetryAfter
	}
	return entry, found
}

func (s *Service) folderSizeView(cached foldersizecache.Entry, found, refreshing bool, modified, now time.Time) (int64, folderSizeState) {
	var retryAt *time.Time
	if found && !cached.RetryAfter.IsZero() {
		retryAt = &cached.RetryAfter
	}
	if found && cached.Successful {
		staleAt := cached.CalculatedAt.Add(s.folderSizeCache.Policy.FreshFor)
		expiresAt := cached.CalculatedAt.Add(s.folderSizeCache.Policy.RetainFor)
		var reason string
		switch {
		case cached.Error != "":
			reason = "refresh_failed"
		case cached.Dirty || !cached.DirectoryModified.IsZero() && !cached.DirectoryModified.Equal(modified):
			reason = "changed"
		case cached.Restored:
			reason = "restored"
		case !now.Before(staleAt):
			reason = "age"
		}
		return cached.Size, folderSizeState{SizeStatus: "ready", SizeError: cached.Error, SizeRefreshing: refreshing,
			SizeIncomplete: cached.Incomplete, SizeStaleReason: reason,
			SizeCalculatedAt: &cached.CalculatedAt, SizeStaleAt: &staleAt, SizeExpiresAt: &expiresAt,
			SizeRetryAt: retryAt, SizeCacheLimitReached: cached.CacheLimitReached}
	}
	if refreshing {
		return 0, folderSizeState{SizeStatus: "calculating", SizeRefreshing: true}
	}
	return 0, folderSizeState{SizeStatus: "error", SizeError: cached.Error, SizeRetryAt: retryAt}
}

func (s *Service) Details(ctx context.Context, virtualPath string) (Details, error) {
	if err := ctx.Err(); err != nil {
		return Details{}, err
	}
	var abs string
	var err error
	if IsConfiguredRootPath(virtualPath) {
		_, abs, err = s.resolver.ResolveExisting(virtualPath)
	} else {
		_, abs, err = s.resolver.ResolveEntry(virtualPath)
	}
	if err != nil {
		return Details{}, err
	}
	st, err := s.resolver.disk.Lstat(abs)
	if err != nil {
		return Details{}, err
	}
	d := Details{
		Path:      CleanVirtual(virtualPath),
		Name:      filepath.Base(abs),
		IsDir:     st.IsDir(),
		IsSymlink: st.Mode()&os.ModeSymlink != 0,
		Size:      st.Size(),
		Modified:  st.ModTime(),
		Mode:      st.Mode().String(),
		ModeOctal: fmt.Sprintf("%04o", unixPermissionBits(st.Mode())),
	}
	if stat, ok := st.Sys().(*syscall.Stat_t); ok {
		d.UID, d.GID = stat.Uid, stat.Gid
		d.Owner = usernameForID(stat.Uid)
		d.Group = groupnameForID(stat.Gid)
	}
	if d.IsSymlink {
		d.LinkTarget, _ = s.resolver.disk.Readlink(abs)
	}
	return d, nil
}

func (s *Service) DetailsWithFolderSize(ctx context.Context, virtualPath string, refresh bool) (Details, error) {
	return s.DetailsWithFolderSizeOptions(ctx, virtualPath, FolderSizeOptions{Refresh: refresh})
}

// CalculateFolderSizes keeps the scan leased until the task completes or is cancelled.
func (s *Service) CalculateFolderSizes(ctx context.Context, virtualPath string, lease string) (Details, error) {
	defer s.CancelFolderSizeLease(lease)
	poll := time.NewTicker(500 * time.Millisecond)
	defer poll.Stop()
	options := FolderSizeOptions{Refresh: true, Lease: lease, cacheDescendants: true, managedPath: CleanVirtual(virtualPath), report: make(chan FolderScanReport, 1)}
	for {
		details, err := s.DetailsWithFolderSizeOptions(ctx, virtualPath, options)
		if err != nil {
			return Details{}, err
		}
		if !details.IsDir || details.IsSymlink {
			return Details{}, syscall.ENOTDIR
		}
		if !details.SizeRefreshing {
			select {
			case details.ScanReport = <-options.report:
				details.ScanReport.Issues.Entries = slices.Clone(details.ScanReport.Issues.Entries)
				for index, issue := range details.ScanReport.Issues.Entries {
					details.ScanReport.Issues.Entries[index].Path = VirtualJoin(details.Path, issue.Path)
					details.ScanReport.Issues.Entries[index].Folder = VirtualJoin(details.Path, issue.Folder)
				}
				if relative := details.ScanReport.Issues.OverflowFolders; len(relative) != 0 {
					folders := make(map[string]bool, len(relative))
					for folder := range relative {
						folders[VirtualJoin(details.Path, folder)] = true
					}
					details.ScanReport.Issues.OverflowFolders = folders
				}
			default:
			}
			if details.ScanReport.err != nil {
				return details, details.ScanReport.err
			}
			if details.SizeStatus == "ready" && details.SizeError == "" {
				return details, nil
			}
			reason := details.sizeDiagnostic
			if reason == "" {
				switch details.SizeError {
				case "folder-size service is closed", "folder-size cache is unavailable", "folder-size queue is busy; try again":
					reason = details.SizeError
				}
			}
			return details, clienterror.WithDiagnostic(clienterror.New(details.SizeError, clienterror.FolderSizeFailed), reason)
		}
		options.Refresh = false
		select {
		case <-ctx.Done():
			return Details{}, ctx.Err()
		case <-poll.C:
		}
	}
}

func (s *Service) DetailsWithFolderSizeOptions(ctx context.Context, virtualPath string, options FolderSizeOptions) (Details, error) {
	details, err := s.Details(ctx, virtualPath)
	if err != nil || !details.IsDir || details.IsSymlink {
		if err == nil {
			details.SizeStatus = "ready"
		}
		return details, err
	}
	_, abs, err := s.resolver.ResolveExisting(virtualPath)
	if err != nil {
		return Details{}, err
	}
	s.decorateManagedSize(details.Path, &details.folderSizeState)
	if details.SizeManaged && !options.cacheDescendants {
		entry, found, err := s.managedSizeEntry(ctx, abs, time.Now())
		if err != nil {
			return Details{}, err
		}
		details.Size, details.folderSizeState = s.folderSizeView(entry, found, false, details.Modified, time.Now())
		s.decorateManagedSize(details.Path, &details.folderSizeState)
		if !found {
			details.SizeStatus = ""
		}
		return details, nil
	}
	details.Size, details.folderSizeState = s.folderSize(ctx, abs, details.Modified, options)
	s.decorateManagedSize(details.Path, &details.folderSizeState)
	return details, nil
}

func (s *Service) folderSize(ctx context.Context, abs string, modified time.Time, options FolderSizeOptions) (int64, folderSizeState) {
	now := time.Now()
	s.folderSizeMu.Lock()
	if s.folderSizeClosed {
		s.folderSizeMu.Unlock()
		return 0, folderSizeState{SizeStatus: "error", SizeError: "folder-size service is closed"}
	}
	var entry foldersizecache.Entry
	var cached bool
	if s.folderSizeCache.Direct() {
		totals, err := s.folderSizeCache.Lookup(ctx, []string{abs}, now)
		if err != nil {
			s.folderSizeMu.Unlock()
			if ctx.Err() == nil {
				slog.Warn("read folder-size cache", "err", err)
			}
			return 0, folderSizeState{SizeStatus: "error", SizeError: "folder-size cache is unavailable", sizeDiagnostic: clienterror.Diagnostic(err)}
		}
		entry, cached = totals[abs]
		entry, cached = s.withFolderSizeFailure(abs, entry, cached, now)
	} else {
		entry, cached = s.folderSizeCache.Get(abs, now)
	}
	stale := !entry.Successful || entry.Dirty || entry.Restored || now.Sub(entry.CalculatedAt) >= s.folderSizeCache.Policy.FreshFor ||
		(!entry.DirectoryModified.IsZero() && !entry.DirectoryModified.Equal(modified))
	job := s.folderSizePending[abs]
	promote := job != nil && options.cacheDescendants && !job.cacheDescendants
	if promote || job == nil && (!cached || options.Refresh || stale && !now.Before(entry.RetryAfter)) {
		if !promote && len(s.folderSizePending) >= maxFolderSizeJobs {
			s.folderSizeMu.Unlock()
			if !cached || options.Refresh {
				return 0, folderSizeState{SizeStatus: "error", SizeError: "folder-size queue is busy; try again"}
			}
			return s.folderSizeView(entry, cached, false, modified, now)
		}
		parent := ctx
		if options.Lease != "" {
			parent = s.folderSizeContext
		}
		if options.cacheDescendants {
			parent = taskcontrol.SharePause(parent, ctx)
		}
		jobCtx, cancel := context.WithCancel(parent)
		leases := make(map[string]folderSizeLease)
		if promote {
			// Restart from the beginning so the manual scan can collect every subtree.
			job.cancel()
			leases = job.leases
		}
		job = &folderSizeJob{ctx: jobCtx, cancel: cancel, leases: leases, cacheDescendants: options.cacheDescendants, managedPath: options.managedPath}
		if job.cacheDescendants {
			job.checkpointCtx, job.stopCheckpoints = context.WithCancel(s.folderSizeContext)
		}
		s.folderSizePending[abs] = job
		s.folderSizeWait.Add(1)
		go s.calculateAndCacheFolderSize(abs, job)
	}
	lease := options.Lease
	if job != nil && lease != "" {
		// Keep a slot available for the queued manual task even with many Details viewers.
		if previous, found := job.leases[lease]; len(job.leases) < 63 || found || options.cacheDescendants && len(job.leases) < 64 {
			job.leases[lease] = folderSizeLease{until: now.Add(folderSizeLeaseTTL), cacheDescendants: previous.cacheDescendants || options.cacheDescendants, report: options.report}
		}
		if job.timer == nil {
			job.timer = time.AfterFunc(folderSizeLeaseTTL, func() { s.expireFolderSizeLeases(abs, job) })
		}
	}
	s.folderSizeMu.Unlock()
	return s.folderSizeView(entry, cached, job != nil, modified, now)
}

func (s *Service) calculateAndCacheFolderSize(abs string, job *folderSizeJob) {
	defer s.folderSizeWait.Done()
	stop := context.AfterFunc(s.folderSizeContext, job.cancel)
	defer stop()
	defer job.cancel()
	if job.stopCheckpoints != nil {
		defer job.stopCheckpoints()
	}
	var sizes map[string]foldersizecache.Entry
	var err error
	var started time.Time
	var report FolderScanReport
	var skipped func(string, string, error)
	if job.cacheDescendants {
		skipped = func(path, folder string, err error) {
			report.Skipped++
			relative, _ := filepath.Rel(abs, path)
			checked, _ := filepath.Rel(abs, folder)
			reason := clienterror.Diagnostic(err)
			if reason == "" {
				reason = "Could not read the item."
			}
			report.Issues.Add(foldersizecache.ScanIssue{Path: filepath.ToSlash(relative), Reason: reason, Folder: filepath.ToSlash(checked)})
			if len(report.Examples) < 5 {
				report.Examples = append(report.Examples, fmt.Sprintf("%q: %s", filepath.ToSlash(relative), reason))
			}
		}
	}
	slotHeld := false
	acquireSlot := func() error {
		select {
		case s.folderSizeSlots <- struct{}{}:
			slotHeld = true
			return nil
		case <-job.ctx.Done():
			return job.ctx.Err()
		}
	}
	releaseSlot := func() {
		if slotHeld {
			<-s.folderSizeSlots
			slotHeld = false
		}
	}
	if err = acquireSlot(); err == nil {
		started = time.Now()
		managed, managedErr := s.beginManagedManualSize(job.ctx, job.managedPath, abs, started)
		if managed != nil {
			defer managed.discard()
		}
		var checkpoint func(string, foldersizecache.Entry)
		var finishCheckpoints func()
		if job.cacheDescendants {
			checkpoint, finishCheckpoints = s.folderSizeCheckpoints(abs, job, started)
		}
		scanCtx := taskcontrol.OnPark(job.ctx, releaseSlot)
		waitForScan := func() error {
			if err := taskcontrol.Wait(scanCtx); err != nil {
				return err
			}
			if !slotHeld {
				return acquireSlot()
			}
			return nil
		}
		var observe func(string, foldersizecache.Entry)
		if managed != nil {
			observe = managed.observe
		}
		sizes, err = s.scanFolderSizes(job.ctx, abs, job.cacheDescendants, checkpoint, skipped, waitForScan, observe)
		if finishCheckpoints != nil {
			finishCheckpoints()
			if job.checkpointError != nil {
				report.CacheWarning = "Could not save some completed subfolders. " + clienterror.Diagnostic(job.checkpointError)
			}
		}
		if selected, found := sizes[abs]; managed != nil && err == nil && found && !selected.Incomplete && job.ctx.Err() == nil {
			s.folderSizeMu.Lock()
			manual := s.folderSizePending[abs] == job && job.hasManualLease(time.Now())
			s.folderSizeMu.Unlock()
			if manual {
				var updated bool
				updated, managedErr = managed.commit(selected.Size)
				if updated {
					report.RollupRoot = managed.scan.Root
					job.calculatedAt = managed.scan.Finished
				}
			}
		}
		if managedErr != nil && job.ctx.Err() == nil {
			if report.CacheWarning != "" {
				report.CacheWarning += "\n"
			}
			report.CacheWarning += "Could not update the managed folder-size queue. " + clienterror.Diagnostic(managedErr)
		}
		releaseSlot()
	}
	var persisted []foldersizecache.Update
	s.folderSizeMu.Lock()
	if job.timer != nil {
		job.timer.Stop()
	}
	defer func() {
		if s.folderSizePending[abs] == job {
			for _, lease := range job.leases {
				if lease.report != nil {
					select {
					case lease.report <- report:
					default:
					}
				}
			}
			delete(s.folderSizePending, abs)
		}
		s.folderSizeMu.Unlock()
	}()
	if s.folderSizePending[abs] != job {
		return
	}
	if job.ctx.Err() == nil && err != nil {
		report.err = err
	}
	if s.folderSizeCache.Direct() {
		if persistErr := s.finishDirectFolderSize(abs, job, sizes, started, err); persistErr != nil {
			report.CacheWriteFailed = true
			report.err = clienterror.WithDiagnostic(
				clienterror.New(persistErr.Error(), clienterror.FolderSizeFailed),
				"Could not save the calculated total. "+clienterror.Diagnostic(persistErr))
		}
		return
	}
	if job.ctx.Err() == nil && !errors.Is(err, context.Canceled) {
		finished := time.Now()
		if job.calculatedAt.IsZero() {
			job.calculatedAt = finished
		}
		cacheDescendants := false
		for _, lease := range job.leases {
			cacheDescendants = cacheDescendants || (lease.cacheDescendants && finished.Before(lease.until))
		}
		root := sizes[abs]
		root.CalculatedAt = job.calculatedAt
		root.CacheLimitReached = root.CacheLimitReached && cacheDescendants
		if err != nil {
			if !s.folderSizeCache.RecordRefreshFailure(abs, err.Error(), finished) {
				root.Error = err.Error()
				root.RetryAfter = finished.Add(min(time.Minute, s.folderSizeCache.Policy.FreshFor))
				s.folderSizeCache.Set(abs, root)
			}
		} else {
			root.Successful = true
			s.folderSizeCache.Set(abs, root)
			if s.folderSizeCache.Persistent() {
				persisted = append(persisted, foldersizecache.Update{Path: abs, Entry: root})
			}
		}
		if err == nil && cacheDescendants {
			for path, size := range sizes {
				cached, _ := s.folderSizeCache.Get(path, finished)
				if path == abs || s.folderSizePending[path] != nil || cached.CalculatedAt.After(started) {
					continue
				}
				size.CalculatedAt = job.calculatedAt
				size.Successful = true
				s.folderSizeCache.Set(path, size)
				if s.folderSizeCache.Persistent() {
					persisted = append(persisted, foldersizecache.Update{Path: path, Entry: size})
				}
			}
		}
	}
	if len(persisted) != 0 {
		// Keep the scan pending until its transaction finishes, without blocking lookups.
		s.folderSizeMu.Unlock()
		if err := s.folderSizeCache.Persist(s.folderSizeContext, persisted); err != nil && s.folderSizeContext.Err() == nil {
			slog.Warn("persist folder-size cache", "err", err)
			report.CacheWarning = "Calculated totals are available in memory but could not be saved to SQLite. " + clienterror.Diagnostic(err)
		}
		s.folderSizeMu.Lock()
	}
}

// Called with folderSizeMu held. The job stays pending while SQLite publishes the results.
func (s *Service) finishDirectFolderSize(abs string, job *folderSizeJob, sizes map[string]foldersizecache.Entry, started time.Time, scanErr error) error {
	if job.ctx.Err() != nil {
		return nil
	}
	var persistErr error
	finished := time.Now()
	if scanErr == nil {
		if job.calculatedAt.IsZero() {
			job.calculatedAt = finished
		}
		cacheDescendants := false
		for _, lease := range job.leases {
			cacheDescendants = cacheDescendants || (lease.cacheDescendants && finished.Before(lease.until))
		}
		root := sizes[abs]
		root.CalculatedAt, root.Successful = job.calculatedAt, true
		root.CacheLimitReached = root.CacheLimitReached && cacheDescendants
		var pending map[string]struct{}
		if cacheDescendants {
			pending = make(map[string]struct{}, len(s.folderSizePending))
			for path := range s.folderSizePending {
				pending[path] = struct{}{}
			}
		}
		s.folderSizeMu.Unlock()
		capacity := 1
		if cacheDescendants {
			capacity = len(sizes)
		}
		updates := make([]foldersizecache.Update, 0, capacity)
		updates = append(updates, foldersizecache.Update{Path: abs, Entry: root})
		if cacheDescendants {
			for path, size := range sizes {
				if job.ctx.Err() != nil {
					s.folderSizeMu.Lock()
					return nil
				}
				if _, active := pending[path]; active {
					continue
				}
				size.CalculatedAt, size.Successful = job.calculatedAt, true
				updates = append(updates, foldersizecache.Update{Path: path, Entry: size, NotAfter: started})
			}
		}
		err := s.folderSizeCache.Persist(job.ctx, updates)
		s.folderSizeMu.Lock()
		if s.folderSizePending[abs] != job {
			return nil
		}
		if err == nil {
			s.folderSizeFailures.Remove(abs)
			return nil
		}
		if job.ctx.Err() != nil {
			return nil
		}
		slog.Warn("persist folder-size cache", "err", err)
		persistErr = err
		scanErr = errors.New("could not save folder size in the SQLite cache")
	}
	s.folderSizeFailures.Set(abs, foldersizecache.Entry{
		Error: scanErr.Error(), CalculatedAt: finished,
		RetryAfter: finished.Add(min(time.Minute, s.folderSizeCache.Policy.FreshFor)),
	})
	return persistErr
}

func (s *Service) scanFolderSizes(ctx context.Context, abs string, cacheDescendants bool, checkpoint func(string, foldersizecache.Entry), skipped func(string, string, error), waitForScan func() error, observe func(string, foldersizecache.Entry)) (map[string]foldersizecache.Entry, error) {
	if waitForScan == nil {
		waitForScan = ctx.Err
	}
	type directory struct {
		path      string
		size      foldersizecache.Entry
		cacheable bool
	}
	// Keep the cache candidates bounded while aggregating every file into its ancestors.
	sizes := make(map[string]foldersizecache.Entry)
	limit := s.folderSizeCache.Policy.MaxEntries
	limitReached := false
	var pathsByDepth [][]string
	deepest := 0
	var stack []directory
	var root Root
	for _, configured := range s.resolver.Roots() {
		if isSameOrDescendant(configured.Path, abs) && len(configured.Path) > len(root.Path) {
			root = configured
		}
	}
	excluded := makeNameSet(root.ExcludedNames)
	finishDirectory := func() {
		depth := len(stack) - 1
		finished := stack[depth]
		stack = stack[:depth]
		if depth > 0 {
			parent := &stack[depth-1].size
			parent.Size += finished.size.Size
			parent.Incomplete = parent.Incomplete || finished.size.Incomplete
		}
		if !finished.cacheable || !cacheDescendants && depth != 0 {
			return
		}
		if observe != nil {
			observe(finished.path, finished.size)
		}
		if !cacheDescendants {
			sizes[finished.path] = finished.size
			return
		}
		// Prefer the selected folder and its nearest descendants. A deep branch
		// visited early in the walk should not crowd out later immediate children.
		if len(sizes) == limit {
			limitReached = true
			if depth >= deepest {
				return
			}
			paths := pathsByDepth[deepest]
			delete(sizes, paths[len(paths)-1])
			paths[len(paths)-1] = ""
			pathsByDepth[deepest] = paths[:len(paths)-1]
			for deepest > 0 && len(pathsByDepth[deepest]) == 0 {
				pathsByDepth[deepest] = nil
				deepest--
			}
		}
		for len(pathsByDepth) <= depth {
			pathsByDepth = append(pathsByDepth, nil)
		}
		pathsByDepth[depth] = append(pathsByDepth[depth], finished.path)
		deepest = max(deepest, depth)
		sizes[finished.path] = finished.size
		if depth > 0 && checkpoint != nil {
			checkpoint(finished.path, finished.size)
		}
	}
	err := s.resolver.disk.WalkDir(abs, func(path string, entry fs.DirEntry, err error) error {
		if err := waitForScan(); err != nil {
			return err
		}
		if path != abs && entry != nil && skipFolderSizeEntry(root, excluded, entry.Name(), path) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil {
			if path == abs {
				return err
			}
			// WalkDir reports a failed directory read immediately after entering it.
			current := &stack[len(stack)-1]
			current.size.Incomplete = true
			current.cacheable = false
			if skipped != nil {
				skipped(path, current.path, err)
			}
			return nil
		}
		parent := filepath.Dir(path)
		for len(stack) > 0 && stack[len(stack)-1].path != parent {
			finishDirectory()
		}
		if entry.IsDir() {
			opened := directory{path: path, size: foldersizecache.Entry{DirectBytesKnown: true}}
			if cacheDescendants || path == abs {
				if info, err := entry.Info(); err == nil {
					opened.size.DirectoryModified = info.ModTime()
					opened.cacheable = true
				} else if skipped != nil {
					opened.size.Incomplete, opened.size.DirectBytesKnown = true, false
					skipped(path, path, err)
				}
			}
			stack = append(stack, opened)
			return nil
		}
		if path == abs {
			return errors.New("folder-size path is not a directory")
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		total := &stack[len(stack)-1].size
		info, err := entry.Info()
		if err != nil {
			total.Incomplete = true
			total.DirectBytesKnown = false
			if skipped != nil {
				skipped(path, parent, err)
			}
			return nil
		}
		total.Size += info.Size()
		total.DirectBytes += info.Size()
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		for len(stack) > 0 {
			finishDirectory()
		}
		if limitReached {
			root := sizes[abs]
			root.CacheLimitReached = true
			sizes[abs] = root
		}
	}
	return sizes, err
}

func skipFolderSizeEntry(root Root, excluded map[string]struct{}, name, absolute string) bool {
	_, hidden := excluded[name]
	return hidden || strings.HasPrefix(name, ".webfile-") || len(root.ExcludedPaths) != 0 && isExcludedPath(root, absolute)
}

func (s *Service) expireFolderSizeLeases(abs string, job *folderSizeJob) {
	s.folderSizeMu.Lock()
	defer s.folderSizeMu.Unlock()
	if s.folderSizePending[abs] != job {
		return
	}
	for key, lease := range job.leases {
		if !time.Now().Before(lease.until) {
			delete(job.leases, key)
		}
	}
	if len(job.leases) == 0 {
		job.cancel()
		return
	}
	job.timer.Reset(folderSizeLeaseTTL)
}

func (s *Service) CancelFolderSizeLease(lease string) {
	if lease == "" {
		return
	}
	s.folderSizeMu.Lock()
	defer s.folderSizeMu.Unlock()
	for _, job := range s.folderSizePending {
		if removed, exists := job.leases[lease]; exists {
			delete(job.leases, lease)
			if len(job.leases) == 0 {
				job.flushOnCancel = removed.cacheDescendants
				job.cancel()
			}
		}
	}
}

// Invalidate cached ancestors after known mutations. External changes are also
// detected through directory metadata and the freshness limit.
func (s *Service) InvalidateFolderSizes(paths ...string) {
	s.noteManagedSizeChanges(paths)
	s.invalidateFolderSizeEntries(paths)
}

func (s *Service) invalidateFolderSizeEntries(paths []string) {
	var changed []string
	for _, path := range paths {
		var absolute string
		var err error
		if IsConfiguredRootPath(path) {
			_, absolute, err = s.resolver.ResolveExisting(path)
		} else {
			_, absolute, err = s.resolver.ResolveEntry(path)
		}
		if err == nil {
			changed = append(changed, absolute)
		}
	}
	s.folderSizeMu.Lock()
	direct := s.folderSizeCache.Direct()
	var invalidated []string
	for _, path := range changed {
		for {
			if direct {
				invalidated = append(invalidated, path)
				s.folderSizeFailures.Remove(path)
			} else {
				s.folderSizeCache.Invalidate(path)
			}
			parent := filepath.Dir(path)
			if parent == path {
				break
			}
			path = parent
		}
	}
	for cached, job := range s.folderSizePending {
		for _, path := range changed {
			if isSameOrDescendant(cached, path) || (direct || job.cacheDescendants) && isSameOrDescendant(path, cached) {
				if job.stopCheckpoints != nil {
					job.stopCheckpoints()
				}
				job.cancel()
				break
			}
		}
	}
	now := time.Now()
	s.folderSizeMu.Unlock()
	if direct && len(invalidated) > 0 {
		if err := s.folderSizeCache.InvalidateDirect(s.folderSizeContext, invalidated, now); err != nil && s.folderSizeContext.Err() == nil {
			slog.Warn("invalidate folder-size cache", "err", err)
		}
	}
}

func (s *Service) Chmod(ctx context.Context, virtualPath, modeText string) error {
	if IsConfiguredRootPath(virtualPath) {
		return errors.New("configured root permissions cannot be changed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, abs, err := s.resolver.ResolveEntry(virtualPath)
	if err != nil {
		return err
	}
	st, err := s.resolver.disk.Lstat(abs)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return errors.New("symbolic-link permissions are not editable")
	}
	modeText = strings.TrimPrefix(strings.TrimSpace(modeText), "0o")
	modeText = strings.TrimPrefix(modeText, "0")
	if modeText == "" {
		modeText = "0"
	}
	value, err := strconv.ParseUint(modeText, 8, 12)
	if err != nil || value > 0o7777 {
		return fmt.Errorf("invalid mode %q", modeText)
	}
	mode := fs.FileMode(value & 0o777)
	if value&0o4000 != 0 {
		mode |= fs.ModeSetuid
	}
	if value&0o2000 != 0 {
		mode |= fs.ModeSetgid
	}
	if value&0o1000 != 0 {
		mode |= fs.ModeSticky
	}
	if err := s.resolver.disk.Chmod(abs, mode); err != nil {
		return err
	}
	if st.Mode().IsRegular() {
		s.QueueThumbnailChange(virtualPath, false)
	}
	return nil
}

func unixPermissionBits(mode fs.FileMode) uint32 {
	bits := uint32(mode.Perm())
	if mode&fs.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if mode&fs.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if mode&fs.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

func (s *Service) Chown(ctx context.Context, virtualPath, username, groupname string) error {
	if IsConfiguredRootPath(virtualPath) {
		return errors.New("configured root ownership cannot be changed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, abs, err := s.resolver.ResolveEntry(virtualPath)
	if err != nil {
		return err
	}
	uid, gid := -1, -1
	if strings.TrimSpace(username) != "" {
		u, err := user.Lookup(strings.TrimSpace(username))
		if err != nil {
			return err
		}
		parsed, err := strconv.Atoi(u.Uid)
		if err != nil {
			return err
		}
		uid = parsed
	}
	if strings.TrimSpace(groupname) != "" {
		g, err := user.LookupGroup(strings.TrimSpace(groupname))
		if err != nil {
			return err
		}
		parsed, err := strconv.Atoi(g.Gid)
		if err != nil {
			return err
		}
		gid = parsed
	}
	if err := s.resolver.disk.Lchown(abs, uid, gid); err != nil {
		return err
	}
	s.QueueThumbnailChange(virtualPath, false)
	return nil
}

func usernameForID(uid uint32) string {
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return strconv.FormatUint(uint64(uid), 10)
	}
	return u.Username
}

func groupnameForID(gid uint32) string {
	g, err := user.LookupGroupId(strconv.FormatUint(uint64(gid), 10))
	if err != nil {
		return strconv.FormatUint(uint64(gid), 10)
	}
	return g.Name
}
