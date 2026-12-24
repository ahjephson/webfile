package filesystem

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"webfile/internal/clienterror"
	"webfile/internal/foldersizecache"
	"webfile/internal/thumbnailcache"
)

const managedSizeBatch = thumbnailcache.MaxScanBatch
const managedSizeWriteBatch = 64
const managedSizeEntriesPerSecond = 512

type ManagedSizeProgress struct {
	Updated, Failed  int64
	Path, Diagnostic string
}

type managedSizeScan struct {
	service  *Service
	work     *ManagedSizeWork
	root     Root
	base     string
	started  time.Time
	budget   *thumbnailcache.ScanBudget
	excluded map[string]struct{}
	report   func(ManagedSizeProgress)
	progress ManagedSizeProgress
	results  map[string]foldersizecache.Entry
	updates  []foldersizecache.Update
	flushed  time.Time

	previousIssueDirs    map[string]struct{}
	previousDirectIssues map[string]struct{}
	previousTruncated    bool
	issues               foldersizecache.ScanIssues
}

func (s *Service) RefreshManagedSize(ctx context.Context, work *ManagedSizeWork, id string, report func(ManagedSizeProgress), save func(ManagedSizeSettings) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.folderSizeContext, cancel)
	defer stop()
	root, absolute, err := s.BackgroundFolder(work.Path)
	if err != nil {
		return err
	}
	scan := managedSizeScan{service: s, work: work, root: root, base: absolute, started: time.Now(),
		budget: thumbnailcache.NewScanBudget(managedSizeEntriesPerSecond), excluded: makeNameSet(root.ExcludedNames),
		report: report, results: make(map[string]foldersizecache.Entry)}
	m := &s.managedSizes
	m.mu.Lock()
	if tracked := m.roots[work.Path]; tracked != nil && tracked.work == work {
		tracked.jobID, tracked.started = id, scan.started
		scan.previousIssueDirs = tracked.issueDirs
		scan.previousDirectIssues = make(map[string]struct{})
		for _, issue := range tracked.issues.Entries {
			scan.previousDirectIssues[issue.Path] = struct{}{}
			scan.previousDirectIssues[path.Dir(issue.Path)] = struct{}{}
		}
		scan.previousTruncated = tracked.issues.More
	}
	m.mu.Unlock()
	err = scan.run(ctx)
	if err == nil {
		err = scan.saveIssues(ctx, save)
	}
	if errors.Is(err, errManagedSizeChanged) {
		return errors.Join(context.Canceled, errManagedSizeChanged)
	}
	if err != nil {
		return err
	}
	if scan.progress.Failed != 0 {
		detail := "One entry could not be read."
		if scan.progress.Failed > 1 {
			detail = fmt.Sprintf("%d entries could not be read.", scan.progress.Failed)
		}
		return clienterror.WithDiagnostic(clienterror.New("managed size refresh incomplete", clienterror.FolderSizeFailed),
			detail+" Previously calculated totals are retained where available.")
	}
	return nil
}

func (scan *managedSizeScan) run(ctx context.Context) error {
	targets := make(map[string]bool)
	if scan.work.seed && scan.work.full {
		branches, err := scan.service.folderSizeCache.SavedBranches(ctx, scan.base, scan.started, 16)
		if err != nil {
			return err
		}
		for _, absolute := range branches {
			relative, err := filepath.Rel(scan.base, absolute)
			if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, "../") {
				continue
			}
			p := VirtualJoin(scan.work.Path, filepath.ToSlash(relative))
			if _, _, err := scan.service.BackgroundFolder(p); err == nil {
				targets[p] = true
			}
		}
	}
	for _, changed := range scan.work.changes {
		// A disappeared entry contributes through its parent. Walk up to the
		// nearest surviving directory, without leaving the enrolled subtree.
		for p := changed; virtualWithin(scan.work.Path, p); p = path.Dir(p) {
			if _, _, err := scan.service.BackgroundFolder(p); err == nil {
				targets[p] = true
				for p = path.Dir(p); virtualWithin(scan.work.Path, p); p = path.Dir(p) {
					if _, present := targets[p]; !present {
						targets[p] = false
					}
				}
				break
			}
		}
	}
	if len(targets) == 0 || scan.work.full {
		targets[scan.work.Path] = true
	}
	paths := make([]string, 0, len(targets))
	for p := range targets {
		paths = append(paths, p)
	}
	slices.SortFunc(paths, func(a, b string) int {
		if depth := strings.Count(b, "/") - strings.Count(a, "/"); depth != 0 {
			return depth
		}
		return strings.Compare(a, b)
	})
	for _, p := range paths {
		_, absolute, err := scan.service.BackgroundFolder(p)
		if err != nil {
			return err
		}
		total, err := scan.directory(ctx, p, absolute, scan.work.full, targets[p])
		if err != nil {
			return err
		}
		scan.results[absolute] = total
	}
	return scan.flush(ctx)
}

