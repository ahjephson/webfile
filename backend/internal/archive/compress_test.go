package archive

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/filesystem"
)

func TestCompressZIPArchivesSelectionAndHonorsExclusions(t *testing.T) {
	root := t.TempDir()
	for _, folder := range []string{"photos/empty", "photos/private"} {
		if err := os.MkdirAll(filepath.Join(root, folder), 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(root, "notes.txt"), "notes")
	writeTestFile(t, filepath.Join(root, "photos", "café.txt"), "photo")
	writeTestFile(t, filepath.Join(root, "photos", "hidden.txt"), "excluded by name")
	writeTestFile(t, filepath.Join(root, "photos", "private", "omitted.txt"), "excluded by path")
	resolver := testResolver(t, filesystem.Root{
		Name: "Files", Path: root, ExcludedNames: []string{"hidden.txt"}, ExcludedPaths: []string{"/photos/private"},
	})
	result, err := New(Config{}, resolver).Compress(context.Background(), []string{"/Files/notes.txt", "/Files/photos"}, "/Files/selection.zip", CompressionOptions{Format: "zip"}, nil, nil)
	if err != nil || result.Files != 2 || result.Bytes != 10 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	archive, err := zip.OpenReader(filepath.Join(root, "selection.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	contents := map[string]string{}
	for _, entry := range archive.File {
		reader, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		contents[entry.Name] = string(data)
	}
	want := map[string]string{"notes.txt": "notes", "photos/": "", "photos/empty/": "", "photos/café.txt": "photo"}
	if !reflect.DeepEqual(contents, want) {
		t.Fatalf("archive contents = %v, want %v", contents, want)
	}
	if _, err := os.Stat(filepath.Join(root, "notes.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestCompressZIPFailureKeepsDestinationAndRemovesStaging(t *testing.T) {
	for _, scenario := range []string{"cancel", "late collision", "symbolic link"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "source.txt")
			writeTestFile(t, source, "original")
			resolver := testResolver(t, filesystem.Root{Name: "Files", Path: root})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			destination := filepath.Join(root, "archive.zip")
			if scenario == "symbolic link" {
				if err := os.Symlink(source, filepath.Join(root, "link.txt")); err != nil {
					t.Fatal(err)
				}
				source = filepath.Join(root, "link.txt")
			}
			_, err := New(Config{}, resolver).Compress(ctx, []string{"/Files/" + filepath.Base(source)}, "/Files/archive.zip", CompressionOptions{Format: "zip"}, func(Progress) {
				if scenario == "cancel" {
					cancel()
				}
			}, func() error {
				if scenario == "late collision" {
					return os.WriteFile(destination, []byte("existing"), 0600)
				}
				return nil
			})
			switch scenario {
			case "late collision":
				if !errors.Is(err, fs.ErrExist) {
					t.Fatalf("expected destination conflict, got %v", err)
				}
				if contents, err := os.ReadFile(destination); err != nil || string(contents) != "existing" {
					t.Fatalf("existing destination changed: %q, %v", contents, err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected cancellation, got %v", err)
				}
			case "symbolic link":
				if clienterror.Text(err) != string(clienterror.ArchiveUnsupportedSource) {
					t.Fatalf("expected symbolic link rejection, got %v", err)
				}
			}
			if scenario != "late collision" {
				if _, err := os.Stat(destination); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("unexpected archive after failure: %v", err)
				}
			}
			if staged, err := filepath.Glob(filepath.Join(root, stagingPrefix+"*")); err != nil || len(staged) != 0 {
				t.Fatalf("staging remains: %v, %v", staged, err)
			}
		})
	}
}

func TestCompressTARFormats(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "source.txt"), "inside the archive")
	compressor := New(Config{}, testResolver(t, filesystem.Root{Name: "Files", Path: root}))
	for _, format := range []string{"tar", "tar.gz"} {
		t.Run(format, func(t *testing.T) {
			name := "archive." + format
			if _, err := compressor.Compress(context.Background(), []string{"/Files/source.txt"}, "/Files/"+name, CompressionOptions{Format: format}, nil, nil); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(filepath.Join(root, name))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			var input io.Reader = file
			if format == "tar.gz" {
				compressed, err := gzip.NewReader(input)
				if err != nil {
					t.Fatal(err)
				}
				defer compressed.Close()
				input = compressed
			}
			archive := tar.NewReader(input)
			member, err := archive.Next()
			if err != nil || member.Name != "source.txt" {
				t.Fatalf("archive member = %+v, error = %v", member, err)
			}
			data, err := io.ReadAll(archive)
			if err != nil || string(data) != "inside the archive" {
				t.Fatalf("archive content = %q, error = %v", data, err)
			}
		})
	}
}

