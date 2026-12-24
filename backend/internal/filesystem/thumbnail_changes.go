package filesystem

import (
	"context"
	"log/slog"
	"strings"
)

type thumbnailChange struct {
	path string
	tree bool
}

// QueueThumbnailChange records a successfully published file or subtree.
// Mutations never wait for thumbnail work. The sweep covers a full queue.
func (s *Service) QueueThumbnailChange(path string, tree bool) {
	if !tree && !isGridVideo(path) {
		return
	}
	s.thumbnailSettingsMu.Lock()
	defer s.thumbnailSettingsMu.Unlock()
	if s.thumbnailChanges != nil && len(s.thumbnailChanges) < s.thumbnailSettings.MaxQueued {
		s.thumbnailChanges <- thumbnailChange{path: CleanVirtual(path), tree: tree}
	}
}

func (s *Service) runThumbnailChanges(ctx context.Context, changes <-chan thumbnailChange) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case change := <-changes:
			if err := s.queueThumbnailChange(ctx, change); err != nil && ctx.Err() == nil {
				slog.Warn("could not queue thumbnails for a published change", "err", err)
			}
		}
	}
}

func (s *Service) queueThumbnailChange(ctx context.Context, change thumbnailChange) error {
	root, absolute, err := s.resolver.resolveLexical(change.path)
	if err != nil {
		return nil
	}
	_, relative, err := SplitVirtual(change.path)
	if err != nil {
		return nil
	}
	excluded := makeNameSet(root.ExcludedNames)
	for part := range strings.SplitSeq(relative, "/") {
		if _, skip := excluded[part]; skip || strings.HasPrefix(part, ".webfile-") {
			return nil
		}
	}
	if change.tree {
		var issues thumbnailDiscoveryIssues
		walk := thumbnailWalk{service: s, beforeGrant: s.videoQueue.waitForScanIdle, visit: s.scanVideoThumbnail}
		walk.onIssue = issues.add
		err := walk.directory(ctx, root, excluded, change.path, absolute)
		if ctx.Err() == nil {
			issues.record(s.videoQueue, CleanVirtual(root.Name))
		}
		return err
	}
	err = s.scanVideoThumbnail(ctx, change.path, absolute)
	if err != nil && ctx.Err() == nil {
		var issues thumbnailDiscoveryIssues
		issues.add(change.path, err)
		issues.record(s.videoQueue, CleanVirtual(root.Name))
	}
	return err
}
