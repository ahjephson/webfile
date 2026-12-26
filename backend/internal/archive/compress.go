package archive

import (
	"archive/tar"
	"archive/zip"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"webfile/internal/clienterror"
	"webfile/internal/filesystem"
	"webfile/internal/rootedio"
	"webfile/internal/taskcontrol"
)

const stagingPrefix = ".webfile-extract-"
const compressionStagingPrefix = stagingPrefix + "compress-"

const DefaultCompressionFormat = "7z"

func IsCompressionFormat(format string) bool {
	switch format {
	case "zip", "7z", "tar", "tar.gz":
		return true
	default:
		return false
	}
}

type compressionSource struct {
	root filesystem.Root
	path string
}

type CompressionOptions struct {
	Format       string                                       `json:"format"`
	Level        *int                                         `json:"level,omitempty"`
	Password     string                                       `json:"password,omitempty"`
	EncryptNames bool                                         `json:"encrypt_names,omitempty"`
	SevenZip     *SevenZipOptions                             `json:"seven_zip,omitempty"`
	TrackStaging func(CompressionStage) (func() error, error) `json:"-"`
}

type SevenZipOptions struct {
	Method        string `json:"method,omitempty"`
	DictionaryMiB *int   `json:"dictionary_mib,omitempty"`
	WordSize      *int   `json:"word_size,omitempty"`
	SolidBlockMiB *int   `json:"solid_block_mib,omitempty"`
	Threads       *int   `json:"threads,omitempty"`
}

func (o SevenZipOptions) validate() error {
	switch o.Method {
	case "", "LZMA2", "LZMA":
	default:
		return errors.New("7z compression method must be LZMA2 or LZMA")
	}
	if o.DictionaryMiB != nil && (*o.DictionaryMiB < 1 || *o.DictionaryMiB > 64) {
		return errors.New("7z dictionary size must be between 1 and 64 MiB")
	}
	if o.WordSize != nil && (*o.WordSize < 5 || *o.WordSize > 273) {
		return errors.New("7z word size must be between 5 and 273")
	}
	if o.SolidBlockMiB != nil && (*o.SolidBlockMiB < 0 || *o.SolidBlockMiB > 4096) {
		return errors.New("7z solid block size must be between 0 and 4096 MiB")
	}
	if o.Threads != nil && (*o.Threads < 1 || *o.Threads > 8) {
		return errors.New("7z CPU threads must be between 1 and 8")
	}
	return nil
}

func (o SevenZipOptions) appendArgs(args []string) []string {
	if o.Method != "" || o.DictionaryMiB != nil || o.WordSize != nil {
		method := o.Method
		if method == "" {
			method = "LZMA2"
		}
		if o.DictionaryMiB != nil {
			method += fmt.Sprintf(":d=%dm", *o.DictionaryMiB)
		}
		if o.WordSize != nil {
			method += fmt.Sprintf(":fb=%d", *o.WordSize)
		}
		args = append(args, "-m0="+method)
	}
	if o.SolidBlockMiB != nil {
		if *o.SolidBlockMiB == 0 {
			args = append(args, "-ms=off")
		} else {
			args = append(args, fmt.Sprintf("-ms=%dm", *o.SolidBlockMiB))
		}
	}
	if o.Threads != nil {
		args = append(args, "-mmt="+strconv.Itoa(*o.Threads))
	}
	return args
}

func (o CompressionOptions) format() string {
	if o.Format == "" {
		return DefaultCompressionFormat
	}
	return o.Format
}

func (o CompressionOptions) extension() string {
	return "." + o.format()
}

func (o CompressionOptions) level() int {
	if o.Level != nil {
		return *o.Level
	}
	return 5
}

func (o CompressionOptions) Validate(destination string) error {
	if !IsCompressionFormat(o.format()) {
		return errors.New("choose ZIP, 7z, TAR, or TAR.GZ")
	}
	extension := o.extension()
	if !strings.HasSuffix(strings.ToLower(destination), extension) {
		return fmt.Errorf("the archive name must end in %s", extension)
	}
	if o.Level != nil && (*o.Level < 0 || *o.Level > 9 || extension == ".tar") {
		return errors.New("compression levels from 0 to 9 are available for ZIP, 7z, and TAR.GZ")
	}
	if o.Password != "" && (extension != ".zip" && extension != ".7z" || strings.ContainsAny(o.Password, "\x00\r\n") || len(o.Password) > 1024) {
		return errors.New("use a single-line password of up to 1024 bytes for ZIP or 7z")
	}
	if o.EncryptNames && (extension != ".7z" || o.Password == "") {
		return errors.New("filename encryption requires a password-protected 7z archive")
	}
	if o.SevenZip != nil {
		if extension != ".7z" || o.level() == 0 {
			return errors.New("advanced 7z options require 7z with compression enabled")
		}
		return o.SevenZip.validate()
	}
	return nil
}

