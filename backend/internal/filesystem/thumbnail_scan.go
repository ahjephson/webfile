package filesystem

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"webfile/internal/clienterror"
	"webfile/internal/taskcontrol"
	"webfile/internal/thumbnailcache"
)

const thumbnailScanIdlePoll = 250 * time.Millisecond
const gridThumbnailSize = 320

// configureThumbnailScan is called with thumbnailSettingsMu held.
func (s *Service) configureThumbnailScan(enabled bool) {
	if !enabled || s.thumbnailScanClosed {
		if s.thumbnailScanCancel != nil {
			s.thumbnailScanCancel()
			s.thumbnailScanCancel = nil
			s.thumbnailChanges = nil
		}
		return
	}
	if s.thumbnailScanCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	previous := s.thumbnailScanDone
	done := make(chan struct{})
	s.thumbnailScanCancel, s.thumbnailScanDone = cancel, done
	changes := make(chan thumbnailChange, 10000)
	s.thumbnailChanges = changes
	go func() {
		defer close(done)
		if previous != nil {
			<-previous
		}
		changesDone := make(chan struct{})
		go func() {
			defer close(changesDone)
			s.runThumbnailChanges(ctx, changes)
		}()
		s.runThumbnailScan(ctx)
		<-changesDone
	}()
}

func (s *Service) runThumbnailScan(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.videoQueue.waitForBackgroundResume(ctx); err != nil {
			return
		}
		started := time.Now()
		if _, err := exec.LookPath("nice"); err == nil {
			s.scanVideoThumbnailRoots(ctx)
		} else {
			slog.Warn("background video thumbnails require nice", "err", err)
			s.videoQueue.reportDiscoveryFailure("/", "The nice executable is unavailable. The background scan could not start.")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(started.Add(s.thumbnailScanInterval))):
		}
	}
}

func (s *Service) scanVideoThumbnailRoots(ctx context.Context) {
	walk := thumbnailWalk{service: s, beforeGrant: s.videoQueue.waitForScanIdle, visit: s.scanVideoThumbnail}
	for _, root := range s.resolver.Roots() {
		virtual := CleanVirtual(root.Name)
		walk.onIssue = s.firstThumbnailDiscoveryFailure(ctx, virtual)
		err := walk.directory(ctx, root, makeNameSet(root.ExcludedNames), virtual, root.Path)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("background video thumbnail scan failed", "root", root.Name, "err", err)
			walk.onIssue(virtual, err)
		}
	}
}

// Record one failure per root and sweep as soon as it is observed.
func (s *Service) firstThumbnailDiscoveryFailure(ctx context.Context, root string) func(string, error) {
	reported := false
	return func(virtual string, err error) {
		if reported || ctx.Err() != nil {
			return
		}
		reported = true
		reason := clienterror.Diagnostic(err)
		if reason == "" {
			reason = "Could not check this item for video thumbnails."
		}
		s.videoQueue.reportDiscoveryFailure(root, fmt.Sprintf("%q: %s", virtual, reason))
	}
}

type thumbnailWalk struct {
	service     *Service
	credits     int
	beforeGrant func(context.Context) error
	visit       func(context.Context, string, string) error
	onIssue     func(string, error)
	required    string
}

func (walk *thumbnailWalk) grant(ctx context.Context) error {
	if err := taskcontrol.Wait(ctx); err != nil {
		return err
	}
	if err := walk.service.videoQueue.waitForBackgroundResume(ctx); err != nil {
		return err
	}
	if walk.credits > 0 {
		return nil
	}
	if walk.beforeGrant != nil {
		if err := walk.beforeGrant(ctx); err != nil {
			return err
		}
	}
	batch := walk.service.thumbnailScanBatch
	if err := walk.service.thumbnailScanPermit(ctx, batch); err != nil {
		return err
	}
	if err := walk.service.videoQueue.waitForBackgroundResume(ctx); err != nil {
		return err
	}
	walk.credits = batch
	return nil
}

