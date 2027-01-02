package operations

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/taskcontrol"
)

type State string

const (
	StateQueued        State = "queued"
	StatePreparing     State = "preparing"
	StateAwaitingInput State = "awaiting_input"
	StateRunning       State = "running"
	StateCancelling    State = "cancelling"
	StateCleaningUp    State = "cleaning_up"
	StateCompleted     State = "completed"
	StateFailed        State = "failed"
	StateCancelled     State = "cancelled"
	StateInterrupted   State = "interrupted"
)

type ProgressUnit string

const (
	ProgressUnitBytes   ProgressUnit = "bytes"
	ProgressUnitItems   ProgressUnit = "items"
	ProgressUnitPercent ProgressUnit = "percent"
)

type Operation struct {
	Elevated       bool            `json:"elevated,omitempty"`
	ElevationEnded bool            `json:"elevation_ended,omitempty"`
	UndoExpiresAt  *time.Time      `json:"undo_expires_at,omitempty"`
	UndoData       json.RawMessage `json:"-"`
	UndoAvailable  bool            `json:"undo_available,omitempty"`
	UndoReason     string          `json:"undo_reason,omitempty"`
	Paused         bool            `json:"paused"`
	WorkerPaused   bool            `json:"worker_suspended,omitempty"`
	Input          json.RawMessage `json:"input,omitempty"`
	FolderCheck    *FolderCheck    `json:"folder_check,omitempty"`
	SizeRollupRoot string          `json:"size_rollup_root,omitempty"`
	ID             string          `json:"id"`
	AttemptID      string          `json:"attempt_id,omitempty"`
	Kind           string          `json:"kind"`
	Sources        []string        `json:"sources,omitempty"`
	SkippedSources []string        `json:"skipped_sources,omitempty"`
	Destination    string          `json:"destination,omitempty"`
	State          State           `json:"state"`
	Phase          string          `json:"phase,omitempty"`
	Message        string          `json:"message,omitempty"`
	Error          string          `json:"error,omitempty"`
	ErrorCode      string          `json:"error_code,omitempty"`
	ElevationRetry json.RawMessage `json:"elevation_retry,omitempty"`
	Diagnostics    []Diagnostic    `json:"diagnostics,omitempty"`
	ProgressDone   int64           `json:"progress_done"`
	ProgressTotal  int64           `json:"progress_total"`
	ProgressUnit   ProgressUnit    `json:"progress_unit,omitempty"`
	BytesDone      int64           `json:"bytes_done"`
	BytesTotal     int64           `json:"bytes_total"`
	BytesPerSecond *int64          `json:"bytes_per_second,omitempty"`
	ItemsPerSecond *float64        `json:"items_per_second,omitempty"`
	ETASeconds     *int64          `json:"eta_seconds,omitempty"`
	ItemsDone      int64           `json:"items_done"`
	ItemsTotal     int64           `json:"items_total"`
	QueuePosition  int             `json:"queue_position,omitempty"`
	Cancellable    bool            `json:"cancellable"`
	CleanupPolicy  string          `json:"cleanup_policy,omitempty"`
	CleanupError   string          `json:"cleanup_error,omitempty"`
	StartedAt      time.Time       `json:"started_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	FinishedAt     *time.Time      `json:"finished_at,omitempty"`

	// UpcomingFolderChecks is live scheduler state and isn't stored in history.
	UpcomingFolderChecks []string `json:"upcoming_folder_checks,omitempty"`
	// MaintenanceYielded means the refresh has started and is between batches.
	MaintenanceYielded bool `json:"maintenance_yielded,omitempty"`
}

type ProgressUpdate struct {
	Phase         string
	Message       string
	ProgressDone  int64
	ProgressTotal int64
	ProgressUnit  ProgressUnit
	BytesDone     int64
	BytesTotal    int64
	ItemsDone     int64
	ItemsTotal    int64
	FolderCheck   *FolderCheck
	RollupRoot    string

	UpcomingFolderChecks []string
}

type FolderCheck struct {
	Folder  string `json:"folder"`
	Reason  string `json:"reason"`
	Changed string `json:"changed,omitempty"`
}

type Diagnostic struct {
	Phase   string `json:"phase,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Warning bool   `json:"warning,omitempty"`
}

func (r Reporter) Warn(phase, detail string) {
	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()
	if rec := r.manager.records[r.id]; rec != nil && activeState(rec.op.State) && len(rec.op.Diagnostics) < 8 {
		rec.op.Diagnostics = append(rec.op.Diagnostics, Diagnostic{Phase: phase, Detail: detail, Warning: true})
		rec.op.advanceUpdatedAt(time.Now())
		r.manager.persistLocked(rec, false)
		r.manager.broadcastLocked(rec.op)
	}
}

// advanceUpdatedAt keeps responses and realtime updates ordered even if the
// system clock steps backwards.
func (op *Operation) advanceUpdatedAt(now time.Time) time.Time {
	now = now.UTC()
	if !now.After(op.UpdatedAt) {
		now = op.UpdatedAt.Add(time.Nanosecond)
	}
	op.UpdatedAt = now
	return now
}

type Reporter struct {
	manager *Manager
	id      string
	ctx     context.Context
}

