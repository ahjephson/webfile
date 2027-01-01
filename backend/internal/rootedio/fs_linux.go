// Package rootedio confines canonical absolute paths to pinned filesystem roots.
// Callers resolve intentional symlinks first; traversal never follows a symlink
// substituted after that resolution, including links to another allowed root.
package rootedio

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type FS struct {
	roots map[string]*rootAnchor
}

type rootAnchor struct {
	mu     sync.Mutex
	file   *os.File
	closed bool
}

func New(paths ...string) *FS {
	disk := &FS{roots: make(map[string]*rootAnchor)}
	for _, path := range paths {
		path = filepath.Clean(path)
		if disk.roots[path] != nil {
			continue
		}
		root := &rootAnchor{}
		disk.roots[path] = root
		if fd, err := root.open(path); err == nil {
			_ = unix.Close(fd)
		}
	}
	return disk
}

func (d *FS) Close() error {
	var result error
	for _, root := range d.roots {
		root.mu.Lock()
		root.closed = true
		if root.file != nil {
			result = errors.Join(result, root.file.Close())
			root.file = nil
		}
		root.mu.Unlock()
	}
	return result
}

func (root *rootAnchor) open(path string) (int, error) {
	root.mu.Lock()
	defer root.mu.Unlock()
	if root.closed {
		return -1, fs.ErrClosed
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if part == "" {
			continue
		}
		next, openErr := unix.Openat(fd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if openErr != nil {
			return -1, openErr
		}
		fd = next
	}
	if root.file != nil {
		matches, err := sameRoot(fd, int(root.file.Fd()))
		if err != nil {
			_ = unix.Close(fd)
			return -1, err
		}
		if !matches {
			_ = unix.Close(fd)
			return -1, &os.PathError{Op: "configured root changed", Path: path, Err: unix.ESTALE}
		}
		return fd, nil
	}
	pin, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	root.file = os.NewFile(uintptr(pin), path)
	return fd, nil
}

func sameRoot(current, pinned int) (bool, error) {
	const fields = unix.STATX_INO | unix.STATX_MNT_ID
	var currentStat, pinnedStat unix.Statx_t
	if unix.Statx(current, "", unix.AT_EMPTY_PATH, fields, &currentStat) == nil && currentStat.Mask&fields == fields &&
		unix.Statx(pinned, "", unix.AT_EMPTY_PATH, fields, &pinnedStat) == nil && pinnedStat.Mask&fields == fields {
		return currentStat.Ino == pinnedStat.Ino && currentStat.Mnt_id == pinnedStat.Mnt_id &&
			currentStat.Dev_major == pinnedStat.Dev_major && currentStat.Dev_minor == pinnedStat.Dev_minor, nil
	}
	// Older kernels and syscall filters may not expose the mount ID.
	var currentFile, pinnedFile unix.Stat_t
	if err := unix.Fstat(current, &currentFile); err != nil {
		return false, err
	}
	if err := unix.Fstat(pinned, &pinnedFile); err != nil {
		return false, err
	}
	return currentFile.Dev == pinnedFile.Dev && currentFile.Ino == pinnedFile.Ino, nil
}

func (d *FS) parent(path string) (*os.File, string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, "", fs.ErrPermission
	}
	selected := ""
	for root := range d.roots {
		if path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/") {
			if len(root) > len(selected) {
				selected = root
			}
		}
	}
	if selected == "" {
		return nil, "", fs.ErrPermission
	}
	fd, err := d.roots[selected].open(selected)
	if err != nil {
		return nil, "", err
	}
	relative, err := filepath.Rel(selected, path)
	if err != nil {
		unix.Close(fd)
		return nil, "", err
	}
	for _, part := range strings.Split(filepath.Dir(relative), "/") {
		if part == "." {
			continue
		}
		next, openErr := unix.Openat(fd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if openErr != nil {
			return nil, "", openErr
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), descriptorPath(uintptr(fd))), filepath.Base(relative), nil
}