func (walk *thumbnailWalk) directory(ctx context.Context, root Root, excluded map[string]struct{}, virtual, absolute string) error {
	if err := walk.grant(ctx); err != nil {
		return err
	}
	walk.credits--
	dir, err := walk.service.resolver.disk.OpenFile(absolute, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		if walk.onIssue != nil && (virtual == CleanVirtual(root.Name) || virtual == walk.required || !errors.Is(err, os.ErrNotExist)) {
			walk.onIssue(virtual, err)
		}
		return nil
	}
	defer dir.Close()
	for {
		if err := walk.grant(ctx); err != nil {
			return err
		}
		entries, readErr := dir.ReadDir(walk.credits)
		walk.credits -= len(entries)
		for _, entry := range entries {
			if err := taskcontrol.Wait(ctx); err != nil {
				return err
			}
			name := entry.Name()
			child := filepath.Join(absolute, name)
			if _, skip := excluded[name]; skip || strings.HasPrefix(name, ".webfile-") || len(root.ExcludedPaths) > 0 && isExcludedPath(root, child) {
				continue
			}
			if entry.IsDir() {
				if err := walk.directory(ctx, root, excluded, VirtualJoin(virtual, name), child); err != nil {
					return err
				}
			} else if entry.Type().IsRegular() && isGridVideo(name) {
				childVirtual := VirtualJoin(virtual, name)
				if err := walk.visit(ctx, childVirtual, child); err != nil {
					if ctx.Err() != nil || walk.onIssue == nil {
						return err
					}
					walk.onIssue(childVirtual, err)
				}
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				slog.Debug("could not list directory for video thumbnails", "err", readErr)
				if walk.onIssue != nil {
					walk.onIssue(virtual, readErr)
				}
			}
			return nil
		}
	}
}

// Match the video extensions shown as thumbnails in the browser's grid.
func isGridVideo(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".m4v", ".mov", ".mp4", ".ogv", ".webm":
		return true
	}
	return false
}

func (s *Service) scanVideoThumbnail(ctx context.Context, path, absolute string) error {
	return s.scanVideoThumbnailForJob(ctx, path, absolute, "", nil)
}

type ThumbnailScanProgress struct {
	Checked, Created, Failed int64
	Path, Diagnostic         string
}

func (s *Service) BackgroundFolder(path string) (Root, string, error) {
	var root Root
	var absolute string
	var err error
	if IsConfiguredRootPath(path) {
		root, absolute, err = s.resolver.ResolveExisting(path)
	} else {
		root, absolute, err = s.resolver.ResolveEntry(path)
	}
	if err != nil {
		return Root{}, "", err
	}
	_, relative, err := SplitVirtual(path)
	if err != nil {
		return Root{}, "", err
	}
	excluded := makeNameSet(root.ExcludedNames)
	for name := range strings.SplitSeq(relative, "/") {
		if skipFolderSizeEntry(root, excluded, name, absolute) {
			return Root{}, "", os.ErrNotExist
		}
	}
	info, err := s.resolver.disk.Lstat(absolute)
	if err != nil {
		return Root{}, "", err
	}
	if !info.IsDir() {
		return Root{}, "", unix.ENOTDIR
	}
	return root, absolute, nil
}

