//go:build linux

package filesystem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"webfile/internal/taskcontrol"

	"golang.org/x/sys/unix"
)

func TestRecursiveDeleteStopsWhenConfiguredRootIsReplaced(t *testing.T) {
	for _, name := range []string{"running", "paused"} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			root, retired := filepath.Join(parent, "active"), filepath.Join(parent, "retired")
			if err := os.MkdirAll(filepath.Join(root, "tree"), 0o700); err != nil {
				t.Fatal(err)
			}
			for i := range 4 {
				if err := os.WriteFile(filepath.Join(root, "tree", fmt.Sprint(i)), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			service := NewService(resolver, 1024)
			defer service.Close()
			replace := func() {
				if err := os.Rename(root, retired); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(root, "tree"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "tree", "replacement"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			control := taskcontrol.New()
			ctx := taskcontrol.With(context.Background(), control)
			ctx = taskcontrol.OnPark(ctx, func() {
				replace()
				if err := control.SetPaused(false); err != nil {
					t.Fatal(err)
				}
			})
			var removed int64
			err = service.DeleteWithProgress(ctx, "/Files/tree", func(count int64) {
				removed = count
				if count != 1 {
					return
				}
				if name == "running" {
					replace()
				} else if err := control.SetPaused(true); err != nil {
					t.Fatal(err)
				}
			})
			if !errors.Is(err, unix.ESTALE) || removed != 1 {
				t.Fatalf("removed %d entries, err=%v; want 1 and a stale root error", removed, err)
			}
			if entries, err := os.ReadDir(filepath.Join(retired, "tree")); err != nil || len(entries) != 3 {
				t.Fatalf("retired tree changed after replacement: %v, %v", entries, err)
			}
			if _, err := os.Stat(filepath.Join(root, "tree", "replacement")); err != nil {
				t.Fatalf("replacement tree changed: %v", err)
			}
		})
	}
}

func TestRecursiveDeleteLeavesReplacementSubdirectoryIntact(t *testing.T) {
	for _, entries := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d original entries", entries), func(t *testing.T) {
			service, root := testService(t)
			tree, retired := filepath.Join(root, "tree"), filepath.Join(root, "retired")
			if err := os.Mkdir(tree, 0o700); err != nil {
				t.Fatal(err)
			}
			for i := range entries {
				if err := os.WriteFile(filepath.Join(tree, fmt.Sprint(i)), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var removed int64
			err := service.DeleteWithProgress(context.Background(), "/Files/tree", func(count int64) {
				removed = count
				if count != 1 {
					return
				}
				if err := os.Rename(tree, retired); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(tree, 0o700); err != nil {
					t.Fatal(err)
				}
			})
			if !errors.Is(err, unix.ESTALE) || removed != 1 {
				t.Fatalf("removed %d entries, err=%v; want 1 and a stale directory error", removed, err)
			}
			if remaining, err := os.ReadDir(retired); err != nil || len(remaining) != entries-1 {
				t.Fatalf("retired directory changed: %v, %v", remaining, err)
			}
			if _, err := os.Stat(tree); err != nil {
				t.Fatalf("replacement directory disappeared: %v", err)
			}
		})
	}
}

