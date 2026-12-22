package filesystem

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Details struct {
	Path             string     `json:"path"`
	Name             string     `json:"name"`
	IsDir            bool       `json:"is_dir"`
	IsSymlink        bool       `json:"is_symlink"`
	Size             int64      `json:"size"`
	Modified         time.Time  `json:"modified"`
	Mode             string     `json:"mode"`
	ModeOctal        string     `json:"mode_octal"`
	UID              uint32     `json:"uid"`
	GID              uint32     `json:"gid"`
	Owner            string     `json:"owner"`
	Group            string     `json:"group"`
	LinkTarget       string     `json:"link_target,omitempty"`
	SizeStatus       string     `json:"size_status,omitempty"`
	SizeError        string     `json:"size_error,omitempty"`
	SizeIncomplete   bool       `json:"size_incomplete,omitempty"`
	SizeRefreshing   bool       `json:"size_refreshing,omitempty"`
	SizeCalculatedAt *time.Time `json:"size_calculated_at,omitempty"`
}

const folderSizeCacheTTL = 5 * time.Minute
const folderSizeLeaseTTL = 3 * time.Second
const maxFolderSizeJobs = 32
const maxFolderSizeCacheEntries = 256

type folderSizeJob struct {
	ctx    context.Context
	cancel context.CancelFunc
	leases map[string]folderSizeLease
	timer  *time.Timer
}

type folderSizeLease struct {
	until            time.Time
	cacheDescendants bool
}

type FolderSizeOptions struct {
	Refresh          bool
	Lease            string
	cacheDescendants bool
}

type folderSizeCacheEntry struct {
	size              int64
	calculatedAt      time.Time
	directoryModified time.Time
	err               string
	incomplete        bool
	dirty             bool
}

