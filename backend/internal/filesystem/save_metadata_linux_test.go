//go:build linux

package filesystem

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestEditorExchangeRestoresEditMadeAfterFinalVersionCheck(t *testing.T) {
	service, root := testService(t)
	disk := service.resolver.disk
	target, staged := filepath.Join(root, "target.txt"), filepath.Join(root, ".editor-stage")
	original, external, replacement := []byte("before"), []byte("edited"), []byte("webfile")
	if err := os.WriteFile(target, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, replacement, 0o600); err != nil {
		t.Fatal(err)
	}
	expected, content, err := readEditorPublicationFile(disk, target, 1024)
	if err != nil {
		t.Fatal(err)
	}
	published, err := disk.Stat(staged)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, external, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(target, expected.ModTime(), expected.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := disk.RenameFlags(staged, target, unix.RENAME_EXCHANGE); err != nil {
		t.Fatal(err)
	}
	if keep, err := verifyEditorExchange(disk, staged, target, expected, published, content, replacement, 1024); keep || !errors.Is(err, ErrConflict) {
		t.Fatalf("keep=%t err=%v, want conflict and restored target", keep, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != string(external) {
		t.Fatalf("external edit lost: %q %v", data, err)
	}
}

func TestWriteTextRejectsReplacementWithSameSizeAndModifiedTime(t *testing.T) {
	service, root := testService(t)
	name := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(name, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := service.ReadText(context.Background(), "/Files/notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(root, "replacement.txt")
	if err := os.WriteFile(replacement, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, loaded.Modified, loaded.Modified); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, name); err != nil {
		t.Fatal(err)
	}
	if _, err := service.WriteText(context.Background(), "/Files/notes.txt", []byte("new"), loaded.ETag, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want conflict", err)
	}
	data, err := os.ReadFile(name)
	if err != nil || string(data) != "edited" {
		t.Fatalf("replacement content=%q err=%v", data, err)
	}
}

func TestWriteTextPreservesHardLinkIdentity(t *testing.T) {
	target, root := testService(t)
	original := filepath.Join(root, "original.txt")
	linked := filepath.Join(root, "linked.txt")
	if err := os.WriteFile(original, []byte("before"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(original, linked); err != nil {
		t.Fatal(err)
	}

	if _, err := target.WriteText(context.Background(), "/Files/original.txt", []byte("after"), "", false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(linked)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "after" {
		t.Fatalf("linked content=%q", data)
	}
}

func TestWriteTextPreservesUserExtendedAttributes(t *testing.T) {
	target, root := testService(t)
	path := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(path, "user.webfile-test", []byte("value"), 0); err != nil {
		t.Skipf("extended attributes unavailable: %v", err)
	}

	if _, err := target.WriteText(context.Background(), "/Files/notes.txt", []byte("after"), "", false); err != nil {
		t.Fatal(err)
	}
	value := make([]byte, 32)
	size, err := unix.Getxattr(path, "user.webfile-test", value)
	if err != nil {
		t.Fatal(err)
	}
	if string(value[:size]) != "value" {
		t.Fatalf("attribute=%q", value[:size])
	}
}

func TestGIVEN_WriteOnlyFile_WHEN_SavingText_THEN_PreservesWriteAccessWithoutRequiringRead(t *testing.T) {
	target, root := testService(t)
	path := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0200); err != nil {
		t.Fatal(err)
	}
	if _, err := target.WriteText(context.Background(), "/Files/notes.txt", []byte("after"), "", false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0200 {
		t.Fatalf("permissions changed: %v %v", info, err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "after" {
		t.Fatalf("save failed: %q %v", data, err)
	}
}