func TestDeleteStreamsAllChildrenAndDoesNotFollowLinks(t *testing.T) {
	service, root := testService(t)
	for _, directory := range []string{"tree/a", "tree/b"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < 600; index++ {
		directory := "a"
		if index%2 == 0 {
			directory = "b"
		}
		if err := os.WriteFile(filepath.Join(root, "tree", directory, fmt.Sprint(index)), []byte("delete without reading"), 0); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "tree", "link")); err != nil {
		t.Fatal(err)
	}
	if count, err := service.CountDeleteEntries(context.Background(), "/Files/tree"); err != nil || count != 604 {
		t.Fatalf("count before delete: %d %v, want 604", count, err)
	}
	var previous int64 = -1
	err := service.DeleteWithProgress(context.Background(), "/Files/tree", func(deleted int64) {
		if deleted != previous+1 {
			t.Errorf("non-monotonic deletion count: %d after %d", deleted, previous)
		}
		previous = deleted
	})
	if err != nil {
		t.Fatal(err)
	}
	if previous != 604 {
		t.Fatalf("removed %d entries, want 604", previous)
	}
	if _, err := os.Stat(filepath.Join(root, "tree")); !os.IsNotExist(err) {
		t.Fatalf("tree remains: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(outside, "keep.txt")); err != nil || string(data) != "outside" {
		t.Fatalf("followed outside link: %q %v", data, err)
	}
}

func TestRecursiveDeleteProtectsExcludedDescendants(t *testing.T) {
	disk := t.TempDir()
	for _, dir := range []string{"tree/private", "late"} {
		if err := os.MkdirAll(filepath.Join(disk, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"tree/private/keep", "tree/visible"} {
		if err := os.WriteFile(filepath.Join(disk, name), []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := NewResolver([]Root{{Name: "Files", Path: disk, ExcludedPaths: []string{"tree/private", "late/protected"}}})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(resolver, 1024)
	defer service.Close()
	if _, err := service.CountDeleteEntries(t.Context(), "/Files/tree"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("delete preflight accepted a protected tree: %v", err)
	}
	if err := service.DeleteWithProgress(t.Context(), "/Files/tree", nil); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("recursive delete accepted a protected tree: %v", err)
	}
	err = service.DeleteWithProgress(t.Context(), "/Files/late", func(deleted int64) {
		if deleted == 0 {
			if err := os.WriteFile(filepath.Join(disk, "late/protected"), []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("delete missed a protected path created after preflight: %v", err)
	}
	for _, name := range []string{"tree/private/keep", "tree/visible", "late/protected"} {
		if data, err := os.ReadFile(filepath.Join(disk, name)); err != nil || string(data) != "keep" {
			t.Errorf("%s was changed: %q, %v", name, data, err)
		}
	}
}

func TestDeleteCancellationStopsWithinLargeFolderAndCanResume(t *testing.T) {
	service, root := testService(t)
	tree := filepath.Join(root, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 1000; index++ {
		if err := os.WriteFile(filepath.Join(tree, fmt.Sprint(index)), []byte("keep until deleted"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var removed int64
	err := service.DeleteWithProgress(ctx, "/Files/tree", func(count int64) {
		removed = count
		if count == 5 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || removed != 5 {
		t.Fatalf("cancellation result: %d %v", removed, err)
	}
	entries, err := os.ReadDir(tree)
	if err != nil || len(entries) != 995 {
		t.Fatalf("cancellation removed extra entries: %d %v", len(entries), err)
	}
	if err := service.DeleteWithProgress(context.Background(), "/Files/tree", func(count int64) { removed = count }); err != nil {
		t.Fatal(err)
	}
	if removed != 996 {
		t.Fatalf("resume removed %d entries, want 996", removed)
	}
}

func TestDeleteCancelledBeforeStartDoesNotChangeSource(t *testing.T) {
	service, root := testService(t)
	file := filepath.Join(root, "keep.txt")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.CountDeleteEntries(ctx, "/Files/keep.txt"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := service.DeleteWithProgress(ctx, "/Files/keep.txt", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
		t.Fatalf("cancelled delete changed source: %q %v", data, err)
	}
}

type cancelDeleteCountContext struct {
	context.Context
	checks int
	cancel context.CancelFunc
}

func (c *cancelDeleteCountContext) Err() error {
	c.checks++
	if c.checks >= 20 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestDeleteCountCanCancelDuringEnumerationWithoutRemovingEntries(t *testing.T) {
	service, root := testService(t)
	tree := filepath.Join(root, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 300; index++ {
		if err := os.WriteFile(filepath.Join(tree, fmt.Sprint(index)), nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &cancelDeleteCountContext{Context: base, cancel: cancel}
	if _, err := service.CountDeleteEntries(ctx, "/Files/tree"); !errors.Is(err, context.Canceled) {
		t.Fatalf("count cancellation: %v", err)
	}
	entries, err := os.ReadDir(tree)
	if err != nil || len(entries) != 300 {
		t.Fatalf("count changed source: %d entries, %v", len(entries), err)
	}
}

func TestDeleteCountFilesLinksEmptyDirectoriesAndRootRejection(t *testing.T) {
	service, root := testService(t)
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"empty", "file", "link"} {
		if count, err := service.CountDeleteEntries(context.Background(), "/Files/"+name); err != nil || count != 1 {
			t.Fatalf("count %s: %d %v", name, count, err)
		}
	}
	if _, err := service.CountDeleteEntries(context.Background(), "/Files"); err == nil {
		t.Fatal("configured root accepted")
	}
}