var ErrAwaitingInput = errors.New("task awaiting input")

func (r Reporter) SetSkippedSources(sources []string) {
	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()
	if rec := r.manager.records[r.id]; rec != nil && len(sources) > len(rec.op.SkippedSources) {
		rec.op.SkippedSources = append([]string(nil), sources...)
		rec.op.advanceUpdatedAt(time.Now())
		r.manager.persistLocked(rec, false)
		r.manager.broadcastLocked(rec.op)
	}
}

func (r Reporter) SetInput(input any) error {
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()
	if rec := r.manager.records[r.id]; rec != nil {
		rec.op.Input = data
	}
	return nil
}

func (r Reporter) ID() string {
	return r.id
}

// BeginPublishing closes the cancellation window before saving completed output.
func (r Reporter) BeginPublishing() error {
	return r.BeginFinalizing("Saving archive")
}

func (r Reporter) BeginFinalizing(message string) error {
	for {
		if err := taskcontrol.Wait(r.ctx); err != nil {
			return err
		}
		m := r.manager
		m.mu.Lock()
		rec := m.records[r.id]
		if m.closed || rec == nil || rec.op.State != StateRunning || !rec.op.Cancellable {
			m.mu.Unlock()
			return context.Canceled
		}
		if rec.op.Paused {
			m.mu.Unlock()
			continue
		}
		rec.op.Cancellable = false
		rec.op.Phase = "publishing"
		rec.op.Message = message
		rec.finalizing = true
		rec.op.advanceUpdatedAt(time.Now())
		m.persistLocked(rec, true)
		m.broadcastLocked(rec.op)
		m.mu.Unlock()
		return nil
	}
}

func (r Reporter) SetState(state State, phase, message string) {
	if r.ctx != nil && taskcontrol.Wait(r.ctx) != nil {
		return
	}
	r.manager.setStatus(r.id, state, phase, message)
}

func (r Reporter) Update(bytesDone, bytesTotal, itemsDone, itemsTotal int64, message string) {
	r.UpdatePhase("", bytesDone, bytesTotal, itemsDone, itemsTotal, message)
}

func (r Reporter) UpdatePhase(phase string, bytesDone, bytesTotal, itemsDone, itemsTotal int64, message string) {
	done, total, unit := primaryProgress(bytesDone, bytesTotal, itemsDone, itemsTotal)
	r.Report(ProgressUpdate{
		Phase: phase, Message: message,
		ProgressDone: done, ProgressTotal: total, ProgressUnit: unit,
		BytesDone: bytesDone, BytesTotal: bytesTotal,
		ItemsDone: itemsDone, ItemsTotal: itemsTotal,
	})
}

func (r Reporter) Report(update ProgressUpdate) {
	if r.ctx != nil && taskcontrol.Wait(r.ctx) != nil {
		return
	}
	r.manager.updateProgress(r.id, update)
}

func (r Reporter) ManagedSizeJobWaiting() bool {
	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()
	for _, id := range r.manager.queue {
		rec := r.manager.records[id]
		if rec != nil && rec.op.Kind == ManagedSizeJobKind && rec.op.State == StateQueued && !rec.op.Paused {
			return true
		}
	}
	return false
}

func primaryProgress(bytesDone, bytesTotal, itemsDone, itemsTotal int64) (int64, int64, ProgressUnit) {
	if bytesTotal > 0 {
		return bytesDone, bytesTotal, ProgressUnitBytes
	}
	if itemsTotal > 0 {
		return itemsDone, itemsTotal, ProgressUnitItems
	}
	return 0, 0, ""
}

type RunFunc func(context.Context, Reporter) error
type CleanupFunc func(context.Context, Operation) error

// ErrUseRegularQueue stops an early run before it needs a regular worker slot.
var ErrUseRegularQueue = errors.New("task needs a regular worker slot")

// ErrYieldMaintenance returns a maintenance job to the queue after a checkpoint.
var ErrYieldMaintenance = errors.New("maintenance batch checkpointed")

type TaskOptions struct {
	UndoSource string
	// OnFinish releases resources on every terminal path and must not call Manager.
	OnFinish      func()
	InputHandler  func(json.RawMessage) error
	Cancellable   bool
	CleanupPolicy string
	Cleanup       CleanupFunc
	// Paths are resolved filesystem paths touched by a scheduled task. An empty
	// list means the task's paths are unknown to the early scheduler.
	Paths []string
	// RelatedPath matches additional resolved paths that belong to the task.
	// It runs under the scheduler lock and must not perform filesystem IO.
	RelatedPath func(string) bool
	RunEarly    RunFunc
}

type record struct {
	undoCleanup        func()
	onFinish           func()
	externalProgressAt time.Time
	control            *taskcontrol.Control
	inputHandler       func(json.RawMessage) error
	op                 Operation
	run                RunFunc
	runEarly           RunFunc
	paths              []string
	relatedPath        func(string) bool
	yieldedSlot        bool
	individuallyPaused bool
	finalizing         bool
	cleanup            CleanupFunc
	cancel             context.CancelFunc
	external           bool
	clientFailure      bool
	lastBroadcast      time.Time
	lastPersistence    time.Time
	rateSamples        []transferRateSample
	rateUnit           ProgressUnit
	rateHeartbeat      bool
}