// Compress writes to private staging before publishing a complete archive.
func (e *Extractor) Compress(ctx context.Context, sources []string, destination string, options CompressionOptions, report ProgressReporter, beforePublish func() error) (CreateResult, error) {
	if err := options.Validate(destination); err != nil {
		return CreateResult{}, err
	}
	disk := e.resolver.IO()
	_, target, err := e.resolver.ResolveForCreate(destination)
	if err != nil {
		return CreateResult{}, err
	}
	if _, err := disk.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			err = fs.ErrExist
		}
		return CreateResult{}, err
	}
	inputs := make([]compressionSource, 0, len(sources))
	names := make(map[string]bool, len(sources))
	for _, source := range sources {
		if err := taskcontrol.Wait(ctx); err != nil {
			return CreateResult{}, err
		}
		if filesystem.IsConfiguredRootPath(source) {
			return CreateResult{}, fs.ErrInvalid
		}
		root, absolute, err := e.resolver.ResolveEntry(source)
		if err != nil {
			return CreateResult{}, err
		}
		if target == absolute || strings.HasPrefix(target, absolute+string(os.PathSeparator)) {
			return CreateResult{}, clienterror.New("archive would be part of its own input", clienterror.ArchiveWithinSource)
		}
		name := filepath.Base(absolute)
		if names[name] {
			return CreateResult{}, clienterror.New("duplicate top-level archive entry", clienterror.ArchiveDuplicateNames)
		}
		names[name] = true
		inputs = append(inputs, compressionSource{root: root, path: absolute})
	}

	stage, err := disk.MkdirTemp(filepath.Dir(target), compressionStagingPrefix)
	if err != nil {
		return CreateResult{}, err
	}
	partialName := "archive" + options.extension()
	staging, err := disk.OpenRoot(stage)
	if err != nil {
		_ = disk.Remove(stage)
		return CreateResult{}, err
	}
	if err := verifyNewCompressionDirectory(staging); err != nil {
		_ = staging.Close()
		return CreateResult{}, err
	}
	var forget func() error
	localInputs := options.Password == "" && options.extension() == ".7z"
	defer func() {
		defer staging.Close()
		if err := removeCompressionStage(disk, staging, stage, partialName, localInputs); err != nil {
			slog.Warn("clean compression staging", "path", stage, "err", err)
		} else if forget != nil {
			if err := forget(); err != nil {
				slog.Warn("forget compression staging", "path", stage, "err", err)
			}
		}
	}()
	if options.TrackStaging != nil {
		forget, err = recordCompressionStage(staging, stage, partialName, localInputs, options.TrackStaging)
		if err != nil {
			return CreateResult{}, fmt.Errorf("record compression staging: %w", err)
		}
	}
	result := CreateResult{}
	if options.extension() == ".7z" || options.Password != "" {
		err = e.compressWithTool(ctx, disk, staging, partialName, inputs, options, &result, report)
	} else {
		err = writeNativeArchive(ctx, disk, staging, partialName, inputs, options, &result, report)
	}
	if err != nil {
		return CreateResult{}, err
	}
	if err := taskcontrol.Wait(ctx); err != nil {
		return CreateResult{}, err
	}
	stagedParent, err := staging.Open(".")
	if err != nil {
		return CreateResult{}, err
	}
	defer stagedParent.Close()
	targetParent, err := disk.OpenFile(filepath.Dir(target), unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		return CreateResult{}, err
	}
	defer targetParent.Close()
	if beforePublish != nil {
		if err := beforePublish(); err != nil {
			return CreateResult{}, err
		}
	}
	if err := publishCompressedArchive(int(stagedParent.Fd()), partialName, int(targetParent.Fd()), filepath.Base(target)); err != nil {
		return CreateResult{}, err
	}
	return result, nil
}

func publishCompressedArchive(stagedParent int, staged string, targetParent int, target string) error {
	err := unix.Renameat2(stagedParent, staged, targetParent, target, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return unix.Linkat(stagedParent, staged, targetParent, target, 0)
	}
	return err
}

type compressionEntry func(name, source string, info fs.FileInfo, copyTo func(io.Writer) error) error