func descriptorPath(fd uintptr) string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(fd), 10)
}

// OpenFile opens a confined path. The returned file's name identifies the
// descriptor. Keep the original path separately when a caller needs it.
func (d *FS) OpenFile(path string, flags int, mode fs.FileMode) (file *os.File, result error) {
	defer func() {
		if result != nil {
			result = &os.PathError{Op: "open", Path: path, Err: result}
		}
	}()
	parent, name, err := d.parent(path)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	fd, err := unix.Openat(int(parent.Fd()), name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, uint32(mode.Perm()))
	if err != nil {
		return nil, err
	}
	// Go can use this name to look up directory entry metadata.
	return os.NewFile(uintptr(fd), descriptorPath(uintptr(fd))), nil
}

func (d *FS) Open(path string) (*os.File, error) {
	return d.OpenFile(path, os.O_RDONLY, 0)
}

func (d *FS) OpenRoot(path string) (*os.Root, error) {
	file, err := d.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return os.OpenRoot(descriptorPath(file.Fd()))
}

func (d *FS) Lstat(path string) (fs.FileInfo, error) {
	file, err := d.OpenFile(path, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return file.Stat()
}

func (d *FS) Stat(path string) (fs.FileInfo, error) {
	info, err := d.Lstat(path)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return nil, unix.ELOOP
	}
	return info, err
}

type namedDirEntry struct {
	fs.DirEntry
	name string
}

func (entry namedDirEntry) Name() string { return entry.name }

