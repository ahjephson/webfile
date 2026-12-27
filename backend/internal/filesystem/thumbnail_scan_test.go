package filesystem

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPausedThumbnailReleasesEncoderForAnotherJob(t *testing.T) {
	service := &Service{}
	q := &videoThumbnailQueue{
		workers: 1, ids: make(map[string]*videoThumbnailJob), jobs: make(map[string]*videoThumbnailJob),
		wake: make(chan struct{}, 1), settleWake: make(chan struct{}, 1), stop: make(chan struct{}),
	}
	service.videoQueue = q
	job := &videoThumbnailJob{view: VideoThumbnailJob{ID: "first", State: "queued", Cancellable: true}, done: make(chan struct{})}
	q.ids[job.view.ID] = job
	q.jobs[job.logicalKey] = job
	q.queued = append(q.queued, job)
	if active, _ := q.next(); active != job {
		t.Fatal("thumbnail did not start")
	}
	if view, ok := service.SetVideoThumbnailPaused(job.view.ID, true); !ok || !view.Paused || job.ctx.Err() == nil {
		t.Fatalf("encoder was not interrupted for pause: %+v", view)
	}
	q.finish(job, "cancelled", "", "")
	q.active--
	if job.view.State != "settling" || !job.view.Paused {
		t.Fatalf("thumbnail did not stay parked: %+v", job.view)
	}
	if jobs := service.VideoThumbnailJobs(); len(jobs) != 1 || jobs[0].ID != job.view.ID || !jobs[0].Paused {
		t.Fatalf("paused thumbnail disappeared from the jobs list: %+v", jobs)
	}
	other := &videoThumbnailJob{view: VideoThumbnailJob{ID: "next", State: "queued"}}
	q.queued = append(q.queued, other)
	if active, _ := q.next(); active != other {
		t.Fatal("paused thumbnail blocked another encode")
	}
	defer other.cancel()
	if view, ok := service.SetVideoThumbnailPaused(job.view.ID, false); !ok || view.Paused {
		t.Fatalf("could not resume thumbnail: %+v", view)
	}
	if next, _ := q.nextSettling(); next != job {
		t.Fatal("resumed thumbnail did not return to preparation")
	}
	job.cancel()
}