func (s *Service) applyCachedFolderSize(entry *Entry, abs string) {
	s.folderSizeMu.Lock()
	_, ok := s.folderSizeCache[abs]
	s.folderSizeMu.Unlock()
	if !ok {
		return
	} // Browsing must never start scans of previously unscanned folders.
	entry.Size, entry.SizeStatus, _, entry.SizeRefreshing = s.folderSize(context.Background(), abs, entry.Modified, FolderSizeOptions{Lease: "listing"})
	s.folderSizeMu.Lock()
	if cached, exists := s.folderSizeCache[abs]; exists {
		entry.SizeCalculatedAt = &cached.calculatedAt
		entry.SizeIncomplete = cached.incomplete
	}
	s.folderSizeMu.Unlock()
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
		Name:      st.Name(),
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
	options := FolderSizeOptions{Refresh: true, Lease: lease, cacheDescendants: true}
	for {
		details, err := s.DetailsWithFolderSizeOptions(ctx, virtualPath, options)
		if err != nil {
			return Details{}, err
		}
		if !details.IsDir || details.IsSymlink {
			return Details{}, syscall.ENOTDIR
		}
		if !details.SizeRefreshing {
			if details.SizeStatus == "ready" {
				return details, nil
			}
			return Details{}, errors.New(details.SizeError)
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
	size, status, sizeErr, refreshing := s.folderSize(ctx, abs, details.Modified, options)
	details.Size = size
	details.SizeStatus = status
	details.SizeError = sizeErr
	details.SizeRefreshing = refreshing
	s.folderSizeMu.Lock()
	if entry, ok := s.folderSizeCache[abs]; ok && status == "ready" {
		details.SizeCalculatedAt = &entry.calculatedAt
		details.SizeIncomplete = entry.incomplete
	}
	s.folderSizeMu.Unlock()
	return details, nil
}

func (s *Service) folderSize(ctx context.Context, abs string, modified time.Time, options FolderSizeOptions) (int64, string, string, bool) {
	now := time.Now()
	s.folderSizeMu.Lock()
	if s.folderSizeClosed {
		s.folderSizeMu.Unlock()
		return 0, "error", "folder-size service is closed", false
	}
	entry, cached := s.folderSizeCache[abs]
	if cached && (entry.dirty || now.Sub(entry.calculatedAt) >= folderSizeCacheTTL || !entry.directoryModified.IsZero() && !entry.directoryModified.Equal(modified)) {
		cached = false
	}
	job := s.folderSizePending[abs]
	if job == nil && (!cached || options.Refresh) {
		if len(s.folderSizePending) >= maxFolderSizeJobs {
			s.folderSizeMu.Unlock()
			return 0, "error", "folder-size queue is busy; try again", false
		}
		parent := ctx
		if options.Lease != "" {
			parent = s.folderSizeContext
		}
		jobCtx, cancel := context.WithCancel(parent)
		job = &folderSizeJob{ctx: jobCtx, cancel: cancel, leases: make(map[string]folderSizeLease)}
		s.folderSizePending[abs] = job
		s.folderSizeWait.Add(1)
		go s.calculateAndCacheFolderSize(abs, job)
	}
	lease := options.Lease
	if job != nil && lease != "" {
		// Keep a slot available for the queued manual task even with many Details viewers.
		if previous, found := job.leases[lease]; len(job.leases) < 63 || found || options.cacheDescendants && len(job.leases) < 64 {
			job.leases[lease] = folderSizeLease{until: now.Add(folderSizeLeaseTTL), cacheDescendants: previous.cacheDescendants || options.cacheDescendants}
		}
		if job.timer == nil {
			job.timer = time.AfterFunc(folderSizeLeaseTTL, func() { s.expireFolderSizeLeases(abs, job) })
		}
	}
	pending := job != nil
	s.folderSizeMu.Unlock()

	if cached {
		if entry.err != "" {
			return entry.size, "error", entry.err, pending
		}
		return entry.size, "ready", "", pending
	}
	if pending {
		return 0, "calculating", "", true
	}
	return 0, "error", "could not calculate folder size", false
}

func (s *Service) calculateAndCacheFolderSize(abs string, job *folderSizeJob) {
	defer s.folderSizeWait.Done()
	stop := context.AfterFunc(s.folderSizeContext, job.cancel)
	defer stop()
	defer job.cancel()
	var sizes map[string]folderSizeCacheEntry
	var err error
	var started time.Time
	select {
	case s.folderSizeSlots <- struct{}{}:
		started = time.Now()
		sizes, err = s.scanFolderSizes(job.ctx, abs)
		<-s.folderSizeSlots
	case <-job.ctx.Done():
		err = job.ctx.Err()
	}
	s.folderSizeMu.Lock()
	if job.timer != nil {
		job.timer.Stop()
	}
	if job.ctx.Err() == nil && !errors.Is(err, context.Canceled) {
		root := sizes[abs]
		if err != nil {
			root.err = err.Error()
		}
		root.calculatedAt = time.Now()
		s.folderSizeCache[abs] = root
		cacheDescendants := false
		for _, lease := range job.leases {
			cacheDescendants = cacheDescendants || (lease.cacheDescendants && root.calculatedAt.Before(lease.until))
		}
		if err == nil && cacheDescendants {
			for path, size := range sizes {
				if path == abs || s.folderSizePending[path] != nil || s.folderSizeCache[path].calculatedAt.After(started) {
					continue
				}
				size.calculatedAt = root.calculatedAt
				s.folderSizeCache[path] = size
			}
		}
		s.trimFolderSizeCache()
	}
	delete(s.folderSizePending, abs)
	s.folderSizeMu.Unlock()
}

func (s *Service) trimFolderSizeCache() {
	overflow := len(s.folderSizeCache) - maxFolderSizeCacheEntries
	if overflow <= 0 {
		return
	}
	paths := make([]string, 0, len(s.folderSizeCache))
	for path := range s.folderSizeCache {
		paths = append(paths, path)
	}
	sort.Slice(paths, func(i, j int) bool {
		return s.folderSizeCache[paths[i]].calculatedAt.Before(s.folderSizeCache[paths[j]].calculatedAt)
	})
	for _, path := range paths[:overflow] {
		delete(s.folderSizeCache, path)
	}
}

func (s *Service) scanFolderSizes(ctx context.Context, abs string) (map[string]folderSizeCacheEntry, error) {
	type directory struct {
		path string
		size folderSizeCacheEntry
	}
	// Keep the cache candidates bounded while aggregating every file into its ancestors.
	// Collect candidates even for Details because a manual request can join the scan.
	sizes := make(map[string]folderSizeCacheEntry)
	var stack []directory
	finishDirectory := func() {
		last := len(stack) - 1
		finished := stack[last]
		stack = stack[:last]
		if _, keep := sizes[finished.path]; keep {
			sizes[finished.path] = finished.size
		}
		if last > 0 {
			parent := &stack[last-1].size
			parent.size += finished.size.size
			parent.incomplete = parent.incomplete || finished.size.incomplete
		}
	}
	err := s.resolver.disk.WalkDir(abs, func(path string, entry fs.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err != nil {
			if path == abs {
				return err
			}
			// WalkDir reports a failed directory read immediately after entering it.
			stack[len(stack)-1].size.incomplete = true
			delete(sizes, path)
			return nil
		}
		parent := filepath.Dir(path)
		for len(stack) > 0 && stack[len(stack)-1].path != parent {
			finishDirectory()
		}
		if entry.IsDir() {
			opened := directory{path: path}
			if len(sizes) < maxFolderSizeCacheEntries {
				if info, err := entry.Info(); err == nil {
					opened.size.directoryModified = info.ModTime()
					sizes[path] = opened.size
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
			total.incomplete = true
			return nil
		}
		total.size += info.Size()
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		for len(stack) > 0 {
			finishDirectory()
		}
	}
	return sizes, err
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
		if _, exists := job.leases[lease]; exists {
			delete(job.leases, lease)
			if len(job.leases) == 0 {
				job.cancel()
			}
		}
	}
}

// Invalidate cached ancestors after known mutations. External changes are also
// detected through directory metadata and the five-minute freshness limit.
func (s *Service) InvalidateFolderSizes(paths ...string) {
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
	defer s.folderSizeMu.Unlock()
	for cached := range s.folderSizeCache {
		for _, path := range changed {
			if isSameOrDescendant(cached, path) {
				entry := s.folderSizeCache[cached]
				entry.dirty = true
				s.folderSizeCache[cached] = entry
				break
			}
		}
	}
	for cached, job := range s.folderSizePending {
		for _, path := range changed {
			if isSameOrDescendant(cached, path) {
				job.cancel()
				break
			}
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