func (d *FS) ReadDir(path string) ([]fs.DirEntry, error) {
	file, err := d.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	names, err := file.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	entries := make([]fs.DirEntry, 0, len(names))
	for _, name := range names {
		info, err := d.Lstat(filepath.Join(path, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		entries = append(entries, namedDirEntry{DirEntry: fs.FileInfoToDirEntry(info), name: name})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}

func (d *FS) Mkdir(path string, mode fs.FileMode) error {
	parent, name, err := d.parent(path)
	if err != nil {
		return err
	}
	defer parent.Close()
	return unix.Mkdirat(int(parent.Fd()), name, uint32(mode.Perm()))
}

func (d *FS) MkdirAll(path string, mode fs.FileMode) error {
	if info, err := d.Stat(path); err == nil {
		if info.IsDir() {
			return nil
		}
		return unix.ENOTDIR
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := d.MkdirAll(filepath.Dir(path), mode); err != nil {
		return err
	}
	if err := d.Mkdir(path, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := d.Stat(path)
	if err == nil && !info.IsDir() {
		return unix.ENOTDIR
	}
	return err
}

func temporaryName(pattern string) string {
	index := strings.LastIndex(pattern, "*")
	if index < 0 {
		return pattern + rand.Text()
	}
	return pattern[:index] + rand.Text() + pattern[index+1:]
}

func (d *FS) CreateTemp(dir, pattern string) (*os.File, string, error) {
	for attempts := 0; attempts < 100; attempts++ {
		name := filepath.Join(dir, temporaryName(pattern))
		file, err := d.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return file, name, nil
	}
	return nil, "", fs.ErrExist
}

func (d *FS) MkdirTemp(dir, pattern string) (string, error) {
	for attempts := 0; attempts < 100; attempts++ {
		name := filepath.Join(dir, temporaryName(pattern))
		err := d.Mkdir(name, 0700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return name, err
	}
	return "", fs.ErrExist
}

func (d *FS) Remove(path string) error {
	parent, name, err := d.parent(path)
	if err != nil {
		return err
	}
	defer parent.Close()
	err = unix.Unlinkat(int(parent.Fd()), name, 0)
	if errors.Is(err, unix.EISDIR) || errors.Is(err, unix.EPERM) {
		err = unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
	}
	return err
}

func (d *FS) RemoveAll(path string) error {
	info, err := d.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		entries, err := d.ReadDir(path)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := d.RemoveAll(filepath.Join(path, entry.Name())); err != nil {
				return err
			}
		}
	}
	return d.Remove(path)
}

func (d *FS) Chmod(path string, mode fs.FileMode) error {
	file, err := d.OpenFile(path, unix.O_PATH, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return unix.ELOOP
	}
	// chmod follows this process-owned descriptor, never a mutable user pathname.
	// Unlike fchmodat2, this also works on supported kernels older than Linux 6.5.
	return os.Chmod(descriptorPath(file.Fd()), mode)
}

func (d *FS) Lchown(path string, uid, gid int) error {
	parent, name, err := d.parent(path)
	if err != nil {
		return err
	}
	defer parent.Close()
	return unix.Fchownat(int(parent.Fd()), name, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
}

func (d *FS) Chtimes(path string, at, mt time.Time) error {
	parent, name, err := d.parent(path)
	if err != nil {
		return err
	}
	defer parent.Close()
	times := []unix.Timespec{unix.NsecToTimespec(at.UnixNano()), unix.NsecToTimespec(mt.UnixNano())}
	return unix.UtimesNanoAt(int(parent.Fd()), name, times, unix.AT_SYMLINK_NOFOLLOW)
}

func (d *FS) Readlink(path string) (string, error) {
	parent, name, err := d.parent(path)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	buffer := make([]byte, 4096)
	n, err := unix.Readlinkat(int(parent.Fd()), name, buffer)
	if n == len(buffer) {
		return "", unix.ENAMETOOLONG
	}
	return string(buffer[:max(0, n)]), err
}

func (d *FS) Symlink(target, path string) error {
	parent, name, err := d.parent(path)
	if err != nil {
		return err
	}
	defer parent.Close()
	return unix.Symlinkat(target, int(parent.Fd()), name)
}

func (d *FS) pair(source, target string, operation func(int, string, int, string) error) (result error) {
	defer func() {
		if result != nil {
			result = &os.LinkError{Op: "publish", Old: source, New: target, Err: result}
		}
	}()
	from, name, err := d.parent(source)
	if err != nil {
		return err
	}
	defer from.Close()
	to, dest, err := d.parent(target)
	if err != nil {
		return err
	}
	defer to.Close()
	return operation(int(from.Fd()), name, int(to.Fd()), dest)
}

func (d *FS) Link(source, target string) error {
	return d.pair(source, target, func(a int, b string, c int, e string) error { return unix.Linkat(a, b, c, e, 0) })
}

func (d *FS) Rename(source, target string) error {
	return d.pair(source, target, unix.Renameat)
}

func (d *FS) RenameFlags(source, target string, flags uint) error {
	return d.pair(source, target, func(a int, b string, c int, e string) error { return unix.Renameat2(a, b, c, e, flags) })
}

func (d *FS) WalkDir(root string, walk fs.WalkDirFunc) error {
	info, err := d.Lstat(root)
	var entry fs.DirEntry
	if err == nil {
		entry = namedDirEntry{DirEntry: fs.FileInfoToDirEntry(info), name: filepath.Base(root)}
	}
	var visit func(string, fs.DirEntry, error) error
	visit = func(path string, entry fs.DirEntry, failure error) error {
		if err := walk(path, entry, failure); err != nil || failure != nil || !entry.IsDir() {
			if err == fs.SkipDir && entry != nil && entry.IsDir() {
				return nil
			}
			return err
		}
		entries, err := d.ReadDir(path)
		if err != nil {
			return walk(path, entry, err)
		}
		for _, child := range entries {
			if err := visit(filepath.Join(path, child.Name()), child, nil); err != nil {
				if err == fs.SkipDir {
					break
				}
				return err
			}
		}
		return nil
	}
	err = visit(root, entry, err)
	if err == fs.SkipAll || err == fs.SkipDir {
		return nil
	}
	return err
}