func TestResumedBackgroundThumbnailDoesNotBlockCurrentBackgroundJob(t *testing.T) {
	resumed := &videoThumbnailJob{view: VideoThumbnailJob{ID: "resumed", State: "settling"}, parkedBackground: true}
	current := &videoThumbnailJob{view: VideoThumbnailJob{ID: "current", State: "queued"}}
	q := &videoThumbnailQueue{
		workers: 1, background: current,
		settling: []*videoThumbnailJob{resumed}, queued: []*videoThumbnailJob{current},
	}
	if next, _ := q.nextSettling(); next != nil {
		t.Fatal("the resumed job tried to reclaim an occupied background slot")
	}
	if next, _ := q.next(); next != current {
		t.Fatal("the resumed job blocked the current background job")
	}
	current.cancel()
	q.active--
	q.clearBackgroundLocked(current)
	if next, _ := q.nextSettling(); next != resumed {
		t.Fatal("the resumed job did not reclaim the background slot")
	}
	resumed.cancel()
}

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

	const changedPath = "/Second/video.webm"
	absolute := filepath.Join(second, "video.webm")
	before, err := os.Stat(absolute)
	if err != nil {
		t.Fatal(err)
	}
	oldKey, err := service.videoThumbnailMetadataKey(absolute)
	if err != nil {
		t.Fatal(err)
	}
	// Updating bytes in place leaves the parent directory unchanged. Restore
	// the video mtime as well to verify that the cache key uses its change time.
	if err := os.WriteFile(absolute, []byte{3, 2, 1, 0}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(absolute, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	newKey, err := service.videoThumbnailMetadataKey(absolute)
	if err != nil || newKey == "" || newKey == oldKey {
		t.Fatalf("in-place update did not change the thumbnail key: %v", err)
	}
	service.scanVideoThumbnailRoots(ctx)
	if cached, err := service.thumbnailCache.(interface {
		Has(context.Context, string) (bool, error)
	}).Has(ctx, newKey); err != nil || !cached {
		t.Fatalf("sweep did not cache the in-place update to %s: %v", changedPath, err)
	}
}

func TestFolderThumbnailJobScansOnlyTheSelectedSubtree(t *testing.T) {
	if _, err := exec.LookPath("nice"); err != nil {
		t.Skip("nice is unavailable")
	}
	root := t.TempDir()
	for _, directory := range []string{"selected/child", "selected/excluded", "outside"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, directory, "clip.mp4"), []byte{0, 1, 2, 3}, 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := NewResolver([]Root{{Name: "Files", Path: root, ExcludedNames: []string{"excluded"}}})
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
	if err := os.WriteFile(probe, []byte("#!/bin/sh\nprintf '30\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(generator, []byte("#!/bin/sh\nnice\n"), 0700); err != nil {
		t.Fatal(err)
	}
	service.videoThumbnails = videoThumbnailGenerator{ffmpeg: generator, ffprobe: probe, threads: 2}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, expectedCreated := range []int64{1, 0} {
		var progress ThumbnailScanProgress
		if err := service.GenerateFolderThumbnails(ctx, "/Files/selected", "parent", func(value ThumbnailScanProgress) {
			progress = value
		}); err != nil || progress.Checked != 1 || progress.Created != expectedCreated || progress.Failed != 0 {
			t.Fatalf("progress=%+v, err=%v", progress, err)
		}
	}
	if service.ThumbnailSettings().ScanVideoThumbnails {
		t.Fatal("the selected-folder scan enabled automatic discovery")
	}
	for _, job := range service.VideoThumbnailJobs() {
		if job.Path != "/Files/selected/child/clip.mp4" || job.ScanParent != "parent" {
			t.Errorf("unexpected thumbnail job: %+v", job)
		}
	}
}

func TestThumbnailDiscoveryReportsBeforeScanCompletes(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged scanner")
	}
	root := t.TempDir()
	blocked := filepath.Join(root, "blocked")
	if err := os.Mkdir(blocked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(blocked, 0700)
	resolver, err := NewResolver([]Root{{Name: "Files", Path: root}})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(resolver, 1024)
	defer service.Close()
	service.thumbnailScanBatch = 1
	calls := 0
	nextBatch := make(chan struct{})
	service.thumbnailScanPermit = func(ctx context.Context, _ int) error {
		calls++
		// Grant the root open, its first entry, and the blocked child open.
		// Hold the next batch so the same root cannot finish before the assertion.
		if calls <= 3 {
			return nil
		}
		close(nextBatch)
		<-ctx.Done()
		return ctx.Err()
	}
	recorded := make(chan VideoThumbnailJob, 1)
	service.SetVideoThumbnailFailureRecorder(func(job VideoThumbnailJob) error {
		recorded <- job
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.scanVideoThumbnailRoots(ctx)
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-nextBatch:
	case <-ctx.Done():
		t.Fatal("discovery did not reach the next batch")
	}
	select {
	case job := <-recorded:
		if job.FailurePhase != "discovering" || job.Path != "/Files" ||
			!strings.Contains(job.Diagnostic, "/Files/blocked") || !strings.Contains(job.Diagnostic, "permission denied") ||
			strings.Contains(job.Diagnostic, root) {
			t.Fatalf("unexpected saved failure: %+v", job)
		}
	default:
		t.Fatal("the failure was not saved while discovery was still running")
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

func TestThumbnailSuspensionPreemptsRunningBackgroundAndLetsForegroundStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	running := &videoThumbnailJob{ctx: ctx, cancel: cancel, view: VideoThumbnailJob{Cancellable: true}}
	queue := &videoThumbnailQueue{workers: 1, background: running, backgroundChanged: make(chan struct{})}
	service := &Service{videoQueue: queue}
	service.SetBackgroundThumbnailsSuspended(true)
	if ctx.Err() == nil || !running.preempted {
		t.Fatal("running background encoder was not interrupted for retry")
	}
	queued := &videoThumbnailJob{}
	queue.background = queued
	queue.queued = []*videoThumbnailJob{queued}
	if job, _ := queue.next(); job != nil {
		t.Fatal("background encoder started while suspended")
	}
	foreground := &videoThumbnailJob{}
	queue.queued = []*videoThumbnailJob{foreground, queued}
	if job, _ := queue.next(); job != foreground {
		t.Fatal("suspension prevented a foreground request from starting")
	}
	foreground.cancel()
	queue.active--
	service.SetBackgroundThumbnailsSuspended(false)
	if job, _ := queue.next(); job != queued {
		t.Fatal("background work did not resume")
	}
	queued.cancel()
}

func TestForegroundCanPromoteSuspendedBackgroundThumbnail(t *testing.T) {
	source := thumbnailSource{virtualPath: "/Files/movie.mp4", key: "movie"}
	key := videoThumbnailLogicalKey(source)
	queued := &videoThumbnailJob{source: source, logicalKey: key, view: VideoThumbnailJob{State: "queued"}}
	q := &videoThumbnailQueue{workers: 1, maxQueued: 1, background: queued, backgroundSuspended: true,
		queued: []*videoThumbnailJob{queued}, jobs: map[string]*videoThumbnailJob{key: queued}, wake: make(chan struct{}, 1)}
	if jobs := q.scheduleBatch([]thumbnailSource{source}); len(jobs) != 1 {
		t.Fatal("foreground request did not join the suspended thumbnail")
	}
	select {
	case <-q.wake:
	default:
		t.Fatal("promoted work did not wake the worker")
	}
	if job, _ := q.next(); job != queued {
		t.Fatal("promoted thumbnail remained suspended")
	}
	queued.cancel()
}

func TestCancelSuspendingThumbnailClearsItsRetry(t *testing.T) {
	for _, suspendFirst := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		job := &videoThumbnailJob{ctx: ctx, cancel: cancel, view: VideoThumbnailJob{ID: "video", State: "generating", Cancellable: true}}
		queue := &videoThumbnailQueue{background: job, backgroundChanged: make(chan struct{}), ids: map[string]*videoThumbnailJob{"video": job}}
		service := &Service{videoQueue: queue}
		if suspendFirst {
			service.SetBackgroundThumbnailsSuspended(true)
			if !job.preempted || ctx.Err() == nil {
				t.Fatal("expected the in-flight attempt to be scheduled for retry")
			}
		}
		if !service.CancelVideoThumbnailJob("video") {
			t.Fatal("could not cancel the in-flight thumbnail")
		}
		if !suspendFirst {
			service.SetBackgroundThumbnailsSuspended(true)
		}
		if job.preempted {
			t.Fatal("explicit cancellation left the background thumbnail scheduled for retry")
		}
		cancel()
	}
}

func TestForegroundThumbnailPreemptsRunningSweepInSingleSlot(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	now := time.Now()
	background := &videoThumbnailJob{ctx: ctx, cancel: cancel, done: make(chan struct{}), view: VideoThumbnailJob{StartedAt: &now, Cancellable: true}}
	queue := &videoThumbnailQueue{
		workers: 1, maxQueued: 1, active: 1, background: background,
		jobs: make(map[string]*videoThumbnailJob), ids: make(map[string]*videoThumbnailJob),
	}
	jobs := queue.scheduleBatch([]thumbnailSource{{virtualPath: "/Files/foreground.mp4", key: "foreground"}})
	if len(jobs) != 1 || ctx.Err() == nil || !background.preempted {
		t.Fatalf("foreground=%+v, cancelled=%v, preempted=%v", jobs, ctx.Err(), background.preempted)
	}
}

func TestForegroundRequestSurvivesPreemptedThumbnail(t *testing.T) {
	source := thumbnailSource{virtualPath: "/Files/video.mp4", key: "matching video"}
	ctx, cancel := context.WithCancel(t.Context())
	key := videoThumbnailLogicalKey(source)
	job := &videoThumbnailJob{source: source, logicalKey: key, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), preempted: true, view: VideoThumbnailJob{State: "generating", Cancellable: true}}
	queue := &videoThumbnailQueue{workers: 1, maxQueued: 1, active: 1, background: job,
		jobs: map[string]*videoThumbnailJob{key: job}}
	cancel()
	if jobs := queue.scheduleBatch([]thumbnailSource{source}); len(jobs) != 1 || !job.promoteOnFinish {
		t.Fatalf("foreground did not join the preempted job: %+v", jobs)
	}
	queue.finish(job, "cancelled", "cancelled", source.key)
	if queue.background != nil || len(queue.settling) != 1 || queue.settling[0] != job || queue.jobs[key] != job {
		t.Fatal("foreground request was lost when the cancelled attempt finished")
	}
	select {
	case <-job.done:
		t.Fatal("foreground request completed before its retry ran")
	default:
	}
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

func TestUploadedVideoQueuesWhileSweepWaitsForBudget(t *testing.T) {
	if _, err := exec.LookPath("nice"); err != nil {
		t.Skip("nice is unavailable")
	}
	service, _ := testService(t)
	q := service.videoQueue
	q.mu.Lock()
	q.settleDelay = time.Hour
	q.mu.Unlock()
	sweepWaiting := make(chan struct{})
	var once sync.Once
	service.thumbnailScanPermit = func(ctx context.Context, _ int) error {
		once.Do(func() { close(sweepWaiting) })
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	video := "\x00\x01\x02\x03"
	if _, err := service.Upload(ctx, "/Files", "disabled.mp4", strings.NewReader(video)); err != nil {
		t.Fatal(err)
	}
	settings := service.ThumbnailSettings()
	settings.ScanVideoThumbnails = true
	if err := service.ConfigureThumbnails(settings); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sweepWaiting:
	case <-ctx.Done():
		t.Fatal("sweep did not request a permit")
	}
	if _, err := service.Upload(ctx, "/Files", "uploaded.mp4", strings.NewReader(video)); err != nil {
		t.Fatal(err)
	}
	source := thumbnailSource{virtualPath: "/Files/uploaded.mp4", width: gridThumbnailSize, height: gridThumbnailSize}
	disabled := thumbnailSource{virtualPath: "/Files/disabled.mp4", width: gridThumbnailSize, height: gridThumbnailSize}
	for {
		q.mu.Lock()
		job := q.jobs[videoThumbnailLogicalKey(source)]
		disabledJob := q.jobs[videoThumbnailLogicalKey(disabled)]
		q.mu.Unlock()
		if disabledJob != nil {
			t.Fatal("upload queued thumbnail work before the user opted in")
		}
		if job != nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("uploaded video did not enter the queue without a sweep permit")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
