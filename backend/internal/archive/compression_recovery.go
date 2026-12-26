package archive

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"webfile/internal/rootedio"
)

const compressionScratchPrefix = "webfile-compress-inputs-"

func compressionTempDir() (string, error) {
	parent, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(parent)
}

func verifyNewCompressionDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	if !privateCompressionDirectory(info) {
		return errors.New("compression staging is not private")
	}
	if _, err := dir.Readdirnames(1); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("compression staging is not empty")
	}
	return nil
}

func privateCompressionDirectory(info fs.FileInfo) bool {
	return info.IsDir() && info.Mode().Perm() == 0700 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// CompressionStage is a recovery receipt for private archive staging. An empty
// Partial marks the separate temporary directory used for encrypted inputs.
type CompressionStage struct {
	Directory   string
	Partial     string
	Device      uint64
	Inode       uint64
	LocalInputs bool
}

func (e *Extractor) RecoverCompressionReceipt(receipt []byte) error {
	var stage CompressionStage
	if err := json.Unmarshal(receipt, &stage); err != nil {
		return err
	}
	return e.RecoverCompressionStage(stage)
}

func recordCompressionStage(root *os.Root, directory, partial string, localInputs bool, track func(CompressionStage) (func() error, error)) (func() error, error) {
	info, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return track(CompressionStage{Directory: directory, Partial: partial, Device: stat.Dev, Inode: stat.Ino, LocalInputs: localInputs})
}

func (e *Extractor) RecoverCompressionStage(stage CompressionStage) error {
	disk := e.resolver.IO()
	switch stage.Partial {
	case "":
		parent, err := compressionTempDir()
		if err != nil {
			return err
		}
		if filepath.Dir(stage.Directory) != parent || !strings.HasPrefix(filepath.Base(stage.Directory), compressionScratchPrefix) {
			return errors.New("invalid private compression input directory")
		}
		disk = rootedio.New(parent)
		defer disk.Close()
	case "archive.zip", "archive.tar", "archive.tar.gz", "archive.7z":
		if !strings.HasPrefix(filepath.Base(stage.Directory), compressionStagingPrefix) {
			return errors.New("invalid compression staging directory")
		}
	default:
		return errors.New("invalid compression staging filename")
	}
	info, err := disk.Lstat(stage.Directory)
	if errors.Is(err, fs.ErrNotExist) || err == nil && (!privateCompressionDirectory(info) || !stage.matches(info)) {
		return nil
	}
	if err != nil {
		return err
	}
	root, err := disk.OpenRoot(stage.Directory)
	if err != nil {
		return err
	}
	defer root.Close()
	pinned, err := root.Stat(".")
	if err != nil || !privateCompressionDirectory(pinned) || !stage.matches(pinned) {
		return err
	}
	return removeCompressionStage(disk, root, stage.Directory, stage.Partial, stage.LocalInputs)
}

func (s CompressionStage) matches(info fs.FileInfo) bool {
	stat := info.Sys().(*syscall.Stat_t)
	return stat.Dev == s.Device && stat.Ino == s.Inode
}

func removeCompressionStage(disk *rootedio.FS, root *os.Root, directory, partial string, localInputs bool) error {
	if partial == "" {
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := removeCompressionInputs(root, entry.Name()); err != nil {
				return err
			}
		}
	} else {
		if err := root.Remove(partial); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if localInputs {
			if err := removeCompressionInputs(root, "inputs"); err != nil {
				return err
			}
		}
	}
	original, err := root.Stat(".")
	if err != nil {
		return err
	}
	current, err := disk.Lstat(directory)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !os.SameFile(original, current) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := disk.Remove(directory); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func removeCompressionInputs(root *os.Root, name string) error {
	err := root.RemoveAll(name)
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	// 7z reads inputs with the source directory modes. A crash can bypass
	// restoration of owner write access. Repair access inside the pinned
	// private tree before retrying removal, and never walk through symlinks.
	if err := fs.WalkDir(root.FS(), name, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			return root.Chmod(path, 0700)
		}
		return err
	}); err != nil {
		return err
	}
	return root.RemoveAll(name)
}