func (scan *managedSizeScan) setCurrent(p string) error {
	m := &scan.service.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	root := m.roots[scan.work.Path]
	if !m.enabled.Load() || root == nil || root.work != scan.work || root.version != scan.work.version {
		return errManagedSizeChanged
	}
	root.current = p
	return nil
}

func (scan *managedSizeScan) permit(ctx context.Context, p string) error {
	if err := scan.setCurrent(p); err != nil {
		return err
	}
	if len(scan.updates) > 0 && time.Since(scan.flushed) >= time.Second {
		if err := scan.flush(ctx); err != nil {
			return err
		}
	}
	for len(scan.service.folderSizeSlots) != 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return scan.budget.Wait(ctx, managedSizeBatch)
}

func (scan *managedSizeScan) directory(ctx context.Context, p, absolute string, verify, scanOwnFiles bool) (foldersizecache.Entry, error) {
	if err := scan.permit(ctx, p); err != nil {
		return foldersizecache.Entry{}, err
	}
	dir, err := scan.service.resolver.disk.OpenFile(absolute, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return scan.unreadable(ctx, p, absolute, err)
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return scan.unreadable(ctx, p, absolute, err)
	}
	total := foldersizecache.Entry{Successful: true, CalculatedAt: scan.started, DirectoryModified: info.ModTime(), DirectBytesKnown: true}
	reuseDirect := false
	if _, hadIssues := scan.previousDirectIssues[p]; !verify && !scanOwnFiles && !hadIssues {
		previous, found, err := scan.service.managedSizeEntry(ctx, absolute, time.Now())
		if err != nil {
			return foldersizecache.Entry{}, err
		}
		if found && previous.Successful && previous.DirectBytesKnown && !previous.Incomplete && !previous.Restored && previous.DirectoryModified.Equal(info.ModTime()) {
			total.Size, total.DirectBytes = previous.DirectBytes, previous.DirectBytes
			reuseDirect = true
		}
	}
	for {
		entries, readErr := dir.ReadDir(managedSizeBatch)
		if err := scan.addEntries(ctx, p, absolute, entries, verify, reuseDirect, &total); err != nil {
			return foldersizecache.Entry{}, err
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return scan.unreadable(ctx, p, absolute, readErr)
		}
		if err := scan.permit(ctx, p); err != nil {
			return foldersizecache.Entry{}, err
		}
	}
	latest, err := scan.service.resolver.disk.Lstat(absolute)
	if err != nil {
		return scan.unreadable(ctx, p, absolute, err)
	}
	if !os.SameFile(info, latest) || !info.ModTime().Equal(latest.ModTime()) {
		return foldersizecache.Entry{}, errManagedSizeChanged
	}
	if err := scan.setCurrent(p); err != nil {
		return foldersizecache.Entry{}, err
	}
	// A targeted refresh cannot account for paths outside the saved sample.
	if !verify && p == scan.work.Path && scan.previousTruncated {
		total.Incomplete = true
	}
	if total.Incomplete {
		old, found, err := scan.service.managedSizeEntry(ctx, absolute, time.Now())
		if err != nil {
			return foldersizecache.Entry{}, err
		}
		if found && old.Successful && !old.Incomplete {
			return total, nil
		}
	}
	scan.updates = append(scan.updates, foldersizecache.Update{Path: absolute, Entry: total, NotAfter: scan.started})
	if len(scan.updates) >= managedSizeWriteBatch || time.Since(scan.flushed) >= time.Second {
		if err := scan.flush(ctx); err != nil {
			return foldersizecache.Entry{}, err
		}
	}
	scan.progress.Updated++
	scan.report(scan.progress)
	return total, nil
}

