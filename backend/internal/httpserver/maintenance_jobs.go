package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"webfile/internal/filesystem"
	"webfile/internal/operations"
)

func (s *Server) maintenanceSuspension(w http.ResponseWriter, r *http.Request) {
	s.maintenanceMu.Lock()
	defer s.maintenanceMu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.ops.MaintenanceSuspension())
}

func (s *Server) setMaintenanceSuspension(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Worker    string `json:"worker"`
		Suspended *bool  `json:"suspended"`
	}
	if err := decodeJSON(r, &request); err != nil || request.Suspended == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a background worker and whether to suspend it."})
		return
	}
	var kind string
	switch request.Worker {
	case "thumbnails":
		kind = operations.ThumbnailScanJobKind
	case "folder_sizes":
		kind = operations.ManagedSizeJobKind
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Unknown background worker."})
		return
	}
	s.maintenanceMu.Lock()
	defer s.maintenanceMu.Unlock()
	state, err := s.ops.SetMaintenanceSuspension(r.Context(), kind, *request.Suspended)
	if err != nil {
		writeError(w, err)
		return
	}
	s.applyMaintenanceSuspension(state)
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) applyMaintenanceSuspension(state operations.MaintenanceSuspension) {
	s.files.SetBackgroundThumbnailsSuspended(state.Thumbnails)
	s.files.SetManagedSizeSuspended(state.FolderSizes)
}

func (s *Server) initManagedSizes() {
	settings, err := s.ops.LoadFolderSizeManagement(context.Background())
	if err != nil {
		slog.Error("load managed folder sizes", "err", err)
		return
	}
	s.files.RestoreManagedSizes(filesystem.ManagedSizeSettings(settings))
	s.files.SetManagedSizeVerificationStore(s.ops)
	if s.ops.HasDurableStore() {
		s.files.SetManagedSizeQueueStore(s.ops)
	}
	for _, operation := range s.ops.List() {
		if len(operation.Sources) == 1 && (operation.Kind == operations.ManagedSizeJobKind ||
			operation.Kind == "calculate_size" && len(legacySizeWarnings(operation)) > 0) {
			s.files.RestoreManagedSizeJob(operation.Sources[0], operation.ID)
		}
	}
	s.files.ScheduleManagedSizes(s.startManagedSize)
}

func (s *Server) saveManagedSizes(ctx context.Context) func(filesystem.ManagedSizeSettings) error {
	return func(settings filesystem.ManagedSizeSettings) error {
		return s.ops.SaveFolderSizeManagement(ctx, operations.FolderSizeManagement(settings))
	}
}

func (s *Server) startManagedSize(work *filesystem.ManagedSizeWork) {
	var finished error = context.Canceled
	op := s.ops.StartTask(operations.ManagedSizeJobKind, []string{work.Path}, "", operations.TaskOptions{
		Cancellable: true,
		OnFinish:    func() { s.files.FinishManagedSize(work, finished) },
	}, func(ctx context.Context, reporter operations.Reporter) (runErr error) {
		runErr = fmt.Errorf("managed refresh did not return normally")
		defer func() {
			if runErr != operations.ErrYieldMaintenance {
				finished = runErr
			}
		}()
		report := func(progress filesystem.ManagedSizeProgress) {
			message := fmt.Sprintf("%d directories updated", progress.Updated)
			if progress.Updated == 1 {
				message = "1 directory updated"
			}
			var check *operations.FolderCheck
			if progress.Folder != "" {
				check = &operations.FolderCheck{Folder: progress.Folder, Reason: progress.Reason, Changed: progress.Changed}
				message = fmt.Sprintf("%d directories checked", progress.Updated)
				if progress.Updated == 1 {
					message = "1 directory checked"
				}
			}
			reporter.Report(operations.ProgressUpdate{Phase: "refreshing", ItemsDone: progress.Updated,
				Message: message, FolderCheck: check, UpcomingFolderChecks: progress.Upcoming})
			if progress.Diagnostic != "" && progress.Failed <= 5 {
				reporter.Warn("refreshing", fmt.Sprintf("%q: %s", progress.Path, progress.Diagnostic))
			}
		}
		for {
			var more bool
			more, runErr = s.files.RefreshManagedSizeBatch(ctx, work, reporter.ID(), report, s.saveManagedSizes(ctx))
			if runErr != nil || !more {
				return runErr
			}
			if reporter.ManagedSizeJobWaiting() {
				runErr = operations.ErrYieldMaintenance
				return runErr
			}
		}
	})
	s.files.SetManagedSizeJob(work, op.ID)
}