func (s *Service) GenerateFolderThumbnails(ctx context.Context, path, id string, report func(ThumbnailScanProgress)) error {
	root, absolute, err := s.BackgroundFolder(path)
	if err != nil {
		return err
	}
	if !s.ThumbnailSettings().VideosEnabled {
		return clienterror.WithDiagnostic(clienterror.New("video thumbnails disabled", clienterror.ThumbnailDiscovery), "Video thumbnail generation is disabled in Settings.")
	}
	if _, err := exec.LookPath("nice"); err != nil {
		return clienterror.WithDiagnostic(clienterror.Wrap(err, clienterror.ThumbnailToolUnavailable), "The nice executable is required for background thumbnail generation.")
	}
	var progress ThumbnailScanProgress
	issue := func(path string, err error) {
		progress.Failed++
		progress.Path, progress.Diagnostic = path, clienterror.Diagnostic(err)
		report(progress)
		progress.Path, progress.Diagnostic = "", ""
	}
	walk := thumbnailWalk{service: s, beforeGrant: s.videoQueue.waitForScanIdle, onIssue: issue, required: path}
	walk.visit = func(ctx context.Context, path, absolute string) error {
		progress.Checked++
		err := s.scanVideoThumbnailForJob(ctx, path, absolute, id, func(job VideoThumbnailJob) {
			switch job.State {
			case "ready":
				progress.Created++
			case "failed":
				issue(path, clienterror.WithDiagnostic(errors.New(job.Error), job.Diagnostic))
			}
		})
		report(progress)
		return err
	}
	if err := walk.directory(ctx, root, makeNameSet(root.ExcludedNames), path, absolute); err != nil {
		return err
	}
	report(progress)
	if progress.Failed != 0 {
		detail := "One file or folder could not be processed."
		if progress.Failed > 1 {
			detail = fmt.Sprintf("%d files or folders could not be processed.", progress.Failed)
		}
		return clienterror.WithDiagnostic(clienterror.New("thumbnail scan had failures", clienterror.ThumbnailScanFailed), detail)
	}
	return ctx.Err()
}

