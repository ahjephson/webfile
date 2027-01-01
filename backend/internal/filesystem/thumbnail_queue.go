package filesystem

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"webfile/internal/clienterror"
)

var ErrThumbnailQueueFull = errors.New("video thumbnail queue is full")

const failedThumbnailLimit = 50
const failedThumbnailLife = 5 * time.Minute

type VideoThumbnailJob struct {
	ID             string     `json:"id"`
	Path           string     `json:"path"`
	Name           string     `json:"name"`
	State          string     `json:"state"`
	QueuePosition  int        `json:"queue_position,omitempty"`
	Error          string     `json:"error,omitempty"`
	FailurePhase   string     `json:"failure_phase,omitempty"`
	FailureHistory string     `json:"failure_history,omitempty"`
	Diagnostic     string     `json:"diagnostic,omitempty"`
	ScanParent     string     `json:"scan_parent,omitempty"`
	Cancellable    bool       `json:"cancellable"`
	Paused         bool       `json:"paused,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	UpdatedAt      time.Time  `json:"updated_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

type videoThumbnailJob struct {
	view             VideoThumbnailJob
	source           thumbnailSource
	logicalKey       string
	eligibleAt       time.Time
	done             chan struct{}
	cancel           context.CancelFunc
	ctx              context.Context
	retryWhenEnabled bool
	retryAfterPause  bool
	parkedBackground bool
	preempted        bool
	promoteOnFinish  bool
}

type videoThumbnailQueue struct {
	service             *Service
	workers             int
	spawned             int
	active              int
	preparing           bool
	disabled            bool
	maxQueued           int
	timeout             time.Duration
	mu                  sync.Mutex
	jobs                map[string]*videoThumbnailJob
	ids                 map[string]*videoThumbnailJob
	settling            []*videoThumbnailJob
	queued              []*videoThumbnailJob
	background          *videoThumbnailJob
	backgroundSuspended bool
	backgroundChanged   chan struct{}
	subscribers         map[chan VideoThumbnailJob]struct{}
	settleWake          chan struct{}
	wake                chan struct{}
	stop                chan struct{}
	closeOnce           sync.Once
	workerWait          sync.WaitGroup
	retryBackoff        time.Duration
	completedLife       time.Duration
	settleDelay         time.Duration
	recordFailure       func(VideoThumbnailJob) error
	recentFailures      map[string]VideoThumbnailJob
}

func (s *Service) SetVideoThumbnailFailureRecorder(record func(VideoThumbnailJob) error) {
	s.videoQueue.mu.Lock()
	defer s.videoQueue.mu.Unlock()
	s.videoQueue.recordFailure = record
}

func (s *Service) DismissVideoThumbnailFailures(path string, updatedAt time.Time) {
	q := s.videoQueue
	q.mu.Lock()
	defer q.mu.Unlock()
	if failure, ok := q.recentFailures[path]; ok && !failure.UpdatedAt.After(updatedAt) {
		delete(q.recentFailures, path)
	}
	for key, job := range q.jobs {
		if job.view.Path == path && job.view.State == "failed" && !job.view.UpdatedAt.After(updatedAt) {
			delete(q.jobs, key)
			delete(q.ids, job.view.ID)
		}
	}
}

func newVideoThumbnailQueue(service *Service, options ThumbnailOptions) *videoThumbnailQueue {
	queue := &videoThumbnailQueue{
		service: service, workers: options.VideoWorkers, spawned: options.VideoWorkers, maxQueued: options.MaxQueued, timeout: options.VideoTimeout,
		jobs: make(map[string]*videoThumbnailJob), ids: make(map[string]*videoThumbnailJob),
		subscribers: make(map[chan VideoThumbnailJob]struct{}), settleWake: make(chan struct{}, 1), wake: make(chan struct{}, 32), stop: make(chan struct{}),
		backgroundChanged: make(chan struct{}),
		retryBackoff:      10 * time.Second, completedLife: 3 * time.Second, settleDelay: 2 * time.Second,
	}
	queue.workerWait.Add(1)
	go queue.runSettler()
	for i := 0; i < queue.workers; i++ {
		queue.workerWait.Add(1)
		go queue.runWorker()
	}
	return queue
}

func (q *videoThumbnailQueue) schedule(source thumbnailSource) (VideoThumbnailJob, error) {
	jobs := q.scheduleBatch([]thumbnailSource{source})
	if len(jobs) == 0 {
		return VideoThumbnailJob{}, ErrThumbnailQueueFull
	}
	return jobs[0], nil
}

func (q *videoThumbnailQueue) scheduleBatch(sources []thumbnailSource) []VideoThumbnailJob {
	return q.scheduleBatchWithRetry(sources, false)
}

func (q *videoThumbnailQueue) scheduleBatchWithRetry(sources []thumbnailSource, retryFailed bool) []VideoThumbnailJob {
	q.mu.Lock()
	if q.disabled {
		q.mu.Unlock()
		return nil
	}
	jobs := make([]VideoThumbnailJob, 0, len(sources))
	added := 0
	promoted := false
	for _, source := range sources {
		logicalKey := videoThumbnailLogicalKey(source)
		if existing := q.jobs[logicalKey]; existing != nil {
			if existing == q.background {
				if !existing.preempted {
					q.clearBackgroundLocked(existing)
					promoted = true
				} else if !existing.promoteOnFinish {
					if q.foregroundQueueFullLocked() {
						continue
					}
					// Preserve this request while the cancelled attempt exits.
					existing.promoteOnFinish = true
				}
			}
			retryCancelled := existing.view.State == "cancelled" && existing.retryWhenEnabled
			retryFailure := existing.view.State == "failed" && (retryFailed || time.Since(existing.view.UpdatedAt) >= q.retryBackoff)
			needsSlot := isThumbnailTerminal(existing.view.State) && (existing.source.key != source.key || retryCancelled || retryFailure)
			if needsSlot && q.foregroundQueueFullLocked() {
				continue
			}
			if needsSlot {
				existing.view.ScanParent = ""
			}
			if existing.source.key != source.key {
				now := time.Now()
				previousState := existing.view.State
				existing.source = source
				existing.view.Path, existing.view.Name = source.virtualPath, filepath.Base(source.virtualPath)
				existing.view.Error, existing.view.FinishedAt, existing.view.UpdatedAt = "", nil, now.UTC()
				existing.eligibleAt = now.Add(q.settleDelay)
				if isThumbnailTerminal(existing.view.State) {
					existing.retryWhenEnabled = false
					existing.done = make(chan struct{})
					existing.view.State, existing.view.Cancellable, existing.view.StartedAt = "settling", true, nil
					q.settling = append(q.settling, existing)
					added++
				} else if existing.view.State == "queued" {
					q.removeQueuedLocked(existing)
					existing.view.State = "settling"
					q.settling = append(q.settling, existing)
					added++
				}
				if previousState != "settling" {
					q.publishLocked(q.snapshotLocked(existing))
				}
			} else if retryCancelled || retryFailure {
				existing.retryWhenEnabled = false
				now := time.Now()
				existing.done = make(chan struct{})
				existing.view.State, existing.view.Error, existing.view.Cancellable = "settling", "", true
				existing.view.StartedAt, existing.view.FinishedAt = nil, nil
				existing.view.UpdatedAt, existing.eligibleAt = now.UTC(), now.Add(q.settleDelay)
				q.settling = append(q.settling, existing)
				added++
				q.publishLocked(q.snapshotLocked(existing))
			}
			jobs = append(jobs, q.snapshotLocked(existing))
			continue
		}
		if q.foregroundQueueFullLocked() {
			break
		}
		job := q.addSettlingLocked(source, logicalKey)
		jobs = append(jobs, q.snapshotLocked(job))
		added++
	}
	if job := q.background; added > 0 && job != nil && q.active >= q.workers &&
		job.view.StartedAt != nil && job.view.Cancellable && !job.preempted && job.cancel != nil {
		job.preempted = true
		job.cancel()
	}
	q.mu.Unlock()
	if added > 0 || promoted {
		q.signalSettler()
	}
	if promoted {
		q.signal()
	}
	return jobs
}

func (q *videoThumbnailQueue) addSettlingLocked(source thumbnailSource, logicalKey string) *videoThumbnailJob {
	now := time.Now()
	job := &videoThumbnailJob{
		view: VideoThumbnailJob{
			ID: videoThumbnailJobID(logicalKey), Path: source.virtualPath, Name: filepath.Base(source.virtualPath),
			State: "settling", Cancellable: true, UpdatedAt: now.UTC(),
		},
		source: source, logicalKey: logicalKey, eligibleAt: now.Add(q.settleDelay), done: make(chan struct{}),
	}
	q.jobs[logicalKey], q.ids[job.view.ID] = job, job
	q.settling = append(q.settling, job)
	return job
}

func (q *videoThumbnailQueue) foregroundQueueFullLocked() bool {
	waiting := len(q.queued) + len(q.settling)
	if q.background != nil && q.background.promoteOnFinish {
		waiting++
	}
	if waiting == q.maxQueued && q.background != nil {
		return !slices.Contains(q.queued, q.background) && !slices.Contains(q.settling, q.background)
	}
	return waiting >= q.maxQueued
}

func (q *videoThumbnailQueue) runSettler() {
	defer q.workerWait.Done()
	janitor := time.NewTicker(30 * time.Second)
	defer janitor.Stop()
	for {
		job, wait := q.nextSettling()
		if job != nil {
			q.settle(job)
			q.mu.Lock()
			q.preparing = false
			q.mu.Unlock()
			q.signal()
			continue
		}
		var timer <-chan time.Time
		if wait > 0 {
			timer = time.After(wait)
		}
		select {
		case <-janitor.C:
			q.mu.Lock()
			q.trimFailuresLocked()
			q.mu.Unlock()
		case <-q.settleWake:
		case <-timer:
		case <-q.stop:
			return
		}
	}
}

func (q *videoThumbnailQueue) nextSettling() (*videoThumbnailJob, time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.settling) == 0 {
		return nil, 0
	}
	now := time.Now()
	index := -1
	var wait time.Duration
	for candidateIndex, candidate := range q.settling {
		if candidate.view.Paused || candidate == q.background && q.backgroundSuspended {
			continue
		}
		if candidate.parkedBackground && (q.backgroundSuspended || q.background != nil || q.active > 0 ||
			slices.ContainsFunc(q.queued, unpausedThumbnail) ||
			slices.ContainsFunc(q.settling, runnableSettlingThumbnail)) {
			continue
		}
		remaining := candidate.eligibleAt.Sub(now)
		if remaining <= 0 {
			index = candidateIndex
			break
		}
		if wait == 0 || remaining < wait {
			wait = remaining
		}
	}
	if index < 0 {
		return nil, wait
	}
	job := q.settling[index]
	if job.parkedBackground {
		q.background, job.parkedBackground = job, false
	}
	q.preparing = true
	q.settling = append(q.settling[:index], q.settling[index+1:]...)
	job.ctx, job.cancel = context.WithCancel(context.Background())
	return job, 0
}