func TestCompressSevenZipCapturesTheToolFailure(t *testing.T) {
	root := t.TempDir()
	tool := filepath.Join(t.TempDir(), "7z")
	script := "#!/bin/sh\nfor arg; do\n  if [ \"$arg\" = -bse2 ]; then\n    echo '/private archive: No space left on device' >&2\n    exit 2\n  fi\ndone\nexit 2\n"
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(root, "source.txt"), "contents")
	compressor := New(Config{Executable: tool}, testResolver(t, filesystem.Root{Name: "Files", Path: root}))
	_, err := compressor.Compress(t.Context(), []string{"/Files/source.txt"}, "/Files/output.7z", CompressionOptions{}, nil, nil)
	if diagnostic := clienterror.Diagnostic(err); !strings.Contains(diagnostic, "not enough free disk space") || strings.Contains(diagnostic, "/private") {
		t.Fatalf("diagnostic = %q, err = %v", diagnostic, err)
	}
}

func TestCompressWithSevenZipAndPassword(t *testing.T) {
	tool := realSevenZip(t)
	root := t.TempDir()
	contents := strings.Repeat("inside the archive", 1<<19)
	writeTestFile(t, filepath.Join(root, "source.txt"), contents)
	compressor := New(Config{Executable: tool, InspectArgs: []string{"l", "-slt", "{archive}"}}, testResolver(t, filesystem.Root{Name: "Files", Path: root}))
	for _, options := range []CompressionOptions{
		{},
		{Format: "zip", Password: "fixture passphrase"},
		{Format: "7z", Password: "fixture passphrase", EncryptNames: true},
	} {
		name := "public.7z"
		if options.Password != "" {
			name = "protected" + options.extension()
		}
		t.Run(name, func(t *testing.T) {
			destination := "/Files/" + name
			if _, err := compressor.Compress(context.Background(), []string{"/Files/source.txt"}, destination, options, nil, nil); err != nil {
				t.Fatal(err)
			}
			list, err := compressor.Preview(context.Background(), destination, "")
			if options.EncryptNames {
				if !errors.Is(err, ErrPasswordRequired) {
					t.Fatalf("listing encrypted filenames: %v", err)
				}
				list, err = compressor.Preview(context.Background(), destination, options.Password)
			}
			if err != nil || len(list) != 1 || list[0].Path != "source.txt" || list[0].Size != int64(len(contents)) || list[0].Encrypted != (options.Password != "") {
				t.Fatalf("archive listing = %+v, error = %v", list, err)
			}
			cmd := exec.Command(tool, "t", "-bso0", "--", filepath.Join(root, name))
			cmd.Stdin = strings.NewReader(options.Password + "\n")
			if err := cmd.Run(); err != nil {
				t.Fatalf("test archive contents: %v", err)
			}
		})
	}
}

