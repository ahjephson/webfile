package filesystem

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"webfile/internal/clienterror"
	"webfile/internal/foldersizecache"
	"webfile/internal/taskcontrol"
)

const managedVerificationBatch = 512

// The cursor and accumulated totals describe just the open branch of the
// depth-first walk. Completed siblings contribute to their parent's subtotal
// and need no individual traversal records.
type managedVerification struct {
	Generation string
	RootKey    string
	Base       string
	Started    time.Time
	Stack      []verificationDirectory
	Pending    []foldersizecache.VerificationTotal
	Issues     foldersizecache.ScanIssues
	Updated    int64
	Failed     int64
	replace    bool
	restoring  bool
}

type verificationDirectory struct {
	Relative []byte
	Cursor   int64
	Identity verificationIdentity
	Total    foldersizecache.Entry
	Previous foldersizecache.Entry
	Rollup   int64
	Baseline bool
}

type verificationIdentity struct {
	Device, Inode uint64
	ChangeTime    int64
}

type verificationBatch struct {
	scan       *managedSizeScan
	state      *managedVerification
	base       string
	deadline   time.Time
	duration   time.Duration
	remaining  int
	tickets    int
	grantSize  int
	readBuffer [8192]byte
	totals     map[string]foldersizecache.VerificationTotal
	folder     string
	children   []string
	entry      *foldersizecache.Entry
	retry      bool
	reset      bool
}

func (scan *managedSizeScan) verifyBatch(ctx context.Context, base string) (bool, error) {
	if err := scan.setCurrent(scan.work.Path); err != nil {
		return false, err
	}
	if err := scan.waitForForeground(ctx); err != nil {
		return false, err
	}
	state, err := scan.openVerification(ctx, base)
	if err != nil {
		return false, err
	}
	if len(state.Pending) != 0 {
		if err := scan.commitVerification(ctx, state, false); err != nil {
			return false, err
		}
		state.Pending = nil
	}
	scan.started, scan.issues = state.Started, state.Issues
	scan.progress = ManagedSizeProgress{Updated: state.Updated, Failed: state.Failed}
	policy := scan.service.folderSizeCache.Policy
	batch := verificationBatch{scan: scan, state: state, base: base, deadline: time.Now().Add(policy.RefreshBatchDuration), duration: policy.RefreshBatchDuration,
		remaining: managedVerificationBatch, grantSize: scan.grantSize(),
		totals: make(map[string]foldersizecache.VerificationTotal)}
	for len(state.Stack) != 0 && batch.hasTime() && len(batch.totals) < managedSizeWriteBatch {
		if err := batch.walkDirectory(ctx); err != nil {
			// The durable checkpoint still contains the preceding batch.
			scan.work.verification = nil
			return false, err
		}
	}
	state.Issues, state.Updated, state.Failed = scan.issues, scan.progress.Updated, scan.progress.Failed
	for _, total := range batch.totals {
		state.Pending = append(state.Pending, total)
	}
	if err := scan.commitVerification(ctx, state, true); err != nil {
		scan.work.verification = nil
		return false, err
	}
	state.Pending = nil
	scan.report(scan.progress)
	return len(state.Stack) != 0, nil
}