type Manager struct {
	undoDir               string
	undoTemporary         bool
	undoTimer             *time.Timer
	undoOwner             string
	historyCleanup        func(Operation) error
	mu                    sync.Mutex
	records               map[string]*record
	subs                  map[chan Operation]taskSubscriber
	queue                 []string
	store                 *Store
	maxKeep               int
	maxConcurrent         int
	automaticID           string
	maintenance           map[string]string
	maintenanceSuspension MaintenanceSuspension
	manualID              string
	earlyID               string
	closed                bool
	wg                    sync.WaitGroup

	elevationDeadline time.Time
}

func New(maxKeep int) *Manager {
	return newManager(nil, maxKeep, 2)
}

func (m *Manager) HasDurableStore() bool { return m.store != nil }

func Open(databasePath string, maxKeep, maxConcurrent int) (*Manager, error) {
	store, err := OpenStore(databasePath)
	if err != nil {
		return nil, err
	}
	manager := newManager(store, maxKeep, maxConcurrent)
	if err := manager.clearInterruptedManagedSizeScans(); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := manager.loadMaintenanceSuspension(); err != nil {
		_ = store.Close()
		return nil, err
	}
	manager.undoDir = filepath.Join(filepath.Dir(databasePath), "undo-journals")
	if err := os.MkdirAll(manager.undoDir, 0700); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := os.Chmod(manager.undoDir, 0700); err != nil {
		_ = store.Close()
		return nil, err
	}
	manager.undoOwner, err = store.currentUndo()
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := manager.restoreTaskHistory(); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := manager.recoverUndo(); err != nil {
		_ = store.Close()
		return nil, err
	}
	manager.trimLocked()
	return manager, nil
}

func newManager(store *Store, maxKeep, maxConcurrent int) *Manager {
	if maxKeep <= 0 {
		maxKeep = 50
	}
	if maxConcurrent <= 0 {
		maxConcurrent = 2
	}
	return &Manager{
		records:       make(map[string]*record),
		subs:          make(map[chan Operation]taskSubscriber),
		store:         store,
		maxKeep:       maxKeep,
		maxConcurrent: maxConcurrent,
		maintenance:   make(map[string]string),
	}
}

// SetElevationDeadline limits admission to the lifetime of the elevated worker.
func (m *Manager) SetElevationDeadline(deadline time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.elevationDeadline = deadline
}

func (m *Manager) acceptsWorkLocked() bool {
	return !m.closed && (m.elevationDeadline.IsZero() || time.Now().Before(m.elevationDeadline))
}

func (m *Manager) Start(kind string, sources []string, destination string, run RunFunc) Operation {
	return m.StartTask(kind, sources, destination, TaskOptions{
		Cancellable:   true,
		CleanupPolicy: "Incomplete output is removed; completed items are retained.",
	}, run)
}

func (m *Manager) StartTask(kind string, sources []string, destination string, options TaskOptions, run RunFunc) Operation {
	id := newID()
	now := time.Now().UTC()
	op := Operation{
		ID:            id,
		Kind:          kind,
		Sources:       append([]string(nil), sources...),
		Destination:   destination,
		State:         StateQueued,
		Phase:         "queued",
		Message:       "Queued",
		Cancellable:   options.Cancellable,
		CleanupPolicy: options.CleanupPolicy,
		StartedAt:     now,
		UpdatedAt:     now,
	}

	m.mu.Lock()
	op.Elevated = !m.elevationDeadline.IsZero()
	accepting := m.acceptsWorkLocked()
	if IsMaintenanceJob(kind) && accepting {
		for _, rec := range m.records {
			if rec.op.Kind == kind && activeState(rec.op.State) && slices.Equal(rec.op.Sources, sources) {
				result := cloneOperation(rec.op)
				m.mu.Unlock()
				return result
			}
		}
	}
	if !accepting {
		if options.OnFinish != nil {
			options.OnFinish()
		}
		op.State = StateFailed
		op.Error = string(clienterror.Unavailable)
		op.Cancellable = false
		op.FinishedAt = timePointer(now)
		m.mu.Unlock()
		return op
	}
	if options.UndoSource != "" && !m.undoAvailableLocked(options.UndoSource) {
		m.mu.Unlock()
		if options.OnFinish != nil {
			options.OnFinish()
		}
		op.State, op.Phase, op.Error, op.Cancellable = StateFailed, "failed", UndoUnavailable, false
		op.FinishedAt = timePointer(now)
		return op
	}
	owner := ""
	if kind == "copy" || kind == "move" {
		owner = id
	}
	undoReason := undoReplaced
	if options.UndoSource != "" {
		undoReason = undoClaimed
	}
	control := taskcontrol.New()
	op.Paused = m.maintenanceSuspension.paused(kind)
	op.WorkerPaused = op.Paused
	_ = control.SetPaused(op.Paused)
	if err := m.admitLocked(op, owner, undoReason); err != nil {
		op = rejectAdmission(op, err)
		rec := &record{op: op}
		m.records[id] = rec
		m.persistLocked(rec, true)
		m.trimLocked()
		m.broadcastLocked(rec.op)
		m.mu.Unlock()
		if options.OnFinish != nil {
			options.OnFinish()
		}
		return op
	}
	rec := &record{op: op, run: run, runEarly: options.RunEarly, paths: options.Paths, relatedPath: options.RelatedPath, cleanup: options.Cleanup, inputHandler: options.InputHandler, control: control, onFinish: options.OnFinish, lastPersistence: now}
	m.records[id] = rec
	m.queue = append(m.queue, id)
	m.refreshQueuePositionsLocked()
	m.trimLocked()
	m.broadcastLocked(rec.op)
	m.scheduleLocked()
	result := cloneOperation(rec.op)
	m.mu.Unlock()
	return result
}

