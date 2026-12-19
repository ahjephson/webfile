package filesystem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func TestTransferContinuesAfterMissingSources(t *testing.T) {
	for _, kind := range []string{"copy", "move"} {
		t.Run(kind, func(t *testing.T) {
			service, root := testService(t)
			if err := os.Mkdir(filepath.Join(root, "to"), 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"first", "vanishes", "last"} {
				if err := os.WriteFile(filepath.Join(root, name), make([]byte, smallCopyLimit+1), 0600); err != nil {
					t.Fatal(err)
				}
			}
			transfer := service.NewTransfer(kind, []string{"/Files/first", "/Files/absent", "/Files/vanishes", "/Files/last"}, "/Files/to")
			transfer.ResolveMissingSources(false)
			ctx := context.Background()
			var conflict *TransferConflict
			if err := transfer.Run(ctx, nil); !errors.As(err, &conflict) || conflict.Category != missingSource || conflict.Source.Path != "/Files/absent" {
				t.Fatalf("expected a missing-source decision during scanning: %v", err)
			}
			if err := transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "skip", ApplyRemaining: true}); err != nil {
				t.Fatal(err)
			}
			var removed bool
			var result string
			if err := transfer.Run(ctx, func(progress TransferProgress) {
				if progress.Phase == transferPhaseCompleted {
					result = progress.Message
				}
				if progress.ItemsDone == 1 && !removed {
					removed = true
					if err := os.Remove(filepath.Join(root, "vanishes")); err != nil {
						t.Fatal(err)
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			if result != "2 processed · 2 skipped" {
				t.Fatalf("unexpected result: %q", result)
			}
			if skipped := transfer.SkippedSources(); !slices.Equal(skipped, []string{"/Files/absent", "/Files/vanishes"}) {
				t.Fatalf("wrong skipped paths: %v", skipped)
			}
			for _, name := range []string{"first", "last"} {
				if _, err := os.Stat(filepath.Join(root, "to", name)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestRenameOnlyMoveReturnsToQueueAfterLateConflict(t *testing.T) {
	service, root := testService(t)
	ctx := context.Background()
	if err := os.Mkdir(filepath.Join(root, "to"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	move := service.NewTransfer("move", []string{"/Files/first", "/Files/second"}, "/Files/to")
	enableUndoTest(t, move)
	if err := move.RunRenameOnly(ctx, func(progress TransferProgress) {
		if progress.ItemsDone == 1 {
			if err := os.WriteFile(filepath.Join(root, "to", "second"), []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}); !errors.Is(err, ErrMoveNeedsQueue) {
		t.Fatalf("got %v, want the regular queue", err)
	}
	var conflict *TransferConflict
	if err := move.Run(ctx, nil); !errors.As(err, &conflict) || conflict.Source.Name != "second" {
		t.Fatalf("regular run should continue at the second source: %v", err)
	}
	if err := move.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "keep_both"}); err != nil {
		t.Fatal(err)
	}
	if err := move.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"first": "first", "second": "existing", "second (copy)": "second"} {
		if data, err := os.ReadFile(filepath.Join(root, "to", name)); err != nil || string(data) != want {
			t.Errorf("%s contains %q, want %q: %v", name, data, want, err)
		}
	}
	if plan, reason := move.UndoPlan(); plan == nil || len(plan.Roots) != 2 {
		t.Fatalf("both moves should be undoable: %+v (%s)", plan, reason)
	}
}

func TestRenameOnlyMoveRejectsCrossFilesystemSources(t *testing.T) {
	from := t.TempDir()
	to, err := os.MkdirTemp("/dev/shm", "webfile-move-queue-")
	if err != nil {
		t.Skip("second filesystem unavailable", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(to) })
	fromInfo, err := os.Stat(from)
	if err != nil {
		t.Fatal(err)
	}
	toInfo, err := os.Stat(to)
	if err != nil {
		t.Fatal(err)
	}
	if fromInfo.Sys().(*syscall.Stat_t).Dev == toInfo.Sys().(*syscall.Stat_t).Dev {
		t.Skip("requires different filesystems")
	}
	if err := os.WriteFile(filepath.Join(from, "item"), []byte("contents"), 0600); err != nil {
		t.Fatal(err)
	}
	resolver, err := NewResolver([]Root{{Name: "From", Path: from}, {Name: "To", Path: to}})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(resolver, 1024)
	t.Cleanup(service.Close)
	move := service.NewTransfer("move", []string{"/From/item"}, "/To")
	if move.CanRenameOnly(context.Background()) {
		t.Fatal("cross-filesystem move qualified for early execution")
	}
	if err := move.RunRenameOnly(context.Background(), nil); !errors.Is(err, ErrMoveNeedsQueue) {
		t.Fatalf("got %v, want the regular queue", err)
	}
	if _, err := os.Stat(filepath.Join(to, "item")); !os.IsNotExist(err) {
		t.Fatalf("early move wrote to the destination: %v", err)
	}
}

func TestTransferDecisionsPreserveOrReplaceOnlyReviewedFiles(t *testing.T) {
	for _, choice := range []string{"skip", "keep_both", "replace"} {
		t.Run(choice, func(t *testing.T) {
			service, root := testService(t)
			os.Mkdir(filepath.Join(root, "from"), 0700)
			os.Mkdir(filepath.Join(root, "to"), 0700)
			os.WriteFile(filepath.Join(root, "from", "item.txt"), []byte("new"), 0600)
			os.WriteFile(filepath.Join(root, "to", "item.txt"), []byte("old"), 0640)
			transfer := service.NewTransfer("copy", []string{"/Files/from/item.txt"}, "/Files/to")
			var conflict *TransferConflict
			if err := transfer.Run(context.Background(), nil); !errors.As(err, &conflict) {
				t.Fatal(err)
			}
			if err := transfer.Decide(ConflictDecision{Revision: "stale", Choice: choice}); err == nil {
				t.Fatal("stale revision accepted")
			}
			if err := transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: choice}); err != nil {
				t.Fatal(err)
			}
			if err := transfer.Run(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(filepath.Join(root, "to", "item.txt"))
			want := "old"
			if choice == "replace" {
				want = "new"
			}
			if string(data) != want {
				t.Fatal(string(data), want)
			}
			if choice == "keep_both" {
				data, err := os.ReadFile(filepath.Join(root, "to", "item (copy).txt"))
				if err != nil || string(data) != "new" {
					t.Fatal(string(data), err)
				}
			}
			if choice == "replace" {
				info, _ := os.Stat(filepath.Join(root, "to", "item.txt"))
				if info.Mode().Perm() != 0640 {
					t.Fatal("destination mode changed", info.Mode())
				}
			}
			data, _ = os.ReadFile(filepath.Join(root, "from", "item.txt"))
			if string(data) != "new" {
				t.Fatal("copy changed source")
			}
		})
	}
}

func TestTransferMovesDirectoryWithoutChangingReadOnlyDescendants(t *testing.T) {
	for _, keepBoth := range []bool{false, true} {
		t.Run(fmt.Sprintf("keepBoth=%t", keepBoth), func(t *testing.T) {
			service, root := testService(t)
			source := filepath.Join(root, "folder")
			locked := filepath.Join(source, "locked")
			targetName := "folder"
			if keepBoth {
				targetName = "folder (copy)"
			}
			destination := filepath.Join(root, "to", targetName)
			if err := os.MkdirAll(locked, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(root, "to"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(locked, "file.txt"), []byte("content"), 0o400); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(locked, 0o500); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(locked, 0o700)
			defer os.Chmod(filepath.Join(destination, "locked"), 0o700)
			before, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			if keepBoth {
				if err := os.Mkdir(filepath.Join(root, "to", "folder"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			transfer := service.NewTransfer("move", []string{"/Files/folder"}, "/Files/to")
			if keepBoth {
				var conflict *TransferConflict
				if err := transfer.Run(context.Background(), nil); !errors.As(err, &conflict) {
					t.Fatal(err)
				}
				if err := transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "keep_both"}); err != nil {
					t.Fatal(err)
				}
			}
			var progress TransferProgress
			if err := transfer.Run(context.Background(), func(p TransferProgress) { progress = p }); err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(destination)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("directory was not renamed: %v", err)
			}
			info, err := os.Stat(filepath.Join(destination, "locked"))
			if err != nil || info.Mode().Perm() != 0o500 {
				t.Fatalf("read-only directory mode changed: %v, %v", info, err)
			}
			data, err := os.ReadFile(filepath.Join(destination, "locked", "file.txt"))
			if err != nil || string(data) != "content" {
				t.Fatalf("moved content: %q, %v", data, err)
			}
			if _, err := os.Stat(source); !os.IsNotExist(err) {
				t.Fatalf("source remains: %v", err)
			}
			if progress.ItemsDone != 3 || progress.ItemsTotal != 3 || progress.BytesDone != 7 || progress.BytesTotal != 7 {
				t.Fatalf("progress=%#v", progress)
			}
		})
	}
}

func TestTransferChangedDestinationRequiresFreshReview(t *testing.T) {
	service, root := testService(t)
	os.Mkdir(filepath.Join(root, "to"), 0700)
	os.WriteFile(filepath.Join(root, "item.txt"), []byte("new"), 0600)
	target := filepath.Join(root, "to", "item.txt")
	os.WriteFile(target, []byte("old"), 0600)
	transfer := service.NewTransfer("move", []string{"/Files/item.txt"}, "/Files/to")
	var original, current *TransferConflict
	if err := transfer.Run(context.Background(), nil); !errors.As(err, &original) {
		t.Fatal(err)
	}
	if err := transfer.Decide(ConflictDecision{Revision: original.Revision, Choice: "replace", ApplyRemaining: true}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(target, []byte("changed destination"), 0600)
	if err := transfer.Run(context.Background(), nil); !errors.As(err, &current) || !current.Changed || current.Revision == original.Revision {
		t.Fatal(err, current)
	}
	data, _ := os.ReadFile(target)
	if string(data) != "changed destination" {
		t.Fatal("changed destination overwritten")
	}
	if err := transfer.Decide(ConflictDecision{Revision: current.Revision, Choice: "keep_both"}); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "item.txt")); !os.IsNotExist(err) {
		t.Fatal("move retained completed source", err)
	}
}

func TestMergeMovesOnlyCompletedChildrenAndRetainsSkippedSource(t *testing.T) {
	service, root := testService(t)
	os.MkdirAll(filepath.Join(root, "from", "folder"), 0700)
	os.MkdirAll(filepath.Join(root, "to", "folder"), 0700)
	for _, name := range []string{"conflict.txt", "other.txt"} {
		os.WriteFile(filepath.Join(root, "from", "folder", name), []byte("new"), 0600)
	}
	os.WriteFile(filepath.Join(root, "to", "folder", "conflict.txt"), []byte("old"), 0600)
	transfer := service.NewTransfer("move", []string{"/Files/from/folder"}, "/Files/to")
	var conflict *TransferConflict
	if err := transfer.Run(context.Background(), nil); !errors.As(err, &conflict) || conflict.Category != "folders" {
		t.Fatal(err)
	}
	transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "merge"})
	if err := transfer.Run(context.Background(), nil); !errors.As(err, &conflict) || conflict.Category != "files" {
		t.Fatal(err)
	}
	transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "skip", ApplyRemaining: true})
	if err := transfer.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "from", "folder", "conflict.txt")); err != nil {
		t.Fatal("skipped source lost", err)
	}
	if _, err := os.Stat(filepath.Join(root, "from", "folder", "other.txt")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "to", "folder", "other.txt")); err != nil || string(data) != "new" {
		t.Fatal(err, string(data))
	}
	if err := service.NewTransfer("copy", []string{"/Files/to/folder"}, "/Files/to").Run(context.Background(), nil); err == nil {
		t.Fatal("same item accepted")
	}
}

func TestRemovedDestinationInvalidatesPreviouslyApprovedReplacement(t *testing.T) {
	service, root := testService(t)
	if err := os.Mkdir(filepath.Join(root, "to"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "item"), []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "to", "item")
	if err := os.WriteFile(target, []byte("destination"), 0600); err != nil {
		t.Fatal(err)
	}
	transfer := service.NewTransfer("copy", []string{"/Files/item"}, "/Files/to")
	var conflict *TransferConflict
	if err := transfer.Run(context.Background(), nil); !errors.As(err, &conflict) {
		t.Fatal(err)
	}
	if err := transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "replace"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Run(context.Background(), nil); !errors.As(err, &conflict) || !conflict.Changed {
		t.Fatal(err, conflict)
	}
	if err := transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "replace"}); err == nil {
		t.Fatal("replacement allowed for missing destination")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := transfer.Run(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("cancelled transfer published a file", err)
	}
}