func (scan *managedSizeScan) openVerification(ctx context.Context, base string) (*managedVerification, error) {
	if scan.work.verification != nil {
		return scan.work.verification, nil
	}
	m := &scan.service.managedSizes
	state := &managedVerification{}
	if m.store != nil {
		data, err := m.store.LoadFolderSizeVerification(ctx, scan.work.Path)
		if err != nil {
			return nil, verificationStoreError("Could not load verification progress.", err)
		}
		if len(data) != 0 {
			if err := json.Unmarshal(data, state); err != nil {
				return nil, verificationStoreError("Could not read verification progress.", err)
			}
		}
	}
	matchingTree := !state.Started.IsZero() && state.Base == base && state.RootKey == scan.root.cacheID && len(scan.work.changes) == 0
	sameWorker := state.Generation == m.generation
	if matchingTree && m.store != nil && !scan.service.folderSizeCache.Persistent() {
		totals, err := m.store.LoadFolderSizeVerificationTotals(ctx, scan.work.Path, scan.service.folderSizeCache.Policy.MaxEntries)
		if err != nil {
			return nil, verificationStoreError("Could not restore verified totals.", err)
		}
		if !sameWorker {
			for i := range totals {
				totals[i].Entry.Restored = true
			}
		}
		if err := scan.commitVerification(ctx, &managedVerification{Base: base, Started: state.Started, Pending: totals, restoring: true}, false); err != nil {
			return nil, err
		}
	}
	// A change may affect a directory already popped from the saved stack.
	// Across worker restarts there is no watcher history for those directories.
	if !matchingTree || !sameWorker {
		state = &managedVerification{Generation: m.generation, RootKey: scan.root.cacheID, Base: base,
			Started: scan.started, Stack: []verificationDirectory{{}}, replace: true}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	root := m.roots[scan.work.Path]
	if !m.enabled.Load() || root == nil || root.work != scan.work || root.version != scan.work.version {
		return nil, errManagedSizeChanged
	}
	root.resuming, root.started = true, state.Started
	scan.work.verification = state
	return state, nil
}

func verificationStoreError(detail string, err error) error {
	return clienterror.WithDiagnostic(clienterror.New("managed verification checkpoint failed", clienterror.FolderSizeFailed),
		detail+" "+clienterror.Diagnostic(err))
}

// Keep the checkpoint and its cache writes together in the task database.
// Cache writes are absolute replacements, so replay after a crash is safe
// even when the cache and task database are separate SQLite databases.
func (scan *managedSizeScan) commitVerification(ctx context.Context, state *managedVerification, checkpoint bool) error {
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
	if checkpoint && m.store != nil {
		data, err := json.Marshal(state)
		if err != nil {
			return verificationStoreError("Could not encode verification progress.", err)
		}
		limit := 0
		if !s.folderSizeCache.Persistent() {
			limit = s.folderSizeCache.Policy.MaxEntries
		}
		if err := m.store.SaveFolderSizeVerification(ctx, scan.work.Path, data, state.replace, state.Pending, limit); err != nil {
			return verificationStoreError("Could not save verification progress.", err)
		}
		root.checkpoint = true
		state.replace = false
	}
	if len(state.Pending) == 0 {
		return nil
	}
	updates := make([]foldersizecache.Update, 0, len(state.Pending))
	for _, total := range state.Pending {
		absolute := filepath.Join(state.Base, string(total.Relative))
		if !isSameOrDescendant(state.Base, absolute) {
			continue
		}
		updates = append(updates, foldersizecache.Update{Path: absolute, Entry: total.Entry, NotAfter: state.Started, ReplaceAt: total.Previous})
	}
	publication, err := s.persistManagedSizeUpdatesWithDeferred(ctx, updates, state.restoring)
	if err != nil {
		return verificationStoreError("Could not save verified totals.", err)
	}
	s.publishManagedSizePaths(scan.work.Path, state.Base, publication.published)
	return nil
}

func (scan *managedSizeScan) finishVerification(ctx context.Context) error {
	m := &scan.service.managedSizes
	m.mu.Lock()
	defer m.mu.Unlock()
	root := m.roots[scan.work.Path]
	if !m.enabled.Load() || root == nil || root.work != scan.work || root.version != scan.work.version {
		return errManagedSizeChanged
	}
	if m.store != nil {
		if err := m.store.SaveFolderSizeVerification(ctx, scan.work.Path, nil, false, nil, 0); err != nil {
			return verificationStoreError("Could not clear completed verification progress.", err)
		}
	}
	root.resuming, root.checkpoint = false, false
	return nil
}

func (batch *verificationBatch) hasTime() bool {
	return batch.remaining > 0 && (batch.remaining == managedVerificationBatch || time.Now().Before(batch.deadline))
}

func (batch *verificationBatch) take(ctx context.Context) (bool, error) {
	if err := taskcontrol.Wait(ctx); err != nil {
		return false, err
	}
	if !batch.hasTime() || len(batch.totals) >= managedSizeWriteBatch || len(batch.scan.service.folderSizeSlots) != 0 {
		return false, nil
	}
	if batch.tickets == 0 {
		permitCtx := ctx
		cancel := func() {}
		if batch.remaining != managedVerificationBatch {
			permitCtx, cancel = context.WithDeadline(ctx, batch.deadline)
		}
		grant := min(batch.grantSize, batch.remaining)
		err := batch.scan.permitEntries(permitCtx, grant)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err := taskcontrol.Wait(ctx); err != nil {
			return false, err
		}
		if batch.remaining == managedVerificationBatch {
			batch.deadline = time.Now().Add(batch.duration)
		}
		batch.tickets = grant
	}
	batch.tickets--
	batch.remaining--
	return true, nil
}

func (batch *verificationBatch) walkDirectory(ctx context.Context) error {
	frame := &batch.state.Stack[len(batch.state.Stack)-1]
	absolute := filepath.Join(batch.base, string(frame.Relative))
	virtual := VirtualJoin(batch.scan.work.Path, string(frame.Relative))
	if batch.folder != "" {
		virtual = batch.folder
	}
	if err := batch.scan.setCurrent(virtual); err != nil {
		return err
	}
	// Charge for discovering a directory once, rather than for reopening
	// its cursor on each batch. This also makes progress at very low rates.
	if frame.Identity == (verificationIdentity{}) {
		ok, err := batch.take(ctx)
		if !ok || err != nil {
			batch.remaining = 0
			return err
		}
	}
	disk := batch.scan.service.resolver.disk
	dir, err := disk.OpenFile(absolute, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return batch.unreadable(ctx, frame, virtual, absolute, err)
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return batch.unreadable(ctx, frame, virtual, absolute, err)
	}
	identity := directoryVerificationIdentity(info)
	if frame.Identity != identity {
		batch.reset = frame.Identity != (verificationIdentity{})
		if batch.folder != "" && batch.reset {
			batch.scan.issues = foldersizecache.ScanIssues{}
			batch.scan.progress.Failed = batch.scan.work.failed
		}
		var previous foldersizecache.Entry
		if batch.folder == "" {
			var err error
			previous, _, err = batch.scan.service.managedSizeEntry(ctx, absolute, time.Now())
			if err != nil {
				return err
			}
		}
		*frame = verificationDirectory{Relative: frame.Relative, Identity: identity, Previous: previous, Rollup: previous.Size,
			Baseline: previous.Successful && !previous.Incomplete && !previous.Dirty && previous.VerificationStart != batch.state.Started.UnixNano(),
			Total:    foldersizecache.Entry{Successful: true, DirectoryModified: info.ModTime(), DirectBytesKnown: true}}
	}
	if frame.Cursor != 0 {
		if _, err := dir.Seek(frame.Cursor, 0); err != nil {
			return batch.unreadable(ctx, frame, virtual, absolute, err)
		}
	}
	for batch.hasTime() {
		n, err := unix.ReadDirent(int(dir.Fd()), batch.readBuffer[:])
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return batch.unreadable(ctx, frame, virtual, absolute, err)
		}
		if n == 0 {
			latest, err := disk.Lstat(absolute)
			if err != nil {
				return batch.unreadable(ctx, frame, virtual, absolute, err)
			}
			if directoryVerificationIdentity(latest) != frame.Identity {
				*frame = verificationDirectory{Relative: frame.Relative}
				batch.retry = true
				return nil
			}
			if batch.folder != "" {
				batch.entry = &frame.Total
				return nil
			}
			batch.complete(frame.Total)
			return nil
		}
		for data := batch.readBuffer[:n]; len(data) != 0; {
			name, offset, length, err := verificationDirent(data)
			if err != nil {
				return batch.unreadable(ctx, frame, virtual, absolute, err)
			}
			data = data[length:]
			if name == "" || name == "." || name == ".." {
				frame.Cursor = offset
				continue
			}
			ok, err := batch.take(ctx)
			if !ok || err != nil {
				batch.remaining = 0
				return err
			}
			frame.Cursor = offset
			target := filepath.Join(absolute, name)
			if batch.scan.skip(name, target) {
				continue
			}
			entry, err := disk.Lstat(target)
			if err != nil {
				batch.scan.issue(VirtualJoin(virtual, name), err)
				frame.Total.Incomplete, frame.Total.DirectBytesKnown = true, false
				continue
			}
			if entry.IsDir() {
				if batch.folder != "" {
					batch.children = append(batch.children, VirtualJoin(virtual, name))
					continue
				}
				relative := filepath.Join(string(frame.Relative), name)
				batch.state.Stack = append(batch.state.Stack, verificationDirectory{Relative: []byte(relative)})
				return nil
			}
			if entry.Mode()&fs.ModeSymlink == 0 {
				frame.Total.Size += entry.Size()
				frame.Total.DirectBytes += entry.Size()
			}
		}
	}
	return nil
}