func writeNativeArchive(ctx context.Context, disk *rootedio.FS, staging *os.Root, name string, inputs []compressionSource, options CompressionOptions, result *CreateResult, report ProgressReporter) error {
	file, err := staging.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	var writeEntry compressionEntry
	var finish func() error
	if options.extension() == ".zip" {
		writer := zip.NewWriter(file)
		writer.RegisterCompressor(zip.Deflate, func(output io.Writer) (io.WriteCloser, error) {
			return flate.NewWriter(output, options.level())
		})
		writeEntry = func(name, _ string, info fs.FileInfo, copyTo func(io.Writer) error) error {
			header, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			header.Name = name
			header.SetMode(info.Mode().Type() | info.Mode().Perm())
			if info.IsDir() {
				header.Name += "/"
			} else if options.level() != 0 {
				header.Method = zip.Deflate
			}
			output, err := writer.CreateHeader(header)
			if err != nil || info.IsDir() {
				return err
			}
			return copyTo(output)
		}
		finish = writer.Close
	} else {
		var output io.Writer = file
		var zipped io.WriteCloser
		if options.extension() == ".tar.gz" {
			zipped, err = gzip.NewWriterLevel(file, options.level())
			if err != nil {
				return err
			}
			output = zipped
		}
		writer := tar.NewWriter(output)
		writeEntry = func(name, _ string, info fs.FileInfo, copyTo func(io.Writer) error) error {
			header, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			header.Name = name
			header.Mode = int64(info.Mode().Perm())
			header.Uid, header.Gid, header.Uname, header.Gname = 0, 0, "", ""
			if info.IsDir() {
				header.Name += "/"
			}
			if err := writer.WriteHeader(header); err != nil || info.IsDir() {
				return err
			}
			return copyTo(writer)
		}
		finish = func() error {
			if zipped != nil {
				return errors.Join(writer.Close(), zipped.Close())
			}
			return writer.Close()
		}
	}
	if err := writeCompressionSources(ctx, disk, inputs, result, "Compressing", report, writeEntry); err != nil {
		return err
	}
	return errors.Join(finish(), file.Sync(), file.Close())
}