func TestCrossRootMoveDoesNotApplyFileReplacementToFolderMismatch(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()
	resolver, err := NewResolver([]Root{{Name: "From", Path: from}, {Name: "To", Path: to}})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(resolver, 1024)
	t.Cleanup(service.Close)
	for _, name := range []string{"a.txt", "b.txt", "folder"} {
		if err := os.WriteFile(filepath.Join(from, name), []byte("source"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(to, name), []byte("destination"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(to, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	transfer := service.NewTransfer("move", []string{"/From/a.txt", "/From/b.txt", "/From/folder"}, "/To")
	var conflict *TransferConflict
	if err := transfer.Run(context.Background(), nil); !errors.As(err, &conflict) {
		t.Fatal(err)
	}
	if err := transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "replace", ApplyRemaining: true}); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Run(context.Background(), nil); !errors.As(err, &conflict) || conflict.Category != "type_mismatch" {
		t.Fatal(err, conflict)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if data, err := os.ReadFile(filepath.Join(to, name)); err != nil || string(data) != "source" {
			t.Fatal(string(data), err)
		}
		if _, err := os.Stat(filepath.Join(from, name)); !os.IsNotExist(err) {
			t.Fatal("completed move retained source", err)
		}
	}
	if err := transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "replace"}); err == nil {
		t.Fatal("type mismatch accepted replacement")
	}
	if err := transfer.Decide(ConflictDecision{Revision: conflict.Revision, Choice: "keep_both"}); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(to, "folder (copy)")); err != nil || string(data) != "source" {
		t.Fatal(string(data), err)
	}
	if info, err := os.Stat(filepath.Join(to, "folder")); err != nil || !info.IsDir() {
		t.Fatal("existing folder changed", err)
	}
}