func TestEncryptedScratchStaysOutsideDestination(t *testing.T) {
	trusted, destination := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", trusted)
	stage, err := os.OpenRoot(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	scratch, cleanup, err := openCompressionScratch(stage, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(trusted)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one private scratch directory inside %s: %v, %v", trusted, entries, err)
	}
	created, err := os.Stat(filepath.Join(trusted, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := scratch.Stat(".")
	if err != nil || !os.SameFile(pinned, created) {
		t.Fatalf("scratch is not pinned to its private directory: %v, %v", pinned, err)
	}
	cleanup()
	for _, directory := range []string{trusted, destination} {
		entries, err := os.ReadDir(directory)
		if err != nil || len(entries) != 0 {
			t.Errorf("unexpected files in %s: %v, error %v", directory, entries, err)
		}
	}
}

func TestSevenZipUsesDestinationScratchAndPreservesMetadata(t *testing.T) {
	tool := realSevenZip(t)
	root := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(root, "unavailable"))
	directory := filepath.Join(root, "source")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(directory, "report.txt")
	writeTestFile(t, file, "content")
	if err := os.Chmod(file, 0444); err != nil {
		t.Fatal(err)
	}
	stamp := time.Date(2020, 4, 5, 6, 7, 8, 0, time.UTC)
	if err := os.Chtimes(directory, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
	compressor := New(Config{Executable: tool}, testResolver(t, filesystem.Root{Name: "Files", Path: root}))
	if _, err := compressor.Compress(t.Context(), []string{"/Files/source"}, "/Files/out.7z", CompressionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if scratch, err := filepath.Glob(filepath.Join(root, stagingPrefix+"*")); err != nil || len(scratch) != 0 {
		t.Fatalf("scratch remaining: %v, error: %v", scratch, err)
	}
	archivePath := filepath.Join(root, "out.7z")
	listing, err := exec.Command(tool, "l", "-slt", "--", archivePath).CombinedOutput()
	if err != nil || !strings.Contains(string(listing), "dr-xr-xr-x") || !strings.Contains(string(listing), "-r--r--r--") {
		t.Fatalf("stored permissions: %v\n%s", err, listing)
	}
	extracted := filepath.Join(root, "extracted")
	output, err := exec.Command(tool, "x", "-o"+extracted, "--", archivePath).CombinedOutput()
	if err != nil {
		t.Fatalf("extract archive: %v\n%s", err, output)
	}
	extractedDirectory := filepath.Join(extracted, "source")
	t.Cleanup(func() { _ = os.Chmod(extractedDirectory, 0700) })
	info, err := os.Stat(extractedDirectory)
	if err != nil || !info.ModTime().Equal(stamp) {
		t.Fatalf("extracted directory metadata = %v, error = %v", info, err)
	}
}

func TestSevenZipOptionsValidation(t *testing.T) {
	zero, big := 0, 4097
	for _, tc := range []struct {
		name        string
		options     CompressionOptions
		destination string
		message     string
	}{
		{"wrong format", CompressionOptions{Format: "zip", SevenZip: &SevenZipOptions{}}, "out.zip", "require 7z"},
		{"store", CompressionOptions{Level: &zero, SevenZip: &SevenZipOptions{}}, "out.7z", "compression enabled"},
		{"method", CompressionOptions{SevenZip: &SevenZipOptions{Method: "unexpected"}}, "out.7z", "compression method"},
		{"dictionary", CompressionOptions{SevenZip: &SevenZipOptions{DictionaryMiB: &big}}, "out.7z", "dictionary size"},
		{"word size", CompressionOptions{SevenZip: &SevenZipOptions{WordSize: &zero}}, "out.7z", "word size"},
		{"solid block", CompressionOptions{SevenZip: &SevenZipOptions{SolidBlockMiB: &big}}, "out.7z", "solid block size"},
		{"threads", CompressionOptions{SevenZip: &SevenZipOptions{Threads: &zero}}, "out.7z", "CPU threads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.options.Validate(tc.destination)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("Validate() = %v, want an error containing %q", err, tc.message)
			}
		})
	}
}

func TestCompressWithAdvancedSevenZipOptions(t *testing.T) {
	tool := realSevenZip(t)
	root := t.TempDir()
	for _, name := range []string{"first.txt", "second.txt"} {
		writeTestFile(t, filepath.Join(root, name), strings.Repeat("contents of "+name+"\n", 4096))
	}
	compressor := New(Config{Executable: tool}, testResolver(t, filesystem.Root{Name: "Files", Path: root}))
	dictionary, wordSize, solidBlock, threads := 4, 64, 0, 2
	options := CompressionOptions{SevenZip: &SevenZipOptions{
		Method: "LZMA", DictionaryMiB: &dictionary, WordSize: &wordSize, SolidBlockMiB: &solidBlock, Threads: &threads,
	}}
	if _, err := compressor.Compress(context.Background(), []string{"/Files/first.txt", "/Files/second.txt"}, "/Files/advanced.7z", options, nil, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "advanced.7z")
	output, err := exec.Command(tool, "l", "-slt", "--", path).CombinedOutput()
	if err != nil || !strings.Contains(string(output), "Method = LZMA:") || !strings.Contains(string(output), "Solid = -") {
		t.Fatalf("expected a non-solid LZMA archive, got %v:\n%s", err, output)
	}
	if output, err := exec.Command(tool, "t", "-bso0", "--", path).CombinedOutput(); err != nil {
		t.Fatalf("test archive contents: %v\n%s", err, output)
	}
}
