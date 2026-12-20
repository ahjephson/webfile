//go:build linux

package filesystem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"webfile/internal/clienterror"
	"webfile/internal/rootedio"
)

func hasMultipleLinks(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink > 1
}

func lockEditorDirectory(ctx context.Context, disk *rootedio.FS, path string) (func(), error) {
	directory, err := disk.Open(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	if err := lockEditorFile(ctx, directory); err != nil {
		_ = directory.Close()
		return nil, err
	}
	// A directory lock stays valid when an atomic save replaces the file inode,
	// and is shared by normal and elevated workers using the same directory.
	return func() { _ = directory.Close() }, nil
}

func lockEditorFile(ctx context.Context, file *os.File) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func writeLinkedFile(file *os.File, content []byte) error {
	if _, err := file.WriteAt(content, 0); err != nil {
		return err
	}
	if err := file.Truncate(int64(len(content))); err != nil {
		return err
	}
	return file.Sync()
}

// Keep the old file available until the save has been checked against the
// entry actually displaced by the atomic exchange.
func publishEditorSave(disk *rootedio.FS, staged, target, ifMatch string, replacement []byte, limit int64) (fs.FileInfo, bool, error) {
	stagedInfo, err := disk.Stat(staged)
	if err != nil {
		return nil, false, err
	}
	expected, original, err := readEditorPublicationFile(disk, target, limit)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && etag(expected) != ifMatch) {
		return nil, false, ErrConflict
	}
	if err != nil {
		return nil, false, err
	}
	if err := disk.RenameFlags(staged, target, unix.RENAME_EXCHANGE); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EISDIR) {
			return nil, false, ErrConflict
		}
		if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
			return nil, false, clienterror.New(err.Error(), clienterror.EditorExchangeUnavailable)
		}
		return nil, false, err
	}
	retain, err := verifyEditorExchange(disk, staged, target, expected, stagedInfo, original, replacement, limit)
	if err != nil {
		return nil, retain, err
	}
	// Report the version of the bytes we saved, even if another writer changes
	// the path again before the handler sends its response.
	current, data, err := readEditorPublicationFile(disk, target, limit)
	if err != nil || !sameEditorFile(current, stagedInfo) || !bytes.Equal(data, replacement) {
		return nil, false, ErrConflict
	}
	return current, false, nil
}

func verifyEditorExchange(disk *rootedio.FS, staged, target string, expected, published fs.FileInfo, original, replacement []byte, limit int64) (bool, error) {
	displaced, err := disk.Lstat(staged)
	if err == nil && sameEditorFile(displaced, expected) {
		current, data, err := readEditorPublicationFile(disk, staged, limit)
		if err == nil && sameEditorFile(current, expected) && bytes.Equal(original, data) {
			return false, nil
		}
	}
	recovery := clienterror.New("editor save conflict, displaced entry retained at "+staged, clienterror.Recovery)
	live, data, err := readEditorPublicationFile(disk, target, limit)
	if err != nil || !sameEditorFile(live, published) || !bytes.Equal(data, replacement) {
		return true, recovery
	}
	if err := disk.RenameFlags(staged, target, unix.RENAME_EXCHANGE); err != nil {
		return true, recovery
	}
	restored, data, err := readEditorPublicationFile(disk, staged, limit)
	if err != nil || !sameEditorFile(restored, published) || !bytes.Equal(data, replacement) {
		return true, recovery
	}
	return false, ErrConflict
}

func sameEditorFile(current, expected fs.FileInfo) bool {
	if !os.SameFile(current, expected) || current.Size() != expected.Size() || current.Mode() != expected.Mode() || !current.ModTime().Equal(expected.ModTime()) {
		return false
	}
	currentStat, currentOK := current.Sys().(*syscall.Stat_t)
	expectedStat, expectedOK := expected.Sys().(*syscall.Stat_t)
	return !currentOK || !expectedOK || (currentStat.Uid == expectedStat.Uid && currentStat.Gid == expectedStat.Gid && currentStat.Nlink == expectedStat.Nlink)
}

func readEditorPublicationFile(disk *rootedio.FS, path string, limit int64) (fs.FileInfo, []byte, error) {
	file, err := disk.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > limit {
		return nil, nil, ErrConflict
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if etag(before) != etag(after) || int64(len(data)) != after.Size() || int64(len(data)) > limit {
		return nil, nil, ErrConflict
	}
	return after, data, nil
}

func copyReplacementMetadata(disk *rootedio.FS, source string, target *os.File, info fs.FileInfo) error {
	if err := target.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		if err := unix.Fchown(int(target.Fd()), int(stat.Uid), int(stat.Gid)); err != nil && !errors.Is(err, unix.EPERM) {
			return err
		}
	}

	original, err := disk.OpenFile(source, unix.O_PATH, 0)
	if err != nil {
		return err
	}
	defer original.Close()
	originalPath := fmt.Sprintf("/proc/self/fd/%d", original.Fd())
	size, err := unix.Listxattr(originalPath, nil)
	if errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	if err != nil || size == 0 {
		return err
	}
	names := make([]byte, size)
	size, err = unix.Listxattr(originalPath, names)
	if err != nil {
		return err
	}
	for _, name := range strings.Split(strings.TrimRight(string(names[:size]), "\x00"), "\x00") {
		if !strings.HasPrefix(name, "user.") && name != "system.posix_acl_access" {
			continue
		}
		valueSize, err := unix.Getxattr(originalPath, name, nil)
		if err != nil {
			return err
		}
		value := make([]byte, valueSize)
		valueSize, err = unix.Getxattr(originalPath, name, value)
		if err != nil {
			return err
		}
		if err := unix.Fsetxattr(int(target.Fd()), name, value[:valueSize], 0); err != nil {
			return err
		}
	}
	return nil
}
