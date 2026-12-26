package httpserver

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"webfile/internal/archive"
	"webfile/internal/filesystem"
	"webfile/internal/operations"
)

func TestWorkerRecoversUnpublishedCompressionAfterCrash(t *testing.T) {
	const fixtureKey = "WEBFILE_TEST_COMPRESSION_CRASH"
	open := func(disk string) (*operations.Manager, *filesystem.Service, *archive.Extractor) {
		t.Helper()
		resolver, err := filesystem.NewResolver([]filesystem.Root{{Name: "Files", Path: disk}})
		if err != nil {
			t.Fatal(err)
		}
		manager, err := operations.Open(filepath.Join(disk, "tasks.db"), 50, 2)
		if err != nil {
			t.Fatal(err)
		}
		return manager, filesystem.NewService(resolver, 1024), archive.New(archive.Config{Executable: "/bin/true"}, resolver)
	}
	if disk := os.Getenv(fixtureKey); disk != "" {
		manager, files, extractor := open(disk)
		server := NewWorker(files, nil, nil, extractor, manager, "")
		mode := os.Getenv("WEBFILE_TEST_COMPRESSION_MODE")
		destination := "/Files/output.zip"
		options := archive.CompressionOptions{Format: "zip", TrackStaging: server.trackCompressionStage}
		if mode != "zip" {
			destination, options.Format = "/Files/output.7z", "7z"
		}
		if mode == "encrypted" {
			options.Password = "fixture"
		}
		_, err := extractor.Compress(t.Context(), []string{"/Files/input.txt"}, destination, options, func(p archive.Progress) {
			if mode != "zip" && p.Phase == "preparing" && p.BytesDone >= 1<<20 {
				os.Exit(42)
			}
		}, func() error {
			os.Exit(42)
			return nil
		})
		t.Fatalf("compression did not reach publication: %v", err)
	}
	for _, mode := range []string{"zip", "7z", "encrypted"} {
		t.Run(mode, func(t *testing.T) {
			temp, disk := t.TempDir(), t.TempDir()
			tempLink := filepath.Join(t.TempDir(), "linked-temp")
			if err := os.Symlink(temp, tempLink); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", tempLink)
			if err := os.WriteFile(filepath.Join(disk, "input.txt"), bytes.Repeat([]byte("x"), 2<<20), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWorkerRecoversUnpublishedCompressionAfterCrash$")
			cmd.Env = append(os.Environ(), fixtureKey+"="+disk, "WEBFILE_TEST_COMPRESSION_MODE="+mode)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 42 {
				t.Fatalf("compression worker failed before intended crash: %v %s", err, out)
			}
			staged, err := filepath.Glob(filepath.Join(disk, ".webfile-extract-compress-*"))
			if err != nil || len(staged) != 1 {
				t.Fatalf("crash did not leave a staging directory: %v %v", staged, err)
			}
			var copied string
			switch mode {
			case "zip":
				copied = filepath.Join(staged[0], "archive.zip")
			case "7z":
				copied = filepath.Join(staged[0], "inputs", "input.txt")
			case "encrypted":
				matches, err := filepath.Glob(filepath.Join(temp, "webfile-compress-inputs-*", "input.txt"))
				if err != nil || len(matches) != 1 {
					t.Fatalf("crash did not leave private input staging: %v %v", matches, err)
				}
				copied = matches[0]
			}
			if data, err := os.Stat(copied); err != nil || data.Size() == 0 {
				t.Fatalf("test did not leave data behind: %v %v", data, err)
			}
			unowned := filepath.Join(disk, ".webfile-extract-compress-untracked")
			if err := os.Mkdir(unowned, 0700); err != nil {
				t.Fatal(err)
			}
			unownedArchive := filepath.Join(unowned, "archive.zip")
			if err := os.WriteFile(unownedArchive, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "encrypted" {
				// The elevated exit path reopens only the private SQLite store.
				resolver, err := filesystem.NewResolver([]filesystem.Root{{Name: "Files", Path: disk}})
				if err != nil {
					t.Fatal(err)
				}
				extractor := archive.New(archive.Config{}, resolver)
				if err := operations.RecoverStoredCompressionStages(filepath.Join(disk, "tasks.db"), extractor.RecoverCompressionReceipt); err != nil {
					t.Fatal(err)
				}
			} else {
				manager, files, extractor := open(disk)
				defer manager.Close(context.Background())
				defer files.Close()
				NewWorker(files, nil, nil, extractor, manager, "")
			}
			for _, path := range []string{staged[0], copied} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("worker restart left %s behind: %v", path, err)
				}
			}
			if data, err := os.ReadFile(unownedArchive); err != nil || string(data) != "keep" {
				t.Fatalf("recovery removed untracked staging: %q %v", data, err)
			}
			if err := operations.RecoverStoredCompressionStages(filepath.Join(disk, "tasks.db"), func([]byte) error {
				t.Error("a completed recovery receipt was retained")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