func (m *Manager) admitLocked(op Operation, owner, undoReason string) error {
	var undoOwner *string
	if changesUserFiles(op.Kind) {
		undoOwner = &owner
	}
	if m.store != nil {
		if err := m.store.upsert(op, true, undoOwner); err != nil {
			return err
		}
	}
	if undoOwner != nil {
		m.applyUndoOwnerLocked(owner, undoReason)
	}
	return nil
}

func rejectAdmission(op Operation, err error) Operation {
	slog.Error("admit task", "id", op.ID, "kind", op.Kind, "err", err)
	op.State, op.Phase, op.Error, op.Cancellable = StateFailed, "failed", string(clienterror.Unavailable), false
	op.Message = "Could not queue task"
	detail := "WebFile could not save the task before starting it."
	if errors.Is(err, errAdmissionUndo) {
		detail = "WebFile could not update its Undo history before starting this task."
	}
	if reason := clienterror.Diagnostic(err); reason != "" {
		detail += " " + reason
	}
	op.Diagnostics = []Diagnostic{{Phase: "queued", Detail: detail}}
	op.FinishedAt = timePointer(op.UpdatedAt)
	return op
}

func (m *Manager) UpsertExternal(id, kind string, sources []string, destination string, state State, bytesDone, bytesTotal, itemsDone, itemsTotal int64, message, errText string, requestedAttempt ...string) Operation {
	m.mu.Lock()
	defer m.mu.Unlock()
	if activeState(state) && !m.acceptsWorkLocked() {
		return Operation{ID: id, Kind: kind, State: StateFailed, Error: "This worker is no longer accepting new tasks."}
	}
	attempt := newID()
	if len(requestedAttempt) > 0 && requestedAttempt[0] != "" {
		attempt = requestedAttempt[0]
	}
	return m.upsertExternalLocked(id, kind, sources, destination, state, bytesDone, bytesTotal, itemsDone, itemsTotal, message, errText, attempt)
}

// QueueExternal registers browser-driven work without occupying a worker slot.
// An existing active attempt must not be replaced by another selected batch.
func (m *Manager) QueueExternal(id, kind string, sources []string, destination string, bytesDone, bytesTotal int64, attempt string) (Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.acceptsWorkLocked() {
		return Operation{}, false
	}
	if rec := m.records[id]; rec != nil && activeState(rec.op.State) {
		return cloneOperation(rec.op), false
	}
	return m.upsertExternalLocked(id, kind, sources, destination, StateQueued, bytesDone, bytesTotal, 0, 1, "Queued", "", attempt), true
}

// StartExternal fences the transition against cancellation and newer attempts.
func (m *Manager) StartExternal(id, attempt, message string) (Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if !m.acceptsWorkLocked() || rec == nil || !rec.external || attempt == "" || rec.op.AttemptID != attempt || rec.op.State != StateQueued {
		return Operation{}, false
	}
	op := rec.op
	return m.upsertExternalLocked(id, op.Kind, op.Sources, op.Destination, StateRunning, op.BytesDone, op.BytesTotal, op.ItemsDone, op.ItemsTotal, message, "", attempt), true
}

func (m *Manager) upsertExternalLocked(id, kind string, sources []string, destination string, state State, bytesDone, bytesTotal, itemsDone, itemsTotal int64, message, errText, attempt string) Operation {
	now := time.Now().UTC()
	rec := m.records[id]
	newAttempt := rec == nil || rec.op.AttemptID != attempt
	previousState := State("")
	if rec == nil {
		rec = &record{op: Operation{ID: id, Kind: kind, Sources: append([]string(nil), sources...), Destination: destination, StartedAt: now}, external: true}
	} else {
		previousState = rec.op.State
	}
	op := rec.op
	op.AttemptID = attempt
	op.Elevated = !m.elevationDeadline.IsZero()
	op.Diagnostics = nil
	op.Kind = kind
	op.Sources = append([]string(nil), sources...)
	op.Destination = destination
	op.State, op.Phase = state, string(state)
	op.BytesDone, op.BytesTotal = bytesDone, bytesTotal
	op.ProgressDone, op.ProgressTotal, op.ProgressUnit = primaryProgress(bytesDone, bytesTotal, itemsDone, itemsTotal)
	op.ItemsDone, op.ItemsTotal = itemsDone, itemsTotal
	op.Message, op.Error = message, clienterror.Stored(errText)
	op.ErrorCode = ""
	op.ElevationRetry = nil
	op.advanceUpdatedAt(now)
	op.Cancellable = rec.cancel != nil && activeState(state)
	op.FinishedAt = nil
	if terminalState(state) {
		op.Paused, op.Cancellable = false, false
		op.FinishedAt = timePointer(op.UpdatedAt)
	}
	if newAttempt {
		if err := m.admitLocked(op, "", undoReplaced); err != nil {
			return rejectAdmission(op, err)
		}
		rec.lastPersistence = now
	}
	m.records[id] = rec
	rec.external = true
	rec.clientFailure = false
	if newAttempt || previousState != state {
		resetTransferRate(rec)
	}
	op.BytesPerSecond, op.ItemsPerSecond, op.ETASeconds = rec.op.BytesPerSecond, rec.op.ItemsPerSecond, rec.op.ETASeconds
	rec.op = op
	if errText != "" {
		slog.Error("external task failed", "id", id, "kind", kind, "err", errText)
	}
	rec.externalProgressAt = rec.op.UpdatedAt
	m.updateTaskMetricsLocked(rec, now)
	if !newAttempt {
		m.persistLocked(rec, previousState != state)
	}
	m.trimLocked()
	m.broadcastLocked(rec.op)
	return cloneOperation(rec.op)
}

