package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"webfile/internal/identity"
	"webfile/internal/operations"
	"webfile/internal/worker"
)

type taskQueue struct {
	process *worker.Process
	grant   elevationState
	tasks   []operations.Operation
}

func (s *MainServer) proxyUnifiedTasks(w http.ResponseWriter, r *http.Request, id identity.Identity) bool {
	const prefix = "/api/fs/operations"
	path := r.URL.Path
	uploadChunk := path == "/api/fs/uploads/chunk" && r.Method == http.MethodPut
	uploadFailure := path == "/api/fs/uploads/failure" && r.Method == http.MethodPost
	if !uploadChunk && !uploadFailure && path != prefix && !strings.HasPrefix(path, prefix+"/") {
		return false
	}
	action := strings.TrimPrefix(path, prefix)
	if action == "" && r.Method != http.MethodGet {
		// Creation still follows the permission mode of the current request.
		return false
	}
	if action == "/history" && (r.Method != http.MethodDelete || r.URL.Query().Get("scope") != "file_tasks") {
		return false
	}
	key, ok := s.opts.Sessions.Key(r)
	if !ok {
		return false
	}
	s.elevationMu.Lock()
	grants := slices.Clone(s.elevations[key])
	s.elevationMu.Unlock()
	session, _ := s.opts.State.GetSession(key)
	if len(grants) == 0 && len(session.ElevatedTasks) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	lookupURL := url.Values{}
	if uploadChunk {
		lookupURL.Set("id", "upload-"+strings.TrimSpace(r.URL.Query().Get("id")))
		lookupURL.Set("attempt_id", r.URL.Query().Get("attempt_id"))
	}
	if uploadFailure {
		var failure uploadFailureRequest
		if err := decodeJSON(r, &failure); err != nil || failure.AttemptID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "An upload attempt ID is required."})
			return true
		}
		replaceTaskRequestBody(r, failure)
		lookupURL.Set("id", failure.ID)
		lookupURL.Set("attempt_id", failure.AttemptID)
	}
	queues, err := s.readTaskQueues(ctx, id, key, grants, lookupURL.Encode())
	if err != nil && (action == "" || action == "/history") {
		writeTaskQueuesUnavailable(w)
		return true
	}
	session, _ = s.opts.State.GetSession(key)
	switch {
	case uploadChunk || uploadFailure:
		s.routeUnifiedTaskAction(w, r, id.Username, key, "/"+lookupURL.Get("id"), queues, nil, err != nil)
	case action == "":
		s.writeUnifiedTasks(w, queues, session.ElevatedTasks)
	case action == "/history":
		s.clearUnifiedTaskHistory(w, r, key, queues)
	default:
		s.routeUnifiedTaskAction(w, r, id.Username, key, action, queues, session.ElevatedTasks, err != nil)
	}
	return true
}

func (s *MainServer) readTaskQueues(ctx context.Context, id identity.Identity, key string, grants []elevationState, query string) ([]taskQueue, error) {
	queues := make([]taskQueue, len(grants)+1)
	for i, grant := range grants {
		queues[i+1] = taskQueue{process: grant.process, grant: grant}
	}
	errorsByQueue := make([]error, len(queues))
	var pending sync.WaitGroup
	for i := range queues {
		pending.Go(func() {
			q := &queues[i]
			if i == 0 {
				q.process, errorsByQueue[i] = s.opts.Workers.Ensure(ctx, id)
			}
			if q.process == nil {
				return
			}
			tasks, err := q.process.Tasks(ctx, query)
			if err != nil && q.grant.token != "" {
				finished, historyErr := s.collectElevatedHistory(ctx, key, q.grant)
				if historyErr == nil && finished {
					q.process = nil
					return
				}
			}
			q.tasks, errorsByQueue[i] = tasks, err
		})
	}
	pending.Wait()
	return queues, errors.Join(errorsByQueue...)
}

func writeTaskQueuesUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not check all task queues. Try again."})
}

func (s *MainServer) collectElevatedHistory(ctx context.Context, key string, grant elevationState) (bool, error) {
	tasks, finished, err := s.opts.Workers.ElevationHistory(ctx, grant.token)
	if err != nil || !finished {
		return finished, err
	}
	s.elevationMu.Lock()
	current := s.elevations[key]
	index := slices.IndexFunc(current, func(state elevationState) bool { return state.token == grant.token })
	if index < 0 {
		s.elevationMu.Unlock()
		return true, nil
	}
	err = s.opts.State.UpdateElevatedHistory(key, func(history []operations.Operation) []operations.Operation {
		history = append(history, tasks...)
		sort.SliceStable(history, func(i, j int) bool { return history[i].UpdatedAt.After(history[j].UpdatedAt) })
		return history[:min(len(history), 100)]
	})
	if err != nil {
		s.elevationMu.Unlock()
		return false, err
	}
	remaining := slices.Delete(current, index, index+1)
	if len(remaining) == 0 {
		delete(s.elevations, key)
	} else {
		s.elevations[key] = remaining
	}
	s.elevationMu.Unlock()
	_ = s.opts.Workers.ForgetElevationHistory(ctx, grant.token)
	if grant.release != nil {
		grant.release()
	}
	return true, nil
}

func (s *MainServer) observeElevatedTasks(ctx context.Context, key string, grant elevationState) {
	timer := time.NewTimer(time.Until(grant.process.ElevationExpiresAt))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		check, cancel := context.WithTimeout(ctx, 3*time.Second)
		finished, err := s.collectElevatedHistory(check, key, grant)
		cancel()
		if finished && err == nil {
			return
		}
		timer.Reset(5 * time.Second)
	}
}

