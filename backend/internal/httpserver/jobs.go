package httpserver

import (
	"log/slog"
	"net/http"

	"webfile/internal/operations"
)

func (s *Server) removeFailedJobs(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Jobs []operations.FailedJobRef `json:"jobs"`
	}
	if err := decodeJSON(r, &request); err != nil || len(request.Jobs) == 0 || len(request.Jobs) > 1000 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid failed jobs selection."})
		return
	}
	seen := make(map[operations.FailedJobRef]struct{}, len(request.Jobs))
	targets := request.Jobs[:0]
	for _, job := range request.Jobs {
		if job.ID == "" || job.UpdatedAt.IsZero() ||
			(job.Kind != operations.FolderSizeJobKind && job.Kind != operations.VideoThumbnailJobKind) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid failed jobs selection."})
			return
		}
		job.UpdatedAt = job.UpdatedAt.UTC()
		if _, duplicate := seen[job]; !duplicate {
			seen[job] = struct{}{}
			targets = append(targets, job)
		}
	}
	removed, err := s.ops.RemoveFailedJobs(r.Context(), targets)
	if err != nil {
		slog.Error("remove failed jobs", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not remove failed jobs."})
		return
	}
	for _, job := range removed {
		if job.Kind == operations.VideoThumbnailJobKind {
			s.files.DismissVideoThumbnailFailure(job.ID, job.UpdatedAt)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
}
