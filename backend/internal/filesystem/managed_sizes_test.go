package filesystem

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/foldersizecache"
)

func TestManagedRefreshRepairsAChangedBranchAndRollsUpItsParents(t *testing.T) {
	for _, backend := range []string{"memory", "preload", "direct"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			write := func(name string, size int) {
				t.Helper()
				p := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(strings.Repeat("x", size)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("media/direct", 2)
			write("media/films/movie", 10)
			write("media/tv/season/episode", 3)
			write("outside/file", 40)
			policy := foldersizecache.Policy{MaxEntries: 200, FreshFor: time.Hour, RetainFor: 24 * time.Hour, DirectSQLite: backend == "direct"}
			cache := foldersizecache.New(policy)
			if backend != "memory" {
				var err error
				cache, err = foldersizecache.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "sizes.db"), policy)
				if err != nil {
					t.Fatal(err)
				}
			}
			resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
			if err != nil {
				t.Fatal(err)
			}
			service := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
			defer service.Close()
			save := func(ManagedSizeSettings) error { return nil }
			if err := service.SetManagedSizesEnabled(true, save); err != nil {
				t.Fatal(err)
			}
			details, err := service.CalculateFolderSizes(t.Context(), "/Files/media", "manual")
			if err != nil || details.Size != 15 {
				t.Fatalf("manual calculation: %+v, %v", details, err)
			}
			if err := service.EnrollManagedSize(details.Path, false, save); err != nil {
				t.Fatal(err)
			}
			before, err := service.ManagedSizeStatus(t.Context(), "/Files/media/films")
			if err != nil || before.Status != "up_to_date" || before.Size == nil || *before.Size != 10 {
				t.Fatalf("before: %+v, %v", before, err)
			}
			write("media/tv/season/episode", 5)
			service.InvalidateFolderSizes("/Files/media/tv/season/episode")
			var progress ManagedSizeProgress
			work := service.nextManagedSize(time.Now().Add(managedSizeDebounce + time.Second))
			if work == nil || work.full {
				t.Fatalf("expected a targeted refresh, got %+v", work)
			}
			if err := service.RefreshManagedSize(t.Context(), work, "refresh", func(value ManagedSizeProgress) {
				progress = value
			}); err != nil {
				t.Fatal(err)
			}
			service.FinishManagedSize(work, nil)
			if progress.Updated != 3 {
				t.Fatalf("updated %d directories, wanted changed directory and its two ancestors", progress.Updated)
			}
			after, err := service.ManagedSizeStatus(t.Context(), "/Files/media")
			if err != nil || after.Status != "up_to_date" || after.Size == nil || *after.Size != 17 {
				t.Fatalf("after: %+v, %v", after, err)
			}
			films, err := service.ManagedSizeStatus(t.Context(), "/Files/media/films")
			if err != nil || films.CalculatedAt == nil || !films.CalculatedAt.Equal(*before.CalculatedAt) {
				t.Fatalf("unaffected sibling was refreshed: %+v, %v", films, err)
			}
			outside, err := service.ManagedSizeStatus(t.Context(), "/Files/outside")
			if err != nil || outside.Status != "unmanaged" || outside.Size != nil {
				t.Fatalf("outside scope: %+v, %v", outside, err)
			}
			write("media/films/movie", 20)
			write("media/tv/season/episode", 7)
			service.InvalidateFolderSizes("/Files/media/tv/season/episode")
			work = service.nextManagedSize(time.Now().Add(policy.FreshFor + time.Second))
			if work == nil || !work.full {
				t.Fatalf("expected the age-based verification to be due, got %+v", work)
			}
			if err := service.RefreshManagedSize(t.Context(), work, "periodic", func(ManagedSizeProgress) {}); err != nil {
				t.Fatal(err)
			}
			service.FinishManagedSize(work, nil)
			verified, err := service.ManagedSizeStatus(t.Context(), "/Files/media")
			if err != nil || verified.Size == nil || *verified.Size != 29 {
				t.Fatalf("periodic verification missed an unobserved change: %+v, %v", verified, err)
			}
		})
	}
}

func TestManagedRefreshPublishesAChildBeforeFinishingTheRoot(t *testing.T) {
	root := t.TempDir()
	for _, child := range []string{"first", "second"} {
		if err := os.Mkdir(filepath.Join(root, child), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, child, "file"), []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(resolver, 1024)
	defer service.Close()
	service.RestoreManagedSizes(ManagedSizeSettings{Enabled: true, Roots: []string{"/Files"}})
	if work := service.nextManagedSize(time.Now()); work != nil {
		t.Fatal("restart should give foreground work the startup grace period")
	}
	work := service.nextManagedSize(time.Now().Add(managedSizeStartupDelay + time.Second))
	if work == nil || !work.full {
		t.Fatalf("restart did not queue a bounded rebuild: %+v", work)
	}
	var checked bool
	if err := service.RefreshManagedSize(t.Context(), work, "rebuild", func(progress ManagedSizeProgress) {
		if progress.Updated != 2 {
			return
		}
		parent, err := service.ManagedSizeStatus(context.Background(), "/Files")
		if err != nil || parent.Status != "waiting_for_subfolders" || parent.Size != nil {
			t.Errorf("parent advertised a complete size before its children finished: %+v, %v", parent, err)
		}
		for _, path := range []string{"/Files/first", "/Files/second"} {
			child, err := service.ManagedSizeStatus(context.Background(), path)
			if err == nil && child.Size != nil && *child.Size == 3 {
				checked = true
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	service.FinishManagedSize(work, nil)
	final, err := service.ManagedSizeStatus(t.Context(), "/Files")
	if !checked || err != nil || final.Size == nil || *final.Size != 6 {
		t.Fatalf("completed child checkpoint=%v, final=%+v, error=%v", checked, final, err)
	}
}
