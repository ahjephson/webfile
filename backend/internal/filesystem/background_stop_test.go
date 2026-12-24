package filesystem

import (
	"errors"
	"path/filepath"
	"testing"

	"webfile/internal/foldersizecache"
)

func TestStopBackgroundWorkCancelsQueuedThumbnailsAndRetainsCache(t *testing.T) {
	root := t.TempDir()
	resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
	if err != nil {
		t.Fatal(err)
	}
	cache, err := foldersizecache.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "sizes.db"), foldersizecache.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	service := NewServiceWithOptions(resolver, 1024, ThumbnailOptions{VideosDisabled: true}, cache)
	defer service.Close()
	queue := service.videoQueue
	job := &videoThumbnailJob{done: make(chan struct{}), view: VideoThumbnailJob{ID: "queued", Path: "/Files/movie.mp4", State: "queued", Cancellable: true}}
	queue.mu.Lock()
	queue.ids[job.view.ID] = job
	queue.queued = append(queue.queued, job)
	queue.mu.Unlock()

	service.StopBackgroundWork()
	select {
	case <-job.done:
		if job.view.State != "cancelled" {
			t.Fatalf("unexpected thumbnail state: %s", job.view.State)
		}
	default:
		t.Fatal("shutdown left a queued thumbnail pending")
	}
	service.videoQueue.cancelPath(t.Context(), "/Files/movie.mp4")
	if err := service.ConfigureThumbnails(service.ThumbnailSettings()); !errors.Is(err, ErrThumbnailsDisabled) {
		t.Fatalf("an in-flight request could reconfigure thumbnails: %v", err)
	}
	if err := cache.Persist(t.Context(), []foldersizecache.Update{{Path: root}}); err != nil {
		t.Fatalf("background shutdown closed the transfer's folder-size cache: %v", err)
	}
}