func directoryVerificationIdentity(info fs.FileInfo) verificationIdentity {
	stat := info.Sys().(*syscall.Stat_t)
	return verificationIdentity{Device: uint64(stat.Dev), Inode: stat.Ino, ChangeTime: stat.Ctim.Sec*int64(time.Second) + stat.Ctim.Nsec}
}

// Linux getdents64 puts the continuation cookie before the record length.
// Saving the per-record cookie avoids persisting the unread part of a buffer.
func verificationDirent(data []byte) (name string, cookie int64, size int, err error) {
	const nameOffset = 19
	if len(data) <= nameOffset {
		return "", 0, 0, fmt.Errorf("short directory entry")
	}
	size = int(binary.NativeEndian.Uint16(data[16:18]))
	if size <= nameOffset || size > len(data) {
		return "", 0, 0, fmt.Errorf("invalid directory entry length")
	}
	end := bytes.IndexByte(data[nameOffset:size], 0)
	if end < 0 {
		return "", 0, 0, fmt.Errorf("unterminated directory entry")
	}
	cookie = int64(binary.NativeEndian.Uint64(data[8:16]))
	if binary.NativeEndian.Uint64(data[:8]) == 0 {
		return "", cookie, size, nil
	}
	return string(data[nameOffset : nameOffset+end]), cookie, size, nil
}