func (q *videoThumbnailQueue) settle(job *videoThumbnailJob) {
	q.mu.Lock()
	expected, ctx, cancel := job.source, job.ctx, job.cancel
	q.mu.Unlock()
	defer cancel()

	source, file, err := q.service.inspectThumbnailSource(ctx, expected.virtualPath, expected.width, expected.height)
	if err == nil {
		_ = file.Close()
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		q.finish(job, "cancelled", "cancelled", "")
		return
	}
	if err != nil {
		q.discardSettling(job, err)
		return
	}
	if source.key != expected.key || source.mediaType != expected.mediaType || q.sourceChanged(job, expected) {
		q.resettle(job, expected, source)
		return
	}

	q.mu.Lock()
	if ctx.Err() != nil {
		q.mu.Unlock()
		q.finish(job, "cancelled", "cancelled", "")
		return
	}
	job.cancel, job.ctx = nil, nil
	job.view.State, job.view.Error, job.view.Cancellable = "queued", "", true
	job.view.UpdatedAt = time.Now().UTC()
	if last := len(q.queued) - 1; last >= 0 && q.queued[last] == q.background {
		q.queued = slices.Insert(q.queued, last, job)
	} else {
		q.queued = append(q.queued, job)
	}
	q.publishQueuePositionsLocked()
	q.mu.Unlock()
	q.signal()
}