func (e *Extractor) compressWithTool(ctx context.Context, disk *rootedio.FS, staging *os.Root, outputName string, inputs []compressionSource, options CompressionOptions, result *CreateResult, report ProgressReporter) error {
	if !e.Enabled() {
		return clienterror.New("archive creation tool is not configured", clienterror.ArchiveToolUnavailable)
	}
	inputRoot, cleanup, err := openCompressionScratch(staging, options.Password != "", options.TrackStaging)
	if err != nil {
		return err
	}
	defer cleanup()
	// Pass large regular inputs by descriptor where possible, keeping a
	// bounded number open so archives with many files still fit the fd limit.
	const maxPinnedFiles = 64
	const minPinnedBytes = 8 << 20
	type pinnedInput struct {
		file *os.File
		info fs.FileInfo
	}
	var pinned []pinnedInput
	defer func() {
		for _, input := range pinned {
			_ = input.file.Close()
		}
	}()
	type directoryMetadata struct {
		name  string
		mode  fs.FileMode
		mtime time.Time
	}
	var directories []directoryMetadata
	defer func() {
		// Restore owner access in parent-first order so cleanup can remove
		// directories that were archived with read-only permissions.
		for _, directory := range directories {
			_ = inputRoot.Chmod(directory.name, 0700)
		}
	}()
	if err := writeCompressionSources(ctx, disk, inputs, result, "Preparing", report, func(name, source string, info fs.FileInfo, copyTo func(io.Writer) error) error {
		if info.IsDir() {
			if err := inputRoot.Mkdir(name, 0700); err != nil {
				return err
			}
			directories = append(directories, directoryMetadata{name, info.Mode().Perm(), info.ModTime()})
			return nil
		}
		if info.Size() >= minPinnedBytes && len(pinned) < maxPinnedFiles {
			file, actual, err := openArchiveSource(disk, source, info)
			if err != nil {
				return err
			}
			// The tool sees only the pinned file and the validated archive
			// name. The output directory occupies descriptor 3.
			if err := inputRoot.Symlink(fmt.Sprintf("/proc/self/fd/%d", 4+len(pinned)), name); err != nil {
				_ = file.Close()
				return err
			}
			pinned = append(pinned, pinnedInput{file, actual})
			result.Files++
			return nil
		}
		output, err := inputRoot.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		err = copyTo(output)
		if err == nil {
			err = output.Chmod(stagedReadMode(info.Mode().Perm(), 0400))
		}
		if err := errors.Join(err, output.Close()); err != nil {
			return err
		}
		return inputRoot.Chtimes(name, time.Time{}, info.ModTime())
	}); err != nil {
		return err
	}
	for index := len(directories) - 1; index >= 0; index-- {
		directory := directories[index]
		if err := taskcontrol.Wait(ctx); err != nil {
			return err
		}
		if err := inputRoot.Chtimes(directory.name, time.Time{}, directory.mtime); err != nil {
			return err
		}
		if err := inputRoot.Chmod(directory.name, stagedReadMode(directory.mode, 0500)); err != nil {
			return err
		}
	}
	outputDir, err := staging.Open(".")
	if err != nil {
		return err
	}
	defer outputDir.Close()
	inputDir, err := inputRoot.Open(".")
	if err != nil {
		return err
	}
	defer inputDir.Close()
	args := []string{"a", "-t" + strings.TrimPrefix(options.extension(), "."), "-mx=" + strconv.Itoa(options.level()), "-bso0", "-bse2", "-bsp0", "-spd"}
	if options.SevenZip != nil {
		args = options.SevenZip.appendArgs(args)
	}
	if options.Password != "" {
		args = append(args, "-p")
		if options.extension() == ".zip" {
			args = append(args, "-mem=AES256")
		}
		if options.EncryptNames {
			args = append(args, "-mhe=on")
		}
	}
	args = append(args, "--", "/proc/self/fd/3/"+outputName)
	for _, input := range inputs {
		args = append(args, "./"+filepath.Base(input.path))
	}
	cmd := exec.CommandContext(ctx, e.cfg.Executable, args...)
	var stderr archiveDiagnosticTail
	cmd.Stderr = &stderr
	cmd.Dir = fmt.Sprintf("/proc/self/fd/%d", inputDir.Fd())
	cmd.ExtraFiles = []*os.File{outputDir}
	for _, input := range pinned {
		cmd.ExtraFiles = append(cmd.ExtraFiles, input.file)
	}
	if options.Password != "" {
		cmd.Stdin = strings.NewReader(options.Password + "\n" + options.Password + "\n")
	}
	if report != nil {
		report(Progress{Phase: "compressing", Message: "Compressing archive", ItemsDone: result.Files, BytesDone: result.Bytes})
	}
	if err := taskcontrol.Run(ctx, cmd); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return clienterror.New("configured archive creation tool could not start", clienterror.ArchiveToolUnavailable)
		}
		return archiveToolFailure(err, stderr.String(), options.Password != "")
	}
	for _, input := range pinned {
		if err := archiveSourceUnchanged(input.file, input.info); err != nil {
			return err
		}
		result.Bytes += input.info.Size()
	}
	output, err := staging.OpenFile(outputName, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(output.Chmod(0600), output.Sync(), output.Close())
}

func openCompressionScratch(staging *os.Root, encrypted bool, track func(CompressionStage) (func() error, error)) (*os.Root, func(), error) {
	if encrypted {
		// Only encrypted archive data may reach the destination filesystem.
		// TMPDIR lets the worker use a trusted volume with enough capacity.
		parent, err := compressionTempDir()
		if err != nil {
			return nil, nil, err
		}
		directory, err := os.MkdirTemp(parent, compressionScratchPrefix)
		if err != nil {
			return nil, nil, err
		}
		disk := rootedio.New(parent)
		root, err := disk.OpenRoot(directory)
		if err != nil {
			_ = disk.Close()
			_ = os.Remove(directory)
			return nil, nil, err
		}
		if err := verifyNewCompressionDirectory(root); err != nil {
			_ = root.Close()
			_ = disk.Close()
			return nil, nil, err
		}
		var forget func() error
		cleanup := func() {
			defer disk.Close()
			defer root.Close()
			if err := removeCompressionStage(disk, root, directory, "", false); err != nil {
				slog.Warn("clean private compression inputs", "path", directory, "err", err)
			} else if forget != nil {
				if err := forget(); err != nil {
					slog.Warn("forget private compression inputs", "path", directory, "err", err)
				}
			}
		}
		if track != nil {
			forget, err = recordCompressionStage(root, directory, "", false, track)
			if err != nil {
				cleanup()
				return nil, nil, fmt.Errorf("record private compression inputs: %w", err)
			}
		}
		return root, cleanup, nil
	}
	const name = "inputs"
	if err := staging.Mkdir(name, 0700); err != nil {
		return nil, nil, err
	}
	root, err := staging.OpenRoot(name)
	if err != nil {
		_ = staging.Remove(name)
		return nil, nil, err
	}
	return root, func() {
		_ = root.Close()
		_ = staging.RemoveAll(name)
	}, nil
}