// AdvanceExternal cannot revive a stopped upload or overwrite a newer retry.
// Confirmed publication may still win a race with a client reporting a lost response.
func (m *Manager) AdvanceExternal(op Operation, attempt string) (Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[op.ID]
	if rec == nil || !rec.external {
		return Operation{}, false
	}
	if rec.op.AttemptID != attempt || (rec.op.State != StateRunning && !(rec.clientFailure && op.State == StateCompleted)) {
		return cloneOperation(rec.op), false
	}
	return m.upsertExternalLocked(op.ID, op.Kind, op.Sources, op.Destination, op.State, op.BytesDone, op.BytesTotal, op.ItemsDone, op.ItemsTotal, op.Message, op.Error, attempt), true
}

// ReportExternalFailure handles failures outside the worker, including proxy
// rejections. stop must preserve staging and must not call back into Manager.
func (m *Manager) ReportExternalFailure(id, attempt string, stop func(string)) (Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if id == "" && attempt != "" {
		rec = m.uploadAttemptLocked(attempt)
	}
	if rec == nil || !rec.external || rec.op.Kind != "upload" {
		return Operation{}, false
	}
	if attempt != "" && rec.op.AttemptID == attempt && (rec.op.State == StateRunning || rec.op.State == StateQueued) {
		if stop != nil {
			stop(rec.op.ID)
		}
		m.failExternalLocked(rec, "failed", clienterror.New("upload request failed outside the worker", clienterror.Incomplete))
		rec.clientFailure = true
	}
	return cloneOperation(rec.op), true
}

func (m *Manager) GetUploadAttempt(attempt string) (Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec := m.uploadAttemptLocked(attempt); rec != nil {
		return cloneOperation(rec.op), true
	}
	return Operation{}, false
}

func (m *Manager) uploadAttemptLocked(attempt string) *record {
	for _, candidate := range m.records {
		if candidate.external && candidate.op.Kind == "upload" && candidate.op.AttemptID == attempt {
			return candidate
		}
	}
	return nil
}

// FailExternal preserves cancellation and newer upload attempts when an older
// HTTP request finishes with an error. Staging is owned by the upload manager.
func (m *Manager) FailExternal(id string, observed time.Time, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	// Status heartbeats and Pause/Resume may advance UpdatedAt without any new
	// upload data. Only a newer upload result/attempt invalidates this error.
	if rec == nil || !rec.external || rec.op.State != StateRunning || rec.externalProgressAt.After(observed) {
		return
	}
	m.failExternalLocked(rec, "failed", err)
}