func (q *videoThumbnailQueue) discardSettling(job *videoThumbnailJob, err error) {
	slog.Error("thumbnail preparation failed", "id", job.view.ID, "err", err)
	q.mu.Lock()
	if q.jobs[job.logicalKey] != job {
		q.mu.Unlock()
		return
	}
	now := time.Now().UTC()
	job.view.State, job.view.Error, job.view.Cancellable, job.view.FailurePhase = "failed", clienterror.Text(err), false, "settling"
	job.view.UpdatedAt, job.view.FinishedAt = now, &now
	job.cancel, job.ctx = nil, nil
	delete(q.jobs, job.logicalKey)
	delete(q.ids, job.view.ID)
	q.clearBackgroundLocked(job)
	close(job.done)
	view := q.snapshotLocked(job)
	view.Diagnostic = clienterror.Diagnostic(err)
	failure, record := q.trackFailureLocked(view), q.recordFailure
	q.mu.Unlock()
	q.saveFailure(failure, record)
}

func videoThumbnailLogicalKey(source thumbnailSource) string {
	return fmt.Sprintf("%s:%d:%d", CleanVirtual(source.virtualPath), source.width, source.height)
}

func videoThumbnailJobID(logicalKey string) string {
	digest := sha256.Sum256([]byte(logicalKey))
	return fmt.Sprintf("%x", digest)[:16]
}

