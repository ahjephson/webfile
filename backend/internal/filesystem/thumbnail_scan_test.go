package filesystem

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestBackgroundVideoThumbnailScan(t *testing.T) {
	if _, err := exec.LookPath("nice"); err != nil {
		t.Skip("nice is unavailable")
	}
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{"nested", "excluded", "ignored"} {
		if err := os.Mkdir(filepath.Join(first, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{
		filepath.Join(first, "nested", "video.MP4"),
		filepath.Join(first, "excluded", "video.mp4"),
		filepath.Join(first, "ignored", "video.mp4"),
		filepath.Join(second, "video.webm"),
	} {
		if err := os.WriteFile(path, []byte{0, 1, 2, 3}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("nested", filepath.Join(first, "link")); err != nil {
		t.Fatal(err)
	}
	resolver, err := NewResolver([]Root{
		{Name: "First", Path: first, ExcludedPaths: []string{"/excluded"}, ExcludedNames: []string{"ignored"}},
		{Name: "Second", Path: second},
	})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(resolver, 1024)
	defer service.Close()
	service.videoQueue.mu.Lock()
	service.videoQueue.settleDelay = 0
	service.videoQueue.mu.Unlock()
	tools := t.TempDir()
	probe, generator := filepath.Join(tools, "ffprobe"), filepath.Join(tools, "ffmpeg")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\nprintf '30\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(generator, []byte("#!/bin/sh\nnice\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	service.videoThumbnails = videoThumbnailGenerator{ffmpeg: generator, ffprobe: probe, threads: 2}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	settings := service.ThumbnailSettings()
	if settings.ScanVideoThumbnails {
		t.Fatal("background scanning should be off by default")
	}
	settings.ScanVideoThumbnails = true
	if err := service.ConfigureThumbnails(settings); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/First/nested/video.MP4", "/Second/video.webm"} {
		source, file, err := service.inspectThumbnailSource(ctx, path, gridThumbnailSize, gridThumbnailSize)
		if err != nil {
			t.Fatal(err)
		}
		_ = file.Close()
		for {
			thumbnail, found, err := service.cachedThumbnail(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			if found {
				if strings.TrimSpace(string(thumbnail.Data)) != "19" {
					t.Fatalf("%s did not generate at niceness 19: %q", path, thumbnail.Data)
				}
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("scan did not cache %s: %v", path, ctx.Err())
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	for _, job := range service.VideoThumbnailJobs() {
		if job.Path != "/First/nested/video.MP4" && job.Path != "/Second/video.webm" {
			t.Errorf("scan queued an excluded or linked entry: %s", job.Path)
		}
	}
	settings.ScanVideoThumbnails = false
	if err := service.ConfigureThumbnails(settings); err != nil {
		t.Fatal(err)
	}
	select {
	case <-service.thumbnailScanDone:
	case <-ctx.Done():
		t.Fatal("scan did not stop when disabled")
	}
}

func TestBackgroundThumbnailYieldsToForeground(t *testing.T) {
	background := &videoThumbnailJob{}
	foreground := &videoThumbnailJob{}
	queue := &videoThumbnailQueue{
		workers: 1, maxQueued: 1, background: background,
		queued: []*videoThumbnailJob{background},
	}
	if queue.foregroundQueueFullLocked() {
		t.Fatal("background thumbnail used the foreground queue slot")
	}
	queue.settling = []*videoThumbnailJob{foreground}
	if job, _ := queue.next(); job != nil {
		t.Fatal("background thumbnail started while foreground work was settling")
	}
	queue.settling = nil
	queue.queued = []*videoThumbnailJob{foreground, background}
	job, _ := queue.next()
	if job != foreground {
		t.Fatal("foreground thumbnail did not start first")
	}
	defer job.cancel()
}

func TestBackgroundScanSkipsReadingCachedVideo(t *testing.T) {
	service, root, cache := indexedService(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	absolute := filepath.Join(root, "cached.mp4")
	if err := os.WriteFile(absolute, []byte{0, 1, 2, 3}, 0o600); err != nil {
		t.Fatal(err)
	}
	source, file, err := service.inspectThumbnailSource(ctx, "/Files/cached.mp4", gridThumbnailSize, gridThumbnailSize)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	if _, err := service.storeThumbnail(ctx, source, []byte("cached sprite")); err != nil {
		t.Fatal(err)
	}
	gets, locations := cache.gets.Load(), cache.locationCalls.Load()
	watcher, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(watcher)
	if _, err := unix.InotifyAddWatch(watcher, absolute, unix.IN_OPEN|unix.IN_ACCESS); err != nil {
		t.Fatal(err)
	}

	service.scanVideoThumbnailRoots(ctx)

	if cache.gets.Load() != gets || cache.locationCalls.Load() != locations {
		t.Fatal("scan loaded or relinked a cached thumbnail")
	}
	var events [4096]byte
	if n, err := unix.Read(watcher, events[:]); !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("scan opened or read the cached video: events=%d err=%v", n, err)
	}
	if jobs := service.VideoThumbnailJobs(); len(jobs) != 0 {
		t.Fatalf("scan queued an already cached video: %#v", jobs)
	}
}