// ExpireUpload holds the task lock until the upload manager has rechecked and
// removed the idle checkpoint. Concurrent retry admission sees one outcome.
func (m *Manager) ExpireUpload(id string, discard func() (bool, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed, err := discard()
	if err != nil || !removed {
		return err
	}
	rec := m.records[id]
	if rec != nil && rec.op.Kind == "upload" {
		switch rec.op.State {
		case StateQueued, StateRunning, StateFailed, StateInterrupted:
			rec.clientFailure = false
			m.failExternalLocked(rec, "expired", clienterror.WithDiagnostic(clienterror.New("upload checkpoint expired", clienterror.UploadExpired),
				"The upload expired after seven days without activity. Select the file again to restart it."))
		}
	}
	return nil
}

func (m *Manager) failExternalLocked(rec *record, phase string, err error) {
	rec.op.Paused = false
	diagnostic := Diagnostic{Phase: rec.op.Phase, Detail: clienterror.Diagnostic(err)}
	updatedAt := rec.op.advanceUpdatedAt(time.Now())
	if !terminalState(rec.op.State) {
		rec.op.State = StateFailed
		rec.op.FinishedAt = timePointer(updatedAt)
		rec.op.Diagnostics = []Diagnostic{diagnostic}
	} else {
		diagnostic.Phase = phase
		rec.op.Diagnostics = append(rec.op.Diagnostics, diagnostic)
	}
	rec.op.Phase = phase
	slog.Error("external task failed", "id", rec.op.ID, "kind", rec.op.Kind, "err", err)
	rec.op.Error, rec.op.Message = clienterror.Text(err), "Upload stopped"
	rec.op.ErrorCode = clienterror.Code(err)
	rec.op.Cancellable, rec.cancel = false, nil
	resetTransferRate(rec)
	m.persistLocked(rec, true)
	m.broadcastLocked(rec.op)
	m.trimLocked()
}

func (m *Manager) SetExternalCancel(id string, cancel context.CancelFunc) (Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if rec == nil || !rec.external || terminalState(rec.op.State) {
		return Operation{}, false
	}
	rec.cancel = cancel
	rec.op.Cancellable = true
	m.persistLocked(rec, false)
	m.broadcastLocked(rec.op)
	return cloneOperation(rec.op), true
}

func (m *Manager) List() []Operation {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	_ = m.expireUndoLocked(now)
	cutoff := now.Add(-thumbnailFailureLifetime)
	out := make([]Operation, 0, len(m.records))
	for _, rec := range m.records {
		if IsOperationJob(rec.op.Kind) && terminalState(rec.op.State) && rec.op.UpdatedAt.Before(cutoff) {
			continue
		}
		out = append(out, cloneOperation(rec.op))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out
}

func (m *Manager) Get(id string) (Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.expireUndoLocked(time.Now().UTC())
	rec := m.records[id]
	if rec == nil {
		return Operation{}, false
	}
	return cloneOperation(rec.op), true
}

func (m *Manager) SubmitInput(id string, data json.RawMessage) (Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if !m.acceptsWorkLocked() || rec == nil || rec.op.State != StateAwaitingInput || rec.cancel != nil || rec.inputHandler == nil {
		return Operation{}, errors.New("task is not waiting for a decision")
	}
	if err := rec.inputHandler(data); err != nil {
		return Operation{}, err
	}
	rec.op.Input = nil
	rec.op.State = StateQueued
	rec.op.Phase = "queued"
	rec.op.Message = "Decision accepted; queued to continue"
	rec.op.advanceUpdatedAt(time.Now())
	m.queue = append(m.queue, id)
	m.refreshQueuePositionsLocked()
	m.persistLocked(rec, true)
	m.broadcastLocked(rec.op)
	m.scheduleLocked()
	return cloneOperation(rec.op), nil
}

func (m *Manager) MarkArtifactDownloaded(id string) (Operation, bool) {
	return m.markArchiveArtifact(id, "downloaded", "Downloaded · temporary archive removed")
}

func (m *Manager) MarkArtifactUnavailable(id string) (Operation, bool) {
	return m.markArchiveArtifact(id, "unavailable", "Temporary archive is no longer available")
}

func (m *Manager) markArchiveArtifact(id, phase, message string) (Operation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if rec == nil || rec.op.Kind != "archive" || rec.op.State != StateCompleted {
		return Operation{}, false
	}
	if rec.op.Phase == phase && rec.op.Message == message {
		return cloneOperation(rec.op), true
	}
	rec.op.Phase = phase
	rec.op.Message = message
	rec.op.advanceUpdatedAt(time.Now())
	m.persistLocked(rec, true)
	rec.lastBroadcast = time.Now()
	m.broadcastLocked(rec.op)
	return cloneOperation(rec.op), true
}

func (m *Manager) ClearHistory() (int, error) {
	return m.clearHistory(false)
}

func (m *Manager) ClearFileTaskHistory() (int, error) {
	return m.clearHistory(true)
}

func (m *Manager) clearHistory(fileTasksOnly bool) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	remove := func(rec *record) bool {
		return terminalState(rec.op.State) && (!fileTasksOnly || !IsOperationJob(rec.op.Kind))
	}
	if owner := m.records[m.undoOwner]; owner != nil && remove(owner) {
		if err := m.advanceUndoLocked(""); err != nil {
			return 0, err
		}
	}
	if m.historyCleanup != nil {
		for _, rec := range m.records {
			if remove(rec) {
				if err := m.historyCleanup(cloneOperation(rec.op)); err != nil {
					return 0, err
				}
			}
		}
	}

	if m.store != nil {
		if _, err := m.store.clearHistory(fileTasksOnly); err != nil {
			return 0, err
		}
	}
	removed := 0
	for id, rec := range m.records {
		if remove(rec) {
			delete(m.records, id)
			removed++
		}
	}
	return removed, nil
}

func (m *Manager) RemoveHistory(id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec := m.records[id]
	if rec == nil || !terminalState(rec.op.State) {
		return false, nil
	}
	if id == m.undoOwner {
		if err := m.advanceUndoLocked(""); err != nil {
			return false, err
		}
	}
	m.discardJournalLocked(rec)
	if m.historyCleanup != nil {
		if err := m.historyCleanup(cloneOperation(rec.op)); err != nil {
			return false, err
		}
	}
	if m.store != nil {
		removed, err := m.store.RemoveHistory(id)
		if err != nil || !removed {
			return false, err
		}
	}
	delete(m.records, id)
	return true, nil
}

func (m *Manager) Subscribe() (<-chan Operation, func()) {
	return m.subscribe(taskSubscriber{})
}

type taskSubscriber struct {
	queueChanged chan struct{}
	overflow     chan struct{}
}

// SubscribeRealtime separates changes to queue positions from task states and
// lets a lagging subscriber know when it needs a fresh task snapshot.
func (m *Manager) SubscribeRealtime() (updates <-chan Operation, queueChanged, overflow <-chan struct{}, cancel func()) {
	sub := taskSubscriber{queueChanged: make(chan struct{}, 1), overflow: make(chan struct{}, 1)}
	updates, cancel = m.subscribe(sub)
	return updates, sub.queueChanged, sub.overflow, cancel
}

func (m *Manager) subscribe(sub taskSubscriber) (<-chan Operation, func()) {
	ch := make(chan Operation, 32)
	m.mu.Lock()
	m.subs[ch] = sub
	m.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.subs, ch)
			close(ch)
			if sub.queueChanged != nil {
				close(sub.queueChanged)
				close(sub.overflow)
			}
			m.mu.Unlock()
		})
	}
	return ch, cancel
}