func isThumbnailTerminal(state string) bool {
	return state == "ready" || state == "failed" || state == "cancelled"
}

func (q *videoThumbnailQueue) runWorker() {
	defer q.workerWait.Done()
	for {
		select {
		case <-q.stop:
			return
		default:
		}
		job, wait := q.next()
		if job == nil {
			var timer <-chan time.Time
			if wait > 0 {
				timer = time.After(wait)
			}
			select {
			case <-q.wake:
				continue
			case <-timer:
				continue
			case <-q.stop:
				return
			}
		}
		q.run(job)
		q.mu.Lock()
		q.active--
		q.mu.Unlock()
		q.signal()
		q.signalSettler()
	}
}

func (q *videoThumbnailQueue) next() (*videoThumbnailJob, time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.queued) == 0 || q.active >= q.workers {
		return nil, 0
	}
	index := slices.IndexFunc(q.queued, unpausedThumbnail)
	if index < 0 {
		return nil, 0
	}
	job := q.queued[index]
	if job == q.background && (q.backgroundSuspended || q.active > 0 || slices.ContainsFunc(q.settling, runnableSettlingThumbnail) || q.preparing) {
		return nil, 0
	}
	q.active++
	q.removeQueuedLocked(job)
	ctx, cancel := context.WithCancel(context.Background())
	job.ctx, job.cancel = ctx, cancel
	started := time.Now().UTC()
	job.view.State, job.view.StartedAt, job.view.UpdatedAt = "probing", &started, started
	q.publishLocked(q.snapshotLocked(job))
	return job, 0
}

func (q *videoThumbnailQueue) run(job *videoThumbnailJob) {
	q.mu.Lock()
	cancel := job.cancel
	q.mu.Unlock()
	ctx := job.ctx
	defer cancel()
	q.mu.Lock()
	expected := job.source
	q.mu.Unlock()

	source, file, err := q.service.inspectThumbnailSource(ctx, expected.virtualPath, expected.width, expected.height)
	if err == nil {
		_ = file.Close()
		if source.key != expected.key || source.mediaType != expected.mediaType || q.sourceChanged(job, expected) {
			q.resettle(job, expected, source)
			return
		}
	}
	if err == nil {
		var data []byte
		q.mu.Lock()
		timeout := q.timeout
		background := job == q.background
		q.mu.Unlock()
		generator := q.service.videoThumbnails
		generator.threads = q.service.ThumbnailSettings().VideoFFmpegThreads
		generator.onProbed = func() { q.setState(job, "generating", "") }
		if background {
			generator.lowPriority = true
			generator.threads = 1
		}
		generationCtx, generationCancel := context.WithTimeout(ctx, timeout)
		data, err = generator.generate(generationCtx, source.absolute, source.width, source.height)
		generationCancel()
		latest, latestFile, inspectErr := q.service.inspectThumbnailSource(ctx, source.virtualPath, source.width, source.height)
		if inspectErr == nil {
			_ = latestFile.Close()
		}
		if inspectErr == nil && (latest.key != source.key || q.sourceChanged(job, expected)) {
			q.resettle(job, expected, latest)
			return
		}
		if err == nil {
			if inspectErr != nil {
				err = inspectErr
			}
		} else if q.sourceChanged(job, expected) {
			q.resettle(job, expected, latest)
			return
		}
		if err == nil {
			q.setState(job, "publishing", "")
			_, err = q.service.storeThumbnail(ctx, source, data)
			if err != nil && clienterror.Text(err) == string(clienterror.Unknown) {
				err = clienterror.WithDiagnostic(clienterror.New(err.Error(), clienterror.ThumbnailPublish), clienterror.Diagnostic(err))
			}
		}
		if err == nil && q.sourceChanged(job, expected) {
			q.resettle(job, expected, thumbnailSource{})
			return
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		state := "failed"
		if errors.Is(err, context.Canceled) {
			state = "cancelled"
		}
		if state == "failed" {
			slog.Error("thumbnail job failed", "id", job.view.ID, "err", err)
		}
		var toolErr *thumbnailToolError
		detail := clienterror.Diagnostic(err)
		if state == "failed" && errors.As(err, &toolErr) {
			detail = toolErr.detail
		}
		q.finishWithDiagnostic(job, state, clienterror.Text(err), detail, expected.key)
		return
	}
	q.finish(job, "ready", "", expected.key)
}

func (q *videoThumbnailQueue) reportDiscoveryFailure(path, detail string) {
	q.mu.Lock()
	now := time.Now().UTC()
	view, record := q.trackFailureLocked(VideoThumbnailJob{
		ID: videoThumbnailJobID("discovery:" + path), Path: path, State: "failed", FailurePhase: "discovering",
		Error: string(clienterror.ThumbnailDiscovery), Diagnostic: detail, UpdatedAt: now, FinishedAt: &now,
	}), q.recordFailure
	q.mu.Unlock()
	q.saveFailure(view, record)
}

func (q *videoThumbnailQueue) sourceChanged(job *videoThumbnailJob, expected thumbnailSource) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return job.source.key != expected.key
}

