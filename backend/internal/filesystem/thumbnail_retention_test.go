package filesystem

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"time"
)

func TestThumbnailFailureIsVisibleWhileHistoryIsBeingSaved(t *testing.T) {
	for _, test := range []struct {
		status string
		err    error
	}{
		{status: "stored"},
		{status: "unavailable", err: errors.New("history write failed")},
	} {
		t.Run(test.status, func(t *testing.T) {
			job := &videoThumbnailJob{
				view:       VideoThumbnailJob{ID: "job", Path: "/Files/video.mp4", State: "settling"},
				logicalKey: "video",
				done:       make(chan struct{}),
			}
			recording, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
			q := &videoThumbnailQueue{
				jobs:        map[string]*videoThumbnailJob{job.logicalKey: job},
				ids:         map[string]*videoThumbnailJob{job.view.ID: job},
				subscribers: make(map[chan VideoThumbnailJob]struct{}),
				recordFailure: func(VideoThumbnailJob) error {
					close(recording)
					select {
					case <-release:
						return test.err
					case <-t.Context().Done():
						return t.Context().Err()
					}
				},
			}
			updates, unsubscribe := q.subscribe()
			defer unsubscribe()
			go func() {
				defer close(finished)
				q.discardSettling(job, &fs.PathError{Op: "open", Path: "/private/video.mp4", Err: fs.ErrPermission})
			}()
			<-recording
			pending := <-updates
			if got := q.snapshot(); pending.FailureHistory != "pending" ||
				pending.Diagnostic != "Could not open the file or folder: permission denied." || len(got) != 1 || got[0] != pending {
				t.Fatalf("pending event=%+v, snapshot=%+v", pending, got)
			}
			close(release)
			<-finished
			select {
			case result := <-updates:
				if result.FailureHistory != test.status || !result.UpdatedAt.Equal(pending.UpdatedAt) {
					t.Fatalf("final event=%+v, want status %s at %v", result, test.status, pending.UpdatedAt)
				}
				service := &Service{videoQueue: q}
				service.DismissVideoThumbnailFailures(result.Path, result.UpdatedAt)
				if got := q.snapshot(); len(got) != 0 {
					t.Fatalf("dismissed failure remained: %+v", got)
				}
			default:
				t.Fatal("history completion did not publish a second event")
			}
		})
	}
}

func TestDismissingThumbnailFailureClearsOlderVariants(t *testing.T) {
	now := time.Now()
	q := &videoThumbnailQueue{jobs: map[string]*videoThumbnailJob{}, ids: map[string]*videoThumbnailJob{}}
	add := func(id, path, state string, at time.Time) {
		job := &videoThumbnailJob{view: VideoThumbnailJob{ID: id, Path: path, State: state, UpdatedAt: at}}
		q.jobs[id], q.ids[id] = job, job
	}
	add("old", "/Files/video.mp4", "failed", now.Add(-time.Second))
	add("selected", "/Files/video.mp4", "failed", now)
	add("new", "/Files/video.mp4", "failed", now.Add(time.Second))
	add("active", "/Files/video.mp4", "generating", now)
	add("other", "/Files/other.mp4", "failed", now)
	s := &Service{videoQueue: q}
	s.DismissVideoThumbnailFailures("/Files/video.mp4", now)
	if len(q.jobs) != 3 || len(q.ids) != 3 || q.ids["new"] == nil || q.ids["active"] == nil || q.ids["other"] == nil {
		t.Fatalf("unexpected job IDs after dismissal: %v", q.ids)
	}
}

func TestFailedThumbnailHistoryIsBoundedAndRetriesRespectCapacity(t *testing.T) {
	q := newVideoThumbnailQueue(&Service{}, ThumbnailOptions{MaxQueued: 2, VideoTimeout: time.Minute})
	t.Cleanup(q.close)
	q.mu.Lock()
	q.settleDelay = time.Hour
	q.mu.Unlock()
	for i := 0; i < 80; i++ {
		source := thumbnailSource{virtualPath: fmt.Sprintf("/Files/video-%d.mp4", i), key: fmt.Sprint(i), width: 320, height: 180}
		views := q.scheduleBatch([]thumbnailSource{source})
		if len(views) != 1 {
			t.Fatal("failed history prevented fresh work")
		}
		q.mu.Lock()
		job := q.ids[views[0].ID]
		q.settling = nil
		q.mu.Unlock()
		q.finish(job, "failed", "unsupported media", source.key)
	}
	q.mu.Lock()
	count := len(q.jobs)
	q.mu.Unlock()
	if count > 50 {
		t.Fatalf("unbounded failed history: %d", count)
	}
	// Reusing failed IDs, with unchanged or changed content, must use the same
	// capacity check as fresh work.
	q.scheduleBatch([]thumbnailSource{{virtualPath: "/Files/new-1.mp4", key: "new1"}, {virtualPath: "/Files/new-2.mp4", key: "new2"}})
	q.mu.Lock()
	var failed []thumbnailSource
	for _, job := range q.jobs {
		if job.view.State == "failed" {
			job.view.UpdatedAt = time.Now().Add(-time.Hour)
			failed = append(failed, job.source)
		}
	}
	q.mu.Unlock()
	if len(failed) < 2 {
		t.Fatal("missing failed samples")
	}
	failed[1].key += "changed"
	q.scheduleBatch(failed[:2])
	q.mu.Lock()
	pending := len(q.queued) + len(q.settling)
	q.mu.Unlock()
	if pending > 2 {
		t.Fatalf("retry bypassed queue bound: %d", pending)
	}
}

func TestFailedThumbnailExpiryDoesNotRemoveRetriedJob(t *testing.T) {
	q := newVideoThumbnailQueue(&Service{}, ThumbnailOptions{MaxQueued: 2, VideoTimeout: time.Minute})
	t.Cleanup(q.close)
	q.mu.Lock()
	q.settleDelay = time.Hour
	q.mu.Unlock()
	source := thumbnailSource{virtualPath: "/Files/failure.mp4", key: "old"}
	view, err := q.schedule(source)
	if err != nil {
		t.Fatal(err)
	}
	q.mu.Lock()
	job := q.ids[view.ID]
	q.settling = nil
	q.mu.Unlock()
	q.finish(job, "failed", "failed", source.key)
	q.mu.Lock()
	finished := *job.view.FinishedAt
	q.mu.Unlock()
	source.key = "new"
	if _, err := q.schedule(source); err != nil {
		t.Fatal(err)
	}
	q.remove(job, finished)
	q.mu.Lock()
	retained := q.ids[view.ID] == job
	q.mu.Unlock()
	if !retained {
		t.Fatal("old expiry removed a retry")
	}
	q.mu.Lock()
	q.settling = nil
	q.mu.Unlock()
	q.finish(job, "failed", "failed again", source.key)
	q.mu.Lock()
	job.view.UpdatedAt = time.Now().Add(-failedThumbnailLife)
	q.trimFailuresLocked()
	retained = q.ids[view.ID] != nil
	q.mu.Unlock()
	if retained {
		t.Fatal("failed job never expired")
	}
}