func (m *Manager) updateProgress(id string, p ProgressUpdate) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if rec == nil || terminalState(rec.op.State) || rec.op.State == StateCancelling || rec.op.State == StateCleaningUp {
		return
	}
	now := time.Now()
	stateChanged := rec.op.State != StateRunning
	phaseChanged := p.Phase != "" && rec.op.Phase != p.Phase
	unitChanged := rec.op.ProgressUnit != p.ProgressUnit
	rec.op.State = StateRunning
	rec.op.ProgressDone = maxInt64(0, p.ProgressDone)
	rec.op.ProgressTotal = maxInt64(0, p.ProgressTotal)
	rec.op.ProgressUnit = p.ProgressUnit
	rec.op.BytesDone = maxInt64(0, p.BytesDone)
	rec.op.BytesTotal = maxInt64(0, p.BytesTotal)
	rec.op.ItemsDone = maxInt64(0, p.ItemsDone)
	rec.op.ItemsTotal = maxInt64(0, p.ItemsTotal)
	if p.Phase != "" {
		rec.op.Phase = p.Phase
	}
	rec.op.Message = p.Message
	if p.FolderCheck != nil {
		check := *p.FolderCheck
		rec.op.FolderCheck = &check
		rec.op.UpcomingFolderChecks = slices.Clone(p.UpcomingFolderChecks)
	}
	if p.RollupRoot != "" {
		rec.op.SizeRollupRoot = p.RollupRoot
	}
	rec.op.advanceUpdatedAt(now)
	m.updateTaskMetricsLocked(rec, now)

	// Per-file copy/flush/publish transitions are telemetry, not durable task
	// state changes. Persist and broadcast them at the normal progress cadence.
	// Conflict, cancellation and completion use their immediate state paths.
	transferProgress := (rec.op.Kind == "copy" || rec.op.Kind == "move") && transferIOPhase(p.Phase)
	changed := stateChanged || unitChanged || phaseChanged && !transferProgress
	terminalProgress := !transferProgress && p.ProgressTotal > 0 && p.ProgressDone >= p.ProgressTotal
	if changed || terminalProgress || time.Since(rec.lastPersistence) >= time.Second {
		m.persistLocked(rec, changed)
	}
	if changed || terminalProgress || time.Since(rec.lastBroadcast) >= 100*time.Millisecond {
		rec.lastBroadcast = time.Now()
		m.broadcastLocked(rec.op)
	}
}

func transferIOPhase(phase string) bool {
	switch phase {
	case "copying", "flushing", "publishing", "removing_source":
		return true
	}
	return false
}

func (m *Manager) setStatus(id string, state State, phase, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.records[id]
	if rec == nil || terminalState(rec.op.State) || rec.op.State == StateCancelling || rec.op.State == StateCleaningUp {
		return
	}
	changed := rec.op.State != state || rec.op.Phase != phase || rec.op.Message != message
	if !changed {
		return
	}
	phaseChanged := rec.op.Phase != phase
	rec.op.State = state
	rec.op.Phase = phase
	rec.op.Message = message
	if phaseChanged {
		rec.op.ProgressDone, rec.op.ProgressTotal, rec.op.ProgressUnit = 0, 0, ""
		rec.op.BytesDone, rec.op.BytesTotal = 0, 0
		rec.op.ItemsDone, rec.op.ItemsTotal = 0, 0
		resetTransferRate(rec)
	}
	rec.op.advanceUpdatedAt(time.Now())
	m.persistLocked(rec, true)
	rec.lastBroadcast = time.Now()
	m.broadcastLocked(rec.op)
}

func (m *Manager) persistLocked(rec *record, stateChanged bool) {
	if m.store == nil {
		return
	}
	if err := m.store.Upsert(rec.op, stateChanged); err != nil {
		slog.Error("persist task", slog.String("id", rec.op.ID), slog.String("err", err.Error()))
		return
	}
	rec.lastPersistence = time.Now()
}

func (m *Manager) broadcastLocked(op Operation) {
	if len(m.subs) == 0 {
		return
	}
	snapshot := cloneOperation(op)
	for ch, sub := range m.subs {
		select {
		case ch <- snapshot:
		default:
			select {
			case <-ch:
				signalTaskUpdate(sub.overflow)
			default:
			}
			select {
			case ch <- snapshot:
			default:
			}
		}
	}
}