func (q *videoThumbnailQueue) resettle(job *videoThumbnailJob, expected, source thumbnailSource) {
	q.mu.Lock()
	if job.ctx != nil && job.ctx.Err() != nil {
		q.mu.Unlock()
		q.finish(job, "cancelled", "cancelled", "")
		return
	}
	if job.source.key == expected.key && source.key != "" {
		job.source = source
	}
	job.cancel, job.ctx = nil, nil
	job.view.State, job.view.Error, job.view.Cancellable = "settling", "", true
	job.view.StartedAt, job.view.FinishedAt = nil, nil
	job.view.UpdatedAt, job.eligibleAt = time.Now().UTC(), time.Now().Add(q.settleDelay)
	q.settling = append(q.settling, job)
	q.publishLocked(q.snapshotLocked(job))
	q.mu.Unlock()
	q.signalSettler()
}

func (q *videoThumbnailQueue) setState(job *videoThumbnailJob, state, detail string) {
	q.mu.Lock()
	job.view.State, job.view.Error, job.view.UpdatedAt = state, detail, time.Now().UTC()
	q.publishLocked(q.snapshotLocked(job))
	q.mu.Unlock()
}

func (q *videoThumbnailQueue) finish(job *videoThumbnailJob, state, detail, expectedKey string) {
	q.finishWithDiagnostic(job, state, detail, "", expectedKey)
}

func (q *videoThumbnailQueue) finishWithDiagnostic(job *videoThumbnailJob, state, detail, diagnostic, expectedKey string) {
	q.mu.Lock()
	q.finishLocked(job, state, detail, diagnostic, expectedKey)
}

