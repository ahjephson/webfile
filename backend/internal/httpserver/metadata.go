package httpserver

import (
	"net/http"

	"webfile/internal/filesystem"
)

func (s *Server) details(w http.ResponseWriter, r *http.Request) {
	lease := r.URL.Query().Get("scan")
	if len(lease) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid folder-size scan"})
		return
	}
	if lease == "" {
		lease = "legacy"
	}
	details, err := s.files.DetailsWithFolderSizeOptions(r.Context(), queryPath(r), filesystem.FolderSizeOptions{
		Refresh: r.URL.Query().Get("refresh") != "false",
		Lease:   lease,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	if r.URL.Query().Get("properties") == "true" {
		w.Header().Set("Cache-Control", "no-store")
		if !details.IsDir && !details.IsSymlink {
			details.Properties = s.files.ReadFileProperties(r.Context(), details.Path)
		}
	}
	writeJSON(w, http.StatusOK, details)
}

func (s *Server) cancelDetails(w http.ResponseWriter, r *http.Request) {
	s.files.CancelFolderSizeLease(r.URL.Query().Get("scan"))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) chmod(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !s.invalidateUndo(w) {
		return
	}
	if err := s.files.Chmod(r.Context(), req.Path, req.Mode); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) chown(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path  string `json:"path"`
		Owner string `json:"owner"`
		Group string `json:"group"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !s.invalidateUndo(w) {
		return
	}
	if err := s.files.Chown(r.Context(), req.Path, req.Owner, req.Group); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
