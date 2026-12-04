package filesystem

import (
	"context"
	"io/fs"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"webfile/internal/thumbnailcache"
)

const thumbnailScanInterval = time.Hour
const thumbnailScanIdlePoll = 250 * time.Millisecond
const gridThumbnailSize = 320

// configureThumbnailScan is called with thumbnailSettingsMu held.
func (s *Service) configureThumbnailScan(enabled bool) {
	if !enabled || s.thumbnailScanClosed {
		if s.thumbnailScanCancel != nil {
			s.thumbnailScanCancel()
			s.thumbnailScanCancel = nil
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
	go func() {
		defer close(done)
		if previous != nil {
			<-previous
		}
		s.runThumbnailScan(ctx)
	}()
}

func (s *Service) runThumbnailScan(ctx context.Context) {
	for ctx.Err() == nil {
		if _, err := exec.LookPath("nice"); err == nil {
			s.scanVideoThumbnailRoots(ctx)
		} else {
			slog.Warn("background video thumbnails require nice", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(thumbnailScanInterval):
		}
	}
}

func (s *Service) scanVideoThumbnailRoots(ctx context.Context) {
	for _, root := range s.resolver.Roots() {
		if ctx.Err() != nil {
			return
		}
		excluded := makeNameSet(root.ExcludedNames)
		visited := 0
		err := s.resolver.disk.WalkDir(root.Path, func(absolute string, entry fs.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if walkErr != nil {
				return nil
			}
			visited++
			if visited%64 == 0 {
				select {
				case <-time.After(25 * time.Millisecond):
				case <-ctx.Done():
					return ctx.Err()
				}
				if err := s.videoQueue.waitForScanIdle(ctx); err != nil {
					return err
				}
			}
			if absolute == root.Path {
				return nil
			}
			_, excludedName := excluded[entry.Name()]
			if excludedName || strings.HasPrefix(entry.Name(), ".webfile-") || isExcludedPath(root, absolute) {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() || !isGridVideo(entry.Name()) {
				return nil
			}
			relative, err := filepath.Rel(root.Path, absolute)
			if err != nil {
				return err
			}
			return s.scanVideoThumbnail(ctx, VirtualJoin(root.Name, filepath.ToSlash(relative)), absolute)
		})
		if err != nil && ctx.Err() == nil {
			slog.Warn("background video thumbnail scan failed", "root", root.Name, "err", err)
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
	q := s.videoQueue
	if err := q.waitForScanIdle(ctx); err != nil {
		return err
	}
	presence, supportsPresence := s.thumbnailCache.(thumbnailcache.PresenceCache)
	var checkedKey string
	if supportsPresence {
		var err error
		checkedKey, err = s.videoThumbnailMetadataKey(absolute)
		if err != nil || checkedKey == "" {
			return ctx.Err()
		}
		if cached, err := presence.Has(ctx, checkedKey); err != nil || cached {
			return ctx.Err()
		}
	}
	source, file, err := s.inspectThumbnailSource(ctx, path, gridThumbnailSize, gridThumbnailSize)
	if err != nil {
		return ctx.Err()
	}
	_ = file.Close()
	if !strings.HasPrefix(source.mediaType, "video/") {
		return nil
	}
	if supportsPresence {
		if source.key != checkedKey {
			if cached, err := presence.Has(ctx, source.key); err != nil || cached {
				return ctx.Err()
			}
		}
	} else if _, cached, err := s.cachedThumbnail(ctx, source); err != nil || cached {
		return ctx.Err()
	}
	key := videoThumbnailLogicalKey(source)
	for ctx.Err() == nil {
		q.mu.Lock()
		if q.jobs[key] != nil {
			q.mu.Unlock()
			return nil
		}
		if q.scanIdleLocked() && ctx.Err() == nil {
			job := q.addSettlingLocked(source, key)
			q.background = job
			done := job.done
			q.mu.Unlock()
			q.signalSettler()
			select {
			case <-done:
				return nil
			case <-ctx.Done():
				q.mu.Lock()
				if q.background == job {
					job.retryWhenEnabled = true
					q.cancelJobLocked(job)
				} else {
					q.mu.Unlock()
				}
				return ctx.Err()
			}
		}
		q.mu.Unlock()
		if err := q.waitForScanIdle(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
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
	return thumbnailKey(file, info, videoThumbnailType, gridThumbnailSize, gridThumbnailSize), nil
}

func (q *videoThumbnailQueue) scanIdleLocked() bool {
	return !q.disabled && q.background == nil && q.active == 0 && !q.preparing && len(q.queued) == 0 && len(q.settling) == 0
}

func (q *videoThumbnailQueue) waitForScanIdle(ctx context.Context) error {
	for ctx.Err() == nil {
		q.mu.Lock()
		idle := q.scanIdleLocked()
		q.mu.Unlock()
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

func (q *videoThumbnailQueue) clearBackgroundLocked(job *videoThumbnailJob) {
	if q.background == job {
		q.background = nil
	}
}