func (s *Server) startThumbnailScan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &request); err != nil || request.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a folder to scan."})
		return
	}
	path := filesystem.CleanVirtual(request.Path)
	if _, _, err := s.files.BackgroundFolder(path); err != nil {
		writeError(w, err)
		return
	}
	op := s.ops.StartTask(operations.ThumbnailScanJobKind, []string{path}, "", operations.TaskOptions{Cancellable: true},
		func(ctx context.Context, reporter operations.Reporter) error {
			reporter.Report(operations.ProgressUpdate{Phase: "scanning", Message: "Looking for videos"})
			return s.files.GenerateFolderThumbnails(ctx, path, reporter.ID(), func(progress filesystem.ThumbnailScanProgress) {
				reporter.Report(operations.ProgressUpdate{Phase: "scanning", ItemsDone: progress.Checked,
					Message: fmt.Sprintf("Checked %d · Created %d · Failed %d", progress.Checked, progress.Created, progress.Failed)})
				if progress.Path != "" && progress.Failed <= 5 {
					reporter.Warn("scanning", fmt.Sprintf("%q: %s", progress.Path, progress.Diagnostic))
				}
			})
		})
	writeJSON(w, http.StatusAccepted, op)
}

func (s *Server) retryThumbnail(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &request); err != nil || request.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a video to retry."})
		return
	}
	job, err := s.files.RetryVideoThumbnail(r.Context(), request.Path)
	switch {
	case errors.Is(err, filesystem.ErrThumbnailsDisabled):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Enable video thumbnails in Settings, then retry."})
	case errors.Is(err, filesystem.ErrThumbnailQueueFull):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "The thumbnail queue is full. Try again when a job finishes."})
	case err != nil:
		writeError(w, err)
	case job == nil:
		writeJSON(w, http.StatusOK, nil)
	default:
		writeJSON(w, http.StatusAccepted, job)
	}
}

func (s *Server) managedSizes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if path := r.URL.Query().Get("path"); path != "" {
		status, err := s.files.ManagedSizeStatus(r.Context(), path)
		if err != nil {
			writeError(w, err)
			return
		}
		if status.Status == "attention" && status.Path == status.Root && status.Size != nil && len(status.Issues) == 0 && !status.MoreIssues {
			// Older jobs saved their path and reason together as warning text.
			// Keep those details available until a new scan records structured issues.
			if job, ok := s.ops.Get(status.JobID); ok {
				if warnings := legacySizeWarnings(job); len(warnings) > 0 {
					status.Diagnostic = strings.Join(warnings, "\n")
				}
			}
		}
		writeJSON(w, http.StatusOK, status)
		return
	}
	writeJSON(w, http.StatusOK, s.files.ManagedSizeSettings())
}

func (s *Server) managedSizeSchedule(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	checks, err := s.files.ManagedSizeSchedule(r.Context(), time.Now())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, checks)
}

func legacySizeWarnings(job operations.Operation) []string {
	var warnings []string
	for _, diagnostic := range job.Diagnostics {
		if diagnostic.Warning && (job.Kind == operations.ManagedSizeJobKind && diagnostic.Phase == "refreshing" ||
			job.Kind == "calculate_size" && diagnostic.Phase == "scanning" && strings.HasPrefix(diagnostic.Detail, "Unreadable entries: ")) {
			warnings = append(warnings, diagnostic.Detail)
		}
	}
	return warnings
}

func (s *Server) setManagedSizes(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(r, &request); err != nil || request.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose whether to refresh managed folder sizes."})
		return
	}
	if err := s.files.SetManagedSizesEnabled(*request.Enabled, s.saveManagedSizes(r.Context())); err != nil {
		writeError(w, err)
		return
	}
	if !*request.Enabled {
		for _, op := range s.ops.List() {
			if op.Kind == operations.ManagedSizeJobKind && op.Cancellable {
				s.ops.Cancel(op.ID)
			}
		}
	}
	writeJSON(w, http.StatusOK, s.files.ManagedSizeSettings())
}

func (s *Server) stopManagingSize(w http.ResponseWriter, r *http.Request) {
	path := filesystem.CleanVirtual(r.URL.Query().Get("path"))
	if path == "/" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a tracked folder."})
		return
	}
	if err := s.files.StopManagedSize(path, s.saveManagedSizes(r.Context())); err != nil {
		writeError(w, err)
		return
	}
	for _, op := range s.ops.List() {
		if op.Kind == operations.ManagedSizeJobKind && op.Cancellable && len(op.Sources) == 1 && op.Sources[0] == path {
			s.ops.Cancel(op.ID)
		}
	}
	writeJSON(w, http.StatusOK, s.files.ManagedSizeSettings())
}