func (scan *managedSizeScan) addEntries(ctx context.Context, p, absolute string, entries []fs.DirEntry, verify, reuseDirect bool, total *foldersizecache.Entry) error {
	childPaths := make([]string, 0, len(entries))
	for _, entry := range entries {
		target := filepath.Join(absolute, entry.Name())
		if entry.IsDir() && !scan.skip(entry.Name(), target) {
			childPaths = append(childPaths, target)
		}
	}
	cache := scan.service.folderSizeCache
	now := time.Now()
	children := make(map[string]foldersizecache.Entry, len(childPaths))
	if !verify && len(childPaths) != 0 {
		if cache.Direct() {
			var err error
			children, err = cache.Lookup(ctx, childPaths, now)
			if err != nil {
				return err
			}
		} else {
			scan.service.folderSizeMu.Lock()
			for _, p := range childPaths {
				if entry, found := cache.Get(p, now); found {
					children[p] = entry
				}
			}
			scan.service.folderSizeMu.Unlock()
		}
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		target := filepath.Join(absolute, entry.Name())
		if scan.skip(entry.Name(), target) {
			continue
		}
		if reuseDirect && !entry.IsDir() {
			continue
		}
		virtual := VirtualJoin(p, entry.Name())
		if recent, found := scan.results[target]; found {
			total.Size += recent.Size
			total.Incomplete = total.Incomplete || recent.Incomplete
			continue
		}
		info, err := scan.service.resolver.disk.Lstat(target)
		if err != nil {
			scan.issue(virtual, err)
			total.Incomplete = true
			total.DirectBytesKnown = false
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		if !info.IsDir() {
			total.Size += info.Size()
			total.DirectBytes += info.Size()
			continue
		}
		child := children[target]
		_, hadIssues := scan.previousIssueDirs[virtual]
		fresh := !hadIssues && child.Successful && !child.Incomplete && !child.Dirty && !child.Restored &&
			now.Sub(child.CalculatedAt) < cache.Policy.FreshFor && child.DirectoryModified.Equal(info.ModTime())
		if verify || !fresh {
			child, err = scan.directory(ctx, virtual, target, verify, true)
			if err != nil {
				return err
			}
		}
		total.Size += child.Size
		total.Incomplete = total.Incomplete || child.Incomplete
	}
	return nil
}

func (scan *managedSizeScan) skip(name, absolute string) bool {
	return skipFolderSizeEntry(scan.root, scan.excluded, name, absolute)
}

func (scan *managedSizeScan) unreadable(ctx context.Context, p, absolute string, err error) (foldersizecache.Entry, error) {
	scan.issue(p, err)
	total, _, lookupErr := scan.service.managedSizeEntry(ctx, absolute, time.Now())
	total.Incomplete = true
	return total, lookupErr
}

func (scan *managedSizeScan) saveIssues(ctx context.Context, save func(ManagedSizeSettings) error) error {
	scan.issues.More = scan.issues.More || !scan.work.full && scan.previousTruncated
	slices.SortFunc(scan.issues.Entries, func(a, b foldersizecache.ScanIssue) int { return strings.Compare(a.Path, b.Path) })
	m := &scan.service.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	scope := scan.work.Path
	root := m.roots[scope]
	if !m.enabled.Load() || root == nil || root.work != scan.work || root.version != scan.work.version {
		return errManagedSizeChanged
	}
	if _, err := m.saveIssuesLocked(scope, root, scan.issues, save); err != nil {
		return clienterror.WithDiagnostic(clienterror.New("could not save managed size diagnostics", clienterror.FolderSizeFailed),
			"Could not save the list of unreadable entries. "+clienterror.Diagnostic(err))
	}
	return nil
}

func (scan *managedSizeScan) issue(p string, err error) {
	reason := clienterror.Diagnostic(err)
	if reason == "" {
		reason = "The filesystem entry could not be read."
	}
	issue := foldersizecache.ScanIssue{Path: p, Reason: reason}
	count, more := len(scan.issues.Entries), scan.issues.More
	scan.issues.Add(issue)
	if len(scan.issues.Entries) != count || scan.issues.More != more {
		scan.publishIssue(issue)
	}
	scan.progress.Failed++
	scan.progress.Path, scan.progress.Diagnostic = p, reason
	scan.report(scan.progress)
	scan.progress.Path, scan.progress.Diagnostic = "", ""
}

func (scan *managedSizeScan) publishIssue(issue foldersizecache.ScanIssue) {
	m := &scan.service.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	scope := scan.work.Path
	root := m.roots[scope]
	if !m.enabled.Load() || root == nil || root.work != scan.work || root.version != scan.work.version {
		return
	}
	report := root.issues
	if index := slices.IndexFunc(report.Entries, func(known foldersizecache.ScanIssue) bool {
		return known.Path == issue.Path
	}); index >= 0 {
		if report.Entries[index] == issue {
			return
		}
		report.Entries = slices.Clone(report.Entries)
		report.Entries[index] = issue
	} else {
		report.Entries = slices.Clone(report.Entries)
		report.Add(issue)
	}
	root.updateIssues(scope, report)
}

func (scan *managedSizeScan) flush(ctx context.Context) error {
	if len(scan.updates) == 0 {
		return ctx.Err()
	}
	s := scan.service
	m := &s.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	root := m.roots[scan.work.Path]
	if !m.enabled.Load() || root == nil || root.work != scan.work || root.version != scan.work.version {
		return errManagedSizeChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	cache := s.folderSizeCache
	s.folderSizeMu.Lock()
	defer s.folderSizeMu.Unlock()
	updates := scan.updates[:0]
	for _, update := range scan.updates {
		if s.folderSizePending[update.Path] != nil {
			continue
		}
		if !cache.Direct() {
			old, _ := cache.Get(update.Path, now)
			if old.CalculatedAt.After(scan.started) {
				continue
			}
		}
		updates = append(updates, update)
	}
	if err := cache.Persist(ctx, updates); err != nil {
		return err
	}
	if !cache.Direct() {
		for _, update := range updates {
			cache.Set(update.Path, update.Entry)
		}
	}
	scan.updates, scan.flushed = scan.updates[:0], now
	return nil
}