// finishLocked takes ownership of the lock and releases it before returning.
func (q *videoThumbnailQueue) finishLocked(job *videoThumbnailJob, state, detail, diagnostic, expectedKey string) {
	select {
	case <-q.stop:
		state, detail, expectedKey = "cancelled", "service stopped", ""
		job.retryAfterPause = false
	default:
	}
	if job.retryAfterPause && !q.disabled {
		job.retryAfterPause = false
		job.cancel, job.ctx = nil, nil
		now := job.advanceUpdatedAt()
		job.view.State, job.view.Error = "settling", ""
		job.view.StartedAt, job.view.FinishedAt = nil, nil
		job.eligibleAt = now
		q.settling = append(q.settling, job)
		q.publishLocked(q.snapshotLocked(job))
		q.mu.Unlock()
		q.signalSettler()
		q.signal()
		return
	}
	if job == q.background && job.ctx != nil && job.ctx.Err() != nil {
		if job.promoteOnFinish && !q.disabled {
			q.clearBackgroundLocked(job)
			job.preempted, job.promoteOnFinish = false, false
			job.cancel, job.ctx = nil, nil
			now := time.Now()
			job.eligibleAt = now
			job.view.State, job.view.Error, job.view.UpdatedAt = "settling", "", now.UTC()
			job.view.ScanParent = ""
			job.view.StartedAt, job.view.FinishedAt = nil, nil
			q.settling = append(q.settling, job)
			q.publishLocked(q.snapshotLocked(job))
			q.mu.Unlock()
			q.signalSettler()
			return
		}
		state, detail = "cancelled", "cancelled"
	}
	if expectedKey != "" && state != "cancelled" && job.source.key != expectedKey {
		job.cancel, job.ctx = nil, nil
		job.view.State, job.view.Error, job.view.Cancellable = "settling", "", true
		job.view.StartedAt, job.view.FinishedAt, job.view.UpdatedAt = nil, nil, time.Now().UTC()
		job.eligibleAt = time.Now().Add(q.settleDelay)
		q.settling = append(q.settling, job)
		q.publishLocked(q.snapshotLocked(job))
		q.mu.Unlock()
		q.signalSettler()
		return
	}
	now := time.Now().UTC()
	if state == "failed" {
		job.view.FailurePhase = job.view.State
		job.view.Diagnostic = diagnostic
	}
	job.view.State, job.view.Error, job.view.UpdatedAt, job.view.FinishedAt, job.view.Cancellable = state, detail, now, &now, false
	job.view.Paused = false
	job.cancel = nil
	q.clearBackgroundLocked(job)
	if job.preempted {
		delete(q.jobs, job.logicalKey)
		delete(q.ids, job.view.ID)
	}
	close(job.done)
	view, record := q.snapshotLocked(job), q.recordFailure
	if state == "failed" {
		view.Diagnostic = diagnostic
		view = q.trackFailureLocked(view)
		q.trimFailuresLocked()
	} else {
		q.publishLocked(view)
	}
	q.mu.Unlock()
	q.signal()
	q.signalSettler()
	if state == "failed" {
		q.saveFailure(view, record)
	}
	if state == "ready" || state == "cancelled" {
		time.AfterFunc(q.completedLife, func() { q.remove(job, now) })
	}
}

func (q *videoThumbnailQueue) trackFailureLocked(view VideoThumbnailJob) VideoThumbnailJob {
	view.FailureHistory = "pending"
	if q.recordFailure == nil {
		view.FailureHistory = "unavailable"
	}
	if q.recentFailures == nil {
		q.recentFailures = make(map[string]VideoThumbnailJob)
	}
	q.recentFailures[view.Path] = view
	q.pruneRecentFailuresLocked()
	q.publishLocked(view)
	return view
}