func stagedReadMode(mode, required fs.FileMode) fs.FileMode {
	if os.Geteuid() != 0 {
		// A source readable through its group or ACL becomes owned by the
		// worker in the staging tree, where the tool needs owner access.
		mode |= required
	}
	return mode
}

func writeCompressionSources(ctx context.Context, disk *rootedio.FS, inputs []compressionSource, result *CreateResult, activity string, report ProgressReporter, writeEntry compressionEntry) error {
	for _, source := range inputs {
		if err := writeCompressionSource(ctx, disk, source, result, activity, report, writeEntry); err != nil {
			return err
		}
	}
	return nil
}

func writeCompressionSource(ctx context.Context, disk *rootedio.FS, source compressionSource, result *CreateResult, activity string, report ProgressReporter, writeEntry compressionEntry) error {
	excludedNames := make(map[string]struct{}, len(source.root.ExcludedNames))
	for _, name := range source.root.ExcludedNames {
		excludedNames[name] = struct{}{}
	}
	return disk.WalkDir(source.path, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := taskcontrol.Wait(ctx); err != nil {
			return err
		}
		if strings.HasPrefix(entry.Name(), stagingPrefix) || archiveEntryExcluded(source.root, current, entry.Name(), excludedNames) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if strings.ContainsRune(name, '\\') || len(name) > 1 && name[1] == ':' {
			return clienterror.New("unsupported archive entry name", clienterror.ArchiveInvalidName)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return clienterror.New("symbolic link or special file in compression input", clienterror.ArchiveUnsupportedSource)
		}
		relative, err := filepath.Rel(filepath.Dir(source.path), current)
		if err != nil {
			return err
		}
		return writeEntry(filepath.ToSlash(relative), current, info, func(output io.Writer) error {
			emit := func() {
				if report != nil {
					report(Progress{Phase: strings.ToLower(activity), Message: activity + " " + entry.Name(), ItemsDone: result.Files, BytesDone: result.Bytes})
				}
			}
			emit()
			if err := copyArchiveSource(ctx, disk, output, current, info, func(n int64) {
				previous := result.Bytes
				result.Bytes += n
				if result.Bytes>>20 != previous>>20 {
					emit()
				}
			}); err != nil {
				return err
			}
			result.Files++
			return nil
		})
	})
}

func openArchiveSource(disk *rootedio.FS, source string, expected fs.FileInfo) (*os.File, fs.FileInfo, error) {
	file, err := disk.OpenFile(source, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	actual, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !actual.Mode().IsRegular() || !os.SameFile(expected, actual) || actual.Size() != expected.Size() ||
		!actual.ModTime().Equal(expected.ModTime()) || actual.Mode() != expected.Mode() {
		_ = file.Close()
		return nil, nil, clienterror.New("source changed before archive write", clienterror.ArchiveSourceChanged)
	}
	return file, actual, nil
}

func copyArchiveSource(ctx context.Context, disk *rootedio.FS, output io.Writer, source string, expected fs.FileInfo, report func(int64)) error {
	file, actual, err := openArchiveSource(disk, source, expected)
	if err != nil {
		return err
	}
	defer file.Close()
	if destination, ok := output.(*os.File); ok && unix.IoctlFileClone(int(destination.Fd()), int(file.Fd())) == nil {
		report(actual.Size())
	} else {
		if _, err := io.Copy(output, zipInput{ctx: ctx, file: file, report: report}); err != nil {
			return err
		}
	}
	return archiveSourceUnchanged(file, actual)
}

func archiveSourceUnchanged(file *os.File, actual fs.FileInfo) error {
	current, err := file.Stat()
	if err != nil {
		return err
	}
	if current.Size() != actual.Size() || !current.ModTime().Equal(actual.ModTime()) || current.Mode() != actual.Mode() {
		return clienterror.New("source changed during archive write", clienterror.ArchiveSourceChanged)
	}
	return nil
}

type zipInput struct {
	ctx    context.Context
	file   *os.File
	report func(int64)
}

func (r zipInput) Read(buffer []byte) (int, error) {
	if err := taskcontrol.Wait(r.ctx); err != nil {
		return 0, err
	}
	n, err := r.file.Read(buffer)
	if n > 0 {
		r.report(int64(n))
	}
	return n, err
}
