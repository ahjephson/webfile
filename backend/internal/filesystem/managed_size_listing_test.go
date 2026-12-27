package filesystem

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"webfile/internal/foldersizecache"
	"webfile/internal/operations"
)

type blockedVerificationStore struct {
	ManagedSizeVerificationStore
	started chan struct{}
	release chan struct{}
}

type blockedFolderQueue struct {
	ManagedSizeQueueStore
	started chan struct{}
	release chan struct{}
}

func (q *blockedFolderQueue) SaveManagedSizeBatch(ctx context.Context, root string, batch foldersizecache.CheckBatch) error {
	close(q.started)
	select {
	case <-q.release:
		return q.ManagedSizeQueueStore.SaveManagedSizeBatch(ctx, root, batch)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *blockedVerificationStore) SaveFolderSizeVerification(ctx context.Context, root string, data []byte, replace bool, totals []foldersizecache.VerificationTotal, limit int) error {
	if data != nil {
		close(s.started)
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.ManagedSizeVerificationStore.SaveFolderSizeVerification(ctx, root, data, replace, totals, limit)
}

func managedListingFixture(t testing.TB, count int, backend string) (*Service, *operations.Manager) {
	t.Helper()
	disk, state := t.TempDir(), t.TempDir()
	for i := range count {
		if err := os.MkdirAll(filepath.Join(disk, "media", fmt.Sprint(i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	manager, err := operations.Open(filepath.Join(state, "tasks.db"), 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	policy, err := foldersizecache.DefaultOptions().Policy()
	if err != nil {
		t.Fatal(err)
	}
	cache := foldersizecache.New(policy)
	if backend != "memory" {
		policy.DirectSQLite = backend == "direct"
		cache, err = foldersizecache.OpenSQLite(t.Context(), filepath.Join(state, "sizes.db"), policy)
		if err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := NewResolver([]Root{{Name: "Files", Path: disk}})
	if err != nil {
		t.Fatal(err)
	}
	service := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{}, cache)
	t.Cleanup(service.Close)
	service.RestoreManagedSizes(ManagedSizeSettings{Enabled: true, Roots: []string{"/Files/media"}})
	service.managedSizes.permit = func(context.Context, int) error { return nil }
	return service, manager
}

func startBlockedVerification(t testing.TB, service *Service, store ManagedSizeVerificationStore) (*blockedVerificationStore, <-chan error) {
	t.Helper()
	blocked := &blockedVerificationStore{ManagedSizeVerificationStore: store, started: make(chan struct{}), release: make(chan struct{})}
	service.SetManagedSizeVerificationStore(blocked)
	return blocked, waitForManagedCheckpoint(t, service, blocked.started)
}

func waitForManagedCheckpoint(t testing.TB, service *Service, started <-chan struct{}) <-chan error {
	t.Helper()
	work := service.nextManagedSize(time.Now().Add(time.Hour))
	if work == nil {
		t.Fatal("expected verification to be due")
	}
	done := make(chan error, 1)
	go func() {
		_, err := service.RefreshManagedSizeBatch(t.Context(), work, "", func(ManagedSizeProgress) {}, func(ManagedSizeSettings) error { return nil })
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("verification ended without writing a checkpoint: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("verification did not reach the checkpoint")
	}
	return done
}

func BenchmarkListingDuringFolderQueueCheckpoint(b *testing.B) {
	for _, implementation := range []string{"tree-scan", "folder-queue"} {
		b.Run(implementation, func(b *testing.B) {
			durations := make([]time.Duration, 0, b.N)
			for range b.N {
				b.StopTimer()
				service, store := managedListingFixture(b, 1000, "direct")
				var release chan struct{}
				var done <-chan error
				if implementation == "folder-queue" {
					blocked := &blockedFolderQueue{ManagedSizeQueueStore: store, started: make(chan struct{}), release: make(chan struct{})}
					service.SetManagedSizeQueueStore(blocked)
					release, done = blocked.release, waitForManagedCheckpoint(b, service, blocked.started)
				} else {
					blocked, refresh := startBlockedVerification(b, service, store)
					release, done = blocked.release, refresh
				}
				b.StartTimer()
				start := time.Now()
				entries, err := service.List(b.Context(), "/Files/media")
				durations = append(durations, time.Since(start))
				b.StopTimer()
				close(release)
				if refreshErr := <-done; refreshErr != nil {
					b.Fatal(refreshErr)
				}
				if err != nil || len(entries) != 1000 {
					b.Fatalf("listing returned %d entries: %v", len(entries), err)
				}
			}
			slices.Sort(durations)
			b.ReportMetric(float64(durations[len(durations)/2].Microseconds()), "p50-us")
			b.ReportMetric(float64(durations[(len(durations)*95-1)/100].Microseconds()), "p95-us")
		})
	}
}

func BenchmarkListingDuringManagedRefresh(b *testing.B) {
	for _, backend := range []string{"memory", "preload", "direct"} {
		b.Run(backend, func(b *testing.B) {
			durations := make([]time.Duration, 0, b.N)
			for range b.N {
				b.StopTimer()
				service, store := managedListingFixture(b, 1000, backend)
				blocked, done := startBlockedVerification(b, service, store)
				timer := time.AfterFunc(25*time.Millisecond, func() { close(blocked.release) })
				b.StartTimer()
				start := time.Now()
				entries, err := service.List(b.Context(), "/Files/media")
				durations = append(durations, time.Since(start))
				b.StopTimer()
				if timer.Stop() {
					close(blocked.release)
				}
				if refreshErr := <-done; refreshErr != nil {
					b.Fatal(refreshErr)
				}
				if err != nil || len(entries) != 1000 {
					b.Fatalf("listing returned %d entries: %v", len(entries), err)
				}
			}
			slices.Sort(durations)
			b.ReportMetric(float64(durations[len(durations)/2].Microseconds()), "p50-us")
			b.ReportMetric(float64(durations[(len(durations)*95-1)/100].Microseconds()), "p95-us")
		})
	}
}

func TestListingContinuesWhileManagedCheckpointIsBlocked(t *testing.T) {
	for _, backend := range []string{"memory", "preload", "direct"} {
		t.Run(backend, func(t *testing.T) {
			service, store := managedListingFixture(t, 10, backend)
			blocked, refresh := startBlockedVerification(t, service, store)
			defer func() {
				close(blocked.release)
				if err := <-refresh; err != nil {
					t.Error(err)
				}
			}()
			listed := make(chan error, 1)
			go func() {
				entries, err := service.List(t.Context(), "/Files/media")
				if err == nil && (len(entries) != 10 || !entries[0].SizeManaged) {
					err = fmt.Errorf("expected 10 tracked folders, got %+v", entries)
				}
				listed <- err
			}()
			select {
			case err := <-listed:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Error("listing waited for the managed-size checkpoint")
			}
		})
	}
}