func signalTaskUpdate(signal chan struct{}) {
	select {
	case signal <- struct{}{}:
	default:
	}
}

func (m *Manager) updateTransferRate(id string) {
	ticker := time.NewTicker(transferRateHeartbeat)
	defer ticker.Stop()
	for range ticker.C {
		m.mu.Lock()
		now := time.Now()
		rec := m.records[id]
		if rec == nil || terminalState(rec.op.State) || len(rec.rateSamples) == 0 {
			if rec != nil {
				rec.rateHeartbeat = false
			}
			m.mu.Unlock()
			return
		}
		// Include time spent waiting for disk or the next upload chunk.
		m.updateTaskMetricsLocked(rec, now)
		rec.op.advanceUpdatedAt(now)
		m.broadcastLocked(rec.op)
		m.mu.Unlock()
	}
}

func resetTransferRate(rec *record) {
	rec.op.BytesPerSecond = nil
	rec.op.ItemsPerSecond = nil
	rec.op.ETASeconds = nil
	rec.rateSamples = nil
	rec.rateUnit = ""
}

func (m *Manager) trimLocked() {
	finished := make([]*record, 0)
	cutoff := time.Now().Add(-thumbnailFailureLifetime)
	for _, rec := range m.records {
		if terminalState(rec.op.State) {
			if !IsOperationJob(rec.op.Kind) {
				finished = append(finished, rec)
			} else if rec.op.UpdatedAt.Before(cutoff) {
				if m.store != nil {
					if _, err := m.store.RemoveHistory(rec.op.ID); err != nil {
						slog.Error("expire maintenance job", "id", rec.op.ID, "err", err)
						continue
					}
				}
				delete(m.records, rec.op.ID)
			}
		}
	}
	if len(finished) <= m.maxKeep {
		return
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].op.UpdatedAt.Before(finished[j].op.UpdatedAt) })
	remaining := len(finished)
	cleanupFailed := false
	for _, rec := range finished {
		if remaining <= m.maxKeep {
			break
		}
		if rec.op.ID == m.undoOwner {
			continue
		}
		m.discardJournalLocked(rec)
		if m.historyCleanup != nil {
			if err := m.historyCleanup(cloneOperation(rec.op)); err != nil {
				slog.Error("clean evicted task artifacts", slog.String("id", rec.op.ID), slog.String("err", err.Error()))
				cleanupFailed = true
				continue
			}
		}
		if m.store != nil {
			if _, err := m.store.RemoveHistory(rec.op.ID); err != nil {
				slog.Error("remove evicted task", slog.String("id", rec.op.ID), slog.String("err", err.Error()))
				cleanupFailed = true
				continue
			}
		}
		delete(m.records, rec.op.ID)
		remaining--
	}
	if m.store != nil && !cleanupFailed {
		if err := m.store.Trim(m.maxKeep); err != nil {
			slog.Error("trim task history", slog.String("err", err.Error()))
		}
	}
}

// SetHistoryCleanup registers artifact cleanup before history removal or eviction.
// The callback runs under the manager lock and must not call manager methods.
// A cleanup failure retains the record so a later trim can retry it.
func (m *Manager) SetHistoryCleanup(cleanup func(Operation) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.historyCleanup = cleanup
}

func activeState(state State) bool {
	return state == StateQueued || state == StatePreparing || state == StateAwaitingInput || state == StateRunning || state == StateCancelling || state == StateCleaningUp
}

func terminalState(state State) bool {
	return state == StateCompleted || state == StateFailed || state == StateCancelled || state == StateInterrupted
}

func cloneOperation(op Operation) Operation {
	out := op
	if op.UndoExpiresAt != nil {
		out.UndoExpiresAt = timePointer(*op.UndoExpiresAt)
	}
	if op.FolderCheck != nil {
		check := *op.FolderCheck
		out.FolderCheck = &check
	}
	out.UpcomingFolderChecks = slices.Clone(op.UpcomingFolderChecks)
	out.UndoData = append(json.RawMessage(nil), op.UndoData...)
	out.Input = append(json.RawMessage(nil), op.Input...)
	out.ElevationRetry = slices.Clone(op.ElevationRetry)
	out.Sources = append([]string(nil), op.Sources...)
	out.SkippedSources = append([]string(nil), op.SkippedSources...)
	out.Diagnostics = append([]Diagnostic(nil), op.Diagnostics...)
	if op.BytesPerSecond != nil {
		rate := *op.BytesPerSecond
		out.BytesPerSecond = &rate
	}
	if op.ItemsPerSecond != nil {
		rate := *op.ItemsPerSecond
		out.ItemsPerSecond = &rate
	}
	if op.ETASeconds != nil {
		seconds := *op.ETASeconds
		out.ETASeconds = &seconds
	}
	if op.FinishedAt != nil {
		finished := *op.FinishedAt
		out.FinishedAt = &finished
	}
	return out
}

func newID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return time.Now().UTC().Format("20060102T150405.000000000")
}

func timePointer(value time.Time) *time.Time {
	return &value
}

func maxInt64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}