func (s *MainServer) writeUnifiedTasks(w http.ResponseWriter, queues []taskQueue, history []operations.Operation) {
	tasks := append(make([]operations.Operation, 0, len(history)), history...)
	archivedIDs := make(map[string]struct{}, len(history))
	for _, task := range history {
		archivedIDs[task.ID] = struct{}{}
	}
	effectiveQueue := 0
	for i := range queues {
		if queues[i].process != nil && queues[i].grant.active() {
			effectiveQueue = i
		}
	}
	elevatedInProgress := false
	for i, queue := range queues {
		for _, task := range queue.tasks {
			// The worker can exit and be archived after its queue snapshot was read.
			if _, archived := archivedIDs[task.ID]; archived {
				continue
			}
			task.Elevated = queue.grant.token != ""
			task.ElevationEnded = task.Elevated && i != effectiveQueue
			if task.Elevated && taskInProgress(task) {
				elevatedInProgress = true
			}
			if task.ElevationEnded {
				task.Input = nil
				task.UndoAvailable = false
				task.UndoExpiresAt = nil
			}
			if i == effectiveQueue || !operations.IsOperationJob(task.Kind) {
				tasks = append(tasks, task)
			}
		}
	}
	sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].StartedAt.After(tasks[j].StartedAt) })
	scope := elevationScope(queues[len(queues)-1].grant)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"operations": tasks, "elevated_work_in_progress": elevatedInProgress, "elevation_scope": scope})
}

func taskInProgress(task operations.Operation) bool {
	switch task.State {
	case operations.StatePreparing, operations.StateRunning, operations.StateAwaitingInput, operations.StateCancelling, operations.StateCleaningUp:
		return true
	}
	return false
}

func (s *MainServer) routeUnifiedTaskAction(w http.ResponseWriter, r *http.Request, username, key, action string, queues []taskQueue, history []operations.Operation, incomplete bool) {
	parts := strings.Split(strings.TrimPrefix(action, "/"), "/")
	id := parts[0]
	uploadFailure := r.URL.Path == "/api/fs/uploads/failure" && r.Method == http.MethodPost
	cancel := action == "/cancel" && r.Method == http.MethodPost
	if cancel {
		var req struct {
			ID string `json:"id"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		id = req.ID
		replaceTaskRequestBody(r, req)
	}
	remove := len(parts) == 1 && r.Method == http.MethodDelete
	var owner *taskQueue
	for i := range queues {
		if slices.ContainsFunc(queues[i].tasks, func(task operations.Operation) bool {
			return task.ID == id || (uploadFailure && id == "" && task.Kind == "upload")
		}) {
			if owner != nil {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "Task has more than one owner."})
				return
			}
			owner = &queues[i]
		}
	}
	if owner == nil {
		if incomplete {
			writeTaskQueuesUnavailable(w)
			return
		}
		if uploadFailure {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Upload task not found."})
			return
		}
		if remove && slices.ContainsFunc(history, func(task operations.Operation) bool { return task.ID == id }) {
			err := s.opts.State.UpdateElevatedHistory(key, func(tasks []operations.Operation) []operations.Operation {
				return slices.DeleteFunc(tasks, func(task operations.Operation) bool { return task.ID == id })
			})
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not remove task history."})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"removed": true})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": "The task is no longer available."})
		return
	}
	if owner.grant.token == "" {
		s.setWorkerHeaders(r, username, false, "")
		owner.process.Proxy.ServeHTTP(w, r)
		return
	}
	if uploadFailure {
		taskSocketRequest(r, "/internal/tasks/upload-failure")
		owner.process.TaskProxy.ServeHTTP(w, r)
		return
	}
	if cancel || remove {
		taskSocketRequest(r, "/internal/tasks"+action)
		owner.process.TaskProxy.ServeHTTP(w, r)
		return
	}
	s.elevationMu.Lock()
	current := s.elevations[key]
	authorized := len(current) != 0 && current[len(current)-1].token == owner.grant.token && current[len(current)-1].active()
	s.elevationMu.Unlock()
	if !authorized {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "The elevated access that started this task has ended."})
		return
	}
	// The worker also enforces its own deadline for all filesystem requests.
	ctx, cancelRequest := context.WithDeadline(r.Context(), owner.grant.process.ElevationExpiresAt)
	defer cancelRequest()
	s.setWorkerHeaders(r, username, true, "")
	owner.process.Proxy.ServeHTTP(w, r.WithContext(ctx))
}

func replaceTaskRequestBody(r *http.Request, value any) {
	body, _ := json.Marshal(value)
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
}

func taskSocketRequest(r *http.Request, path string) {
	r.URL.Path, r.URL.RawPath = path, ""
}

func (s *MainServer) clearUnifiedTaskHistory(w http.ResponseWriter, r *http.Request, key string, queues []taskQueue) {
	removed := 0
	for _, q := range queues {
		if q.process == nil {
			continue
		}
		proxy, path := q.process.Proxy, "/api/fs/operations/history"
		if q.grant.token != "" {
			proxy, path = q.process.TaskProxy, "/internal/tasks/history"
		}
		count, err := clearTaskWorker(r.Context(), proxy, path)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not clear all task history. Try again."})
			return
		}
		removed += count
	}
	err := s.opts.State.UpdateElevatedHistory(key, func(tasks []operations.Operation) []operations.Operation {
		removed += len(tasks)
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not clear elevated task history."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
}

func clearTaskWorker(ctx context.Context, proxy *httputil.ReverseProxy, path string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://worker"+path+"?scope=file_tasks", nil)
	if err != nil {
		return 0, err
	}
	res, err := proxy.Transport.RoundTrip(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("worker returned %d", res.StatusCode)
	}
	var result struct {
		Removed int `json:"removed"`
	}
	err = json.NewDecoder(res.Body).Decode(&result)
	return result.Removed, err
}