func (q *videoThumbnailQueue) saveFailure(view VideoThumbnailJob, record func(VideoThumbnailJob) error) {
	if record == nil {
		return
	}
	view.FailureHistory = "stored"
	if err := record(view); err != nil {
		view.FailureHistory = "unavailable"
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if current, ok := q.recentFailures[view.Path]; ok && current.ID == view.ID && current.UpdatedAt.Equal(view.UpdatedAt) {
		q.recentFailures[view.Path] = view
		q.publishLocked(view)
	}
}

func (q *videoThumbnailQueue) pruneRecentFailuresLocked() {
	var oldest VideoThumbnailJob
	for path, failure := range q.recentFailures {
		if time.Since(failure.UpdatedAt) >= failedThumbnailLife {
			delete(q.recentFailures, path)
		} else if oldest.UpdatedAt.IsZero() || failure.UpdatedAt.Before(oldest.UpdatedAt) {
			oldest = failure
		}
	}
	if len(q.recentFailures) > failedThumbnailLimit {
		delete(q.recentFailures, oldest.Path)
	}
}

func (q *videoThumbnailQueue) trimFailuresLocked() {
	failed := make([]*videoThumbnailJob, 0, failedThumbnailLimit+1)
	for _, job := range q.jobs {
		if job.view.State != "failed" {
			continue
		}
		if time.Since(job.view.UpdatedAt) >= failedThumbnailLife {
			delete(q.jobs, job.logicalKey)
			delete(q.ids, job.view.ID)
		} else {
			failed = append(failed, job)
		}
	}
	if len(failed) <= failedThumbnailLimit {
		return
	}
	sort.Slice(failed, func(i, j int) bool { return failed[i].view.UpdatedAt.Before(failed[j].view.UpdatedAt) })
	for _, job := range failed[:len(failed)-failedThumbnailLimit] {
		delete(q.jobs, job.logicalKey)
		delete(q.ids, job.view.ID)
	}
}

func (q *videoThumbnailQueue) remove(job *videoThumbnailJob, finishedAt time.Time) {
	q.mu.Lock()
	if q.jobs[job.logicalKey] == job &&
		job.view.FinishedAt != nil && job.view.FinishedAt.Equal(finishedAt) &&
		isThumbnailTerminal(job.view.State) {
		delete(q.jobs, job.logicalKey)
		delete(q.ids, job.view.ID)
	}
	q.mu.Unlock()
}

func (q *videoThumbnailQueue) wait(ctx context.Context, key string) error {
	q.mu.Lock()
	var job *videoThumbnailJob
	var done chan struct{}
	for _, candidate := range q.jobs {
		if candidate.source.key == key {
			job = candidate
			done = job.done
			break
		}
	}
	q.mu.Unlock()
	if job == nil {
		return errors.New("thumbnail job is unavailable")
	}
	select {
	case <-done:
		q.mu.Lock()
		defer q.mu.Unlock()
		if job.done != done {
			return errors.New("thumbnail job was replaced")
		}
		if job.view.State != "ready" {
			return errors.New(job.view.Error)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (q *videoThumbnailQueue) cancelJob(id string) bool {
	q.mu.Lock()
	return q.cancelJobLocked(q.ids[id])
}

func (q *videoThumbnailQueue) cancelJobLocked(job *videoThumbnailJob) bool {
	if job == nil {
		q.mu.Unlock()
		return false
	}
	if job.view.State == "failed" {
		delete(q.jobs, job.logicalKey)
		delete(q.ids, job.view.ID)
		q.mu.Unlock()
		return true
	}
	if !job.view.Cancellable {
		q.mu.Unlock()
		return false
	}
	// An explicit cancellation takes precedence over retrying a preempted attempt.
	job.preempted = false
	job.retryAfterPause = false
	job.promoteOnFinish = false
	if job.view.State == "queued" {
		q.removeQueuedLocked(job)
		q.finishLocked(job, "cancelled", "cancelled", "", "")
		return true
	}
	if job.view.State == "settling" {
		for index, settling := range q.settling {
			if settling == job {
				q.settling = append(q.settling[:index], q.settling[index+1:]...)
				q.finishLocked(job, "cancelled", "cancelled", "", "")
				return true
			}
		}
	}
	cancel := job.cancel
	if cancel != nil {
		job.view.Cancellable = false
		cancel()
	}
	q.mu.Unlock()
	return cancel != nil
}

func (q *videoThumbnailQueue) cancelPath(ctx context.Context, virtualPath string) {
	virtualPath = CleanVirtual(virtualPath)
	prefix := virtualPath + "/"
	q.mu.Lock()
	type attempt struct {
		id   string
		job  *videoThumbnailJob
		done chan struct{}
	}
	var jobs []attempt
	for _, job := range q.ids {
		if job.view.Path == virtualPath || strings.HasPrefix(job.view.Path, prefix) {
			jobs = append(jobs, attempt{job.view.ID, job, job.done})
		}
	}
	q.mu.Unlock()
	for _, active := range jobs {
		q.mu.Lock()
		job := q.ids[active.id]
		if job != active.job || job.done != active.done {
			q.mu.Unlock()
			continue
		}
		q.cancelJobLocked(job)
	}
	for _, active := range jobs {
		select {
		case <-active.done:
		case <-ctx.Done():
			return
		}
	}
}

func (q *videoThumbnailQueue) snapshot() []VideoThumbnailJob {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneRecentFailuresLocked()
	jobs := make([]VideoThumbnailJob, 0, len(q.jobs)+len(q.recentFailures))
	for _, job := range q.jobs {
		if (job.view.State == "settling" && !job.view.Paused) || job.view.State == "failed" {
			continue
		}
		jobs = append(jobs, q.snapshotLocked(job))
	}
	for _, failure := range q.recentFailures {
		if current := q.ids[failure.ID]; current == nil || isThumbnailTerminal(current.view.State) && !current.view.UpdatedAt.After(failure.UpdatedAt) {
			jobs = append(jobs, failure)
		}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].UpdatedAt.After(jobs[j].UpdatedAt) })
	return jobs
}

func (q *videoThumbnailQueue) snapshotLocked(job *videoThumbnailJob) VideoThumbnailJob {
	view := job.view
	if view.State == "queued" {
		for index, queued := range q.queued {
			if queued == job {
				view.QueuePosition = index + 1
				break
			}
		}
	}
	return view
}

func (q *videoThumbnailQueue) subscribe() (<-chan VideoThumbnailJob, func()) {
	q.mu.Lock()
	channel := make(chan VideoThumbnailJob, 16)
	q.subscribers[channel] = struct{}{}
	q.mu.Unlock()
	return channel, func() {
		q.mu.Lock()
		if _, ok := q.subscribers[channel]; ok {
			delete(q.subscribers, channel)
			close(channel)
		}
		q.mu.Unlock()
	}
}

func (q *videoThumbnailQueue) publishLocked(job VideoThumbnailJob) {
	for subscriber := range q.subscribers {
		select {
		case subscriber <- job:
		default:
		}
	}
}

func (q *videoThumbnailQueue) publishQueuePositionsLocked() {
	for _, job := range q.queued {
		q.publishLocked(q.snapshotLocked(job))
	}
}

func (q *videoThumbnailQueue) removeQueuedLocked(job *videoThumbnailJob) {
	for index, queued := range q.queued {
		if queued == job {
			q.queued = append(q.queued[:index], q.queued[index+1:]...)
			q.publishQueuePositionsLocked()
			return
		}
	}
}

func (q *videoThumbnailQueue) signalSettler() {
	select {
	case q.settleWake <- struct{}{}:
	default:
	}
}

func (q *videoThumbnailQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *videoThumbnailQueue) close() {
	q.closeOnce.Do(func() {
		q.mu.Lock()
		close(q.stop)
		q.disabled = true
		queued := append([]*videoThumbnailJob(nil), q.queued...)
		queued = append(queued, q.settling...)
		for _, job := range queued {
			// Shutdown owns these jobs. A draining move may still cancel by path.
			job.view.Cancellable = false
		}
		q.queued = nil
		q.settling = nil
		for _, job := range q.jobs {
			if job.cancel != nil {
				job.cancel()
			}
		}
		q.mu.Unlock()
		for _, job := range queued {
			q.finish(job, "cancelled", "service stopped", "")
		}
		q.workerWait.Wait()
	})
}

func (s *Service) VideoThumbnailJobs() []VideoThumbnailJob { return s.videoQueue.snapshot() }
func (s *Service) CancelVideoThumbnailJob(id string) bool  { return s.videoQueue.cancelJob(id) }

func unpausedThumbnail(job *videoThumbnailJob) bool { return !job.view.Paused }

func runnableSettlingThumbnail(job *videoThumbnailJob) bool {
	return unpausedThumbnail(job) && !job.parkedBackground
}

func (job *videoThumbnailJob) advanceUpdatedAt() time.Time {
	now := time.Now().UTC()
	if !now.After(job.view.UpdatedAt) {
		now = job.view.UpdatedAt.Add(time.Nanosecond)
	}
	job.view.UpdatedAt = now
	return now
}

func (s *Service) SetVideoThumbnailPaused(id string, paused bool) (VideoThumbnailJob, bool) {
	q := s.videoQueue
	q.mu.Lock()
	job := q.ids[id]
	if job == nil || !job.view.Cancellable || isThumbnailTerminal(job.view.State) || job.view.ScanParent != "" {
		q.mu.Unlock()
		return VideoThumbnailJob{}, false
	}
	if job.view.Paused != paused {
		job.view.Paused = paused
		job.advanceUpdatedAt()
		if paused && q.background == job {
			// Release the sweep to find other files and reclaim a background
			// position when this file resumes.
			q.clearBackgroundLocked(job)
			job.parkedBackground = true
			close(job.done)
			job.done = make(chan struct{})
			if job.view.State == "queued" {
				q.removeQueuedLocked(job)
				job.view.State = "settling"
				q.settling = append(q.settling, job)
			}
		}
		if paused && job.cancel != nil {
			job.retryAfterPause = true
			job.cancel()
		}
		q.publishLocked(q.snapshotLocked(job))
	}
	view := q.snapshotLocked(job)
	q.mu.Unlock()
	q.signalSettler()
	q.signal()
	return view, true
}
func (s *Service) SubscribeVideoThumbnails() (<-chan VideoThumbnailJob, func()) {
	return s.videoQueue.subscribe()
}