func (batch *verificationBatch) unreadable(ctx context.Context, frame *verificationDirectory, virtual, absolute string, cause error) error {
	batch.scan.issue(virtual, cause)
	if batch.folder != "" {
		batch.entry = &foldersizecache.Entry{Incomplete: true}
		return nil
	}
	entry, _, err := batch.scan.service.managedSizeEntry(ctx, absolute, time.Now())
	if err != nil {
		return err
	}
	frame.Previous = entry
	entry.Incomplete = true
	batch.complete(entry)
	return nil
}

func (batch *verificationBatch) complete(total foldersizecache.Entry) {
	last := len(batch.state.Stack) - 1
	frame := batch.state.Stack[last]
	batch.state.Stack = batch.state.Stack[:last]
	if total.Incomplete && frame.Previous.Successful && !frame.Previous.Incomplete {
		total = frame.Previous
		total.Incomplete = true
	} else if total.Successful {
		total.CalculatedAt = managedSizeCalculatedAt(time.Now(), frame.Previous)
		total.VerificationStart = batch.state.Started.UnixNano()
		batch.record(frame, total)
		batch.scan.progress.Updated++
	}
	if last == 0 {
		return
	}
	parent := &batch.state.Stack[last-1].Total
	parent.Size += total.Size
	parent.Incomplete = parent.Incomplete || total.Incomplete
	if total.Incomplete || !frame.Baseline {
		return
	}
	delta := total.Size - frame.Rollup
	if delta == 0 {
		return
	}
	// Propagate only through parents that represent the same saved scan as
	// this child. Otherwise the old contribution is unknown. Those parents
	// are replaced from the accumulated subtotals when their walk finishes.
	for index := last - 1; index >= 0; index-- {
		ancestor := &batch.state.Stack[index]
		if !ancestor.Baseline || verificationBaseline(ancestor.Previous) != verificationBaseline(frame.Previous) {
			break
		}
		// Completing an intermediate parent subsequently contributes its
		// *remaining* adjustment to its ancestors.
		size := ancestor.Rollup + delta
		if size < 0 {
			break
		}
		ancestor.Rollup = size
		entry := ancestor.Previous
		entry.Size = ancestor.Rollup
		batch.record(*ancestor, entry)
	}
}

func verificationBaseline(entry foldersizecache.Entry) int64 {
	if entry.VerificationStart != 0 {
		return entry.VerificationStart
	}
	return entry.CalculatedAt.UnixNano()
}

func (batch *verificationBatch) record(frame verificationDirectory, entry foldersizecache.Entry) {
	batch.totals[string(frame.Relative)] = foldersizecache.VerificationTotal{
		Relative: frame.Relative, Entry: entry, Previous: frame.Previous.CalculatedAt,
	}
}