func (s *Service) scanVideoThumbnailForJob(ctx context.Context, path, absolute, parent string, finished func(VideoThumbnailJob)) error {
	q := s.videoQueue
	if err := q.waitForScanIdle(ctx); err != nil {
		return err
	}
	source, missing, err := s.inspectUncachedVideo(ctx, path, absolute)
	if err != nil {
		return err
	}
	if !missing {
		return ctx.Err()
	}
	key := videoThumbnailLogicalKey(source)
	for ctx.Err() == nil {
		q.mu.Lock()
		if existing := q.jobs[key]; existing != nil && (existing.source.key == source.key || !isThumbnailTerminal(existing.view.State)) {
			if parent == "" || !isThumbnailTerminal(existing.view.State) || existing.view.State == "ready" {
				q.mu.Unlock()
				return nil
			}
			delete(q.jobs, key)
			delete(q.ids, existing.view.ID)
		}
		if q.scanIdleLocked() && ctx.Err() == nil {
			job := q.addSettlingLocked(source, key)
			job.view.ScanParent = parent
			q.background = job
			done := job.done
			q.mu.Unlock()
			q.signalSettler()
			select {
			case <-done:
				q.mu.Lock()
				preempted, result := job.preempted, job.view
				q.mu.Unlock()
				if preempted && q.waitForScanIdle(ctx) == nil {
					source, missing, err = s.inspectUncachedVideo(ctx, path, absolute)
					if err != nil {
						return err
					}
					if missing {
						key = videoThumbnailLogicalKey(source)
						continue
					}
				}
				if finished != nil {
					finished(result)
				}
				return nil
			case <-ctx.Done():
				q.mu.Lock()
				if q.background == job && !job.promoteOnFinish {
					job.retryWhenEnabled = true
					q.cancelJobLocked(job)
				} else {
					q.mu.Unlock()
				}
				return ctx.Err()
			case <-taskcontrol.WhenPaused(ctx):
				q.mu.Lock()
				if q.background == job && !job.promoteOnFinish {
					job.retryWhenEnabled = true
					q.cancelJobLocked(job)
				} else {
					q.mu.Unlock()
				}
				if err := q.waitForScanIdle(ctx); err != nil {
					return err
				}
				source, missing, err = s.inspectUncachedVideo(ctx, path, absolute)
				if err != nil || !missing {
					return err
				}
				key = videoThumbnailLogicalKey(source)
				continue
			}
		}
		q.mu.Unlock()
		if err := q.waitForScanIdle(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Service) inspectUncachedVideo(ctx context.Context, path, absolute string) (thumbnailSource, bool, error) {
	presence, supportsPresence := s.thumbnailCache.(thumbnailcache.PresenceCache)
	var checkedKey string
	if supportsPresence {
		var err error
		checkedKey, err = s.videoThumbnailMetadataKey(absolute)
		if errors.Is(err, os.ErrNotExist) {
			return thumbnailSource{}, false, nil
		}
		if err != nil || checkedKey == "" {
			return thumbnailSource{}, false, err
		}
		if cached, err := presence.Has(ctx, checkedKey); err != nil || cached {
			return thumbnailSource{}, false, err
		}
	}
	source, file, err := s.inspectThumbnailSource(ctx, path, gridThumbnailSize, gridThumbnailSize)
	if errors.Is(err, errUnsupportedThumbnail) || errors.Is(err, os.ErrNotExist) {
		return thumbnailSource{}, false, nil
	}
	if err != nil {
		return thumbnailSource{}, false, err
	}
	_ = file.Close()
	if !strings.HasPrefix(source.mediaType, "video/") {
		return thumbnailSource{}, false, nil
	}
	if supportsPresence {
		if source.key != checkedKey {
			if cached, err := presence.Has(ctx, source.key); err != nil || cached {
				return thumbnailSource{}, false, err
			}
		}
	} else if _, cached, err := s.cachedThumbnail(ctx, source); err != nil || cached {
		return thumbnailSource{}, false, err
	}
	return source, true, nil
}

func (s *Service) videoThumbnailMetadataKey(absolute string) (string, error) {
	// A metadata-only handle keeps the inode and filesystem information tied
	// together even when the path is renamed or replaced.
	file, err := s.resolver.disk.OpenFile(absolute, unix.O_PATH, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", err
	}
	return thumbnailKey(file, info, absolute, videoThumbnailType, gridThumbnailSize, gridThumbnailSize), nil
}

func (q *videoThumbnailQueue) scanIdleLocked() bool {
	return !q.disabled && !q.backgroundSuspended && q.background == nil && q.active == 0 && !q.preparing &&
		!slices.ContainsFunc(q.queued, unpausedThumbnail) && !slices.ContainsFunc(q.settling, unpausedThumbnail)
}

func (q *videoThumbnailQueue) waitForScanIdle(ctx context.Context) error {
	for ctx.Err() == nil {
		if err := taskcontrol.Wait(ctx); err != nil {
			return err
		}
		if err := q.waitForBackgroundResume(ctx); err != nil {
			return err
		}
		q.mu.Lock()
		idle, disabled := q.scanIdleLocked(), q.disabled
		q.mu.Unlock()
		if disabled {
			return clienterror.WithDiagnostic(clienterror.New("video thumbnails disabled", clienterror.ThumbnailDiscovery), "Video thumbnail generation is disabled in Settings.")
		}
		if idle {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(thumbnailScanIdlePoll):
		}
	}
	return ctx.Err()
}

func (s *Service) SetBackgroundThumbnailsSuspended(suspended bool) {
	q := s.videoQueue
	q.mu.Lock()
	if q.backgroundSuspended == suspended {
		q.mu.Unlock()
		return
	}
	q.backgroundSuspended = suspended
	close(q.backgroundChanged)
	q.backgroundChanged = make(chan struct{})
	if job := q.background; suspended && job != nil && job.view.Cancellable && job.cancel != nil {
		// Stop the encoder without losing the scan's place. The producer
		// uses the existing preemption path to retry this file on resume.
		job.preempted = true
		job.cancel()
	}
	q.mu.Unlock()
	q.signalSettler()
	q.signal()
}

func (q *videoThumbnailQueue) waitForBackgroundResume(ctx context.Context) error {
	for ctx.Err() == nil {
		q.mu.Lock()
		suspended, changed := q.backgroundSuspended, q.backgroundChanged
		q.mu.Unlock()
		if !suspended {
			return ctx.Err()
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		case <-q.stop:
			return context.Canceled
		}
	}
	return ctx.Err()
}

func (q *videoThumbnailQueue) clearBackgroundLocked(job *videoThumbnailJob) {
	if q.background == job {
		q.background = nil
	}
}
