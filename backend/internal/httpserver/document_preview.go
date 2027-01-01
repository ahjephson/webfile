package httpserver

import (
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"

	"webfile/internal/documentpreview"
)

func (s *Server) previewDocument(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var sheet int
	if value := r.URL.Query().Get("sheet"); value != "" {
		var err error
		if sheet, err = strconv.Atoi(value); err != nil || sheet < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid worksheet index"})
			return
		}
	}
	if !s.reserveDocumentPreview(w) {
		return
	}
	defer func() { <-s.documentPreviewSlots }()
	virtual := queryPath(r)
	file, info, _, err := s.files.OpenDownload(r.Context(), virtual)
	if err != nil {
		writeError(w, err)
		return
	}
	defer file.Close()
	preview, err := documentpreview.Read(r.Context(), file, info.Size(), virtual, sheet)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		writeDocumentPreviewError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) previewWordSource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.reserveDocumentPreview(w) {
		return
	}
	defer func() { <-s.documentPreviewSlots }()
	virtual := queryPath(r)
	file, info, _, err := s.files.OpenDownload(r.Context(), virtual)
	if err != nil {
		writeError(w, err)
		return
	}
	defer file.Close()
	if !strings.EqualFold(path.Ext(virtual), ".docx") {
		writeDocumentPreviewError(w, documentpreview.ErrUnsupported)
		return
	}
	data, err := documentpreview.WordSource(r.Context(), file, info.Size())
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		writeDocumentPreviewError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (s *Server) reserveDocumentPreview(w http.ResponseWriter) bool {
	select {
	case s.documentPreviewSlots <- struct{}{}:
		return true
	default:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Document previews are busy. Try again shortly."})
		return false
	}
}

func writeDocumentPreviewError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, documentpreview.ErrUnsupported):
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": err.Error()})
	case errors.Is(err, documentpreview.ErrTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
	case errors.Is(err, documentpreview.ErrSheet):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": documentpreview.ErrInvalid.Error()})
	}
}
