package httpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"webfile/internal/filesystem"
)

// The broker replaces this header with an authenticated session identifier.
const folderSizeSessionHeader = "X-WebFile-Folder-Size-Session"

type deferredSizeLink struct {
	Status string `json:"status"`
	Token  string `json:"token"`
}

type deferredSizeJob struct {
	session string
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	sizes   []filesystem.DirectoryFolderSize
}

type deferredFolderSizes struct {
	slots chan struct{}
	jobs  sync.Map
}

func (d *deferredFolderSizes) reserve() bool {
	select {
	case d.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (d *deferredFolderSizes) remove(token string, job *deferredSizeJob) {
	if d.jobs.CompareAndDelete(token, job) {
		job.cancel()
		<-d.slots
	}
}

func (s *Server) sendDeferredDirectory(w http.ResponseWriter, r *http.Request, response directoryResponse, session string, listing *filesystem.DeferredDirectorySizes) {
	token := rand.Text()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	job := &deferredSizeJob{session: session, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	s.deferredSizes.jobs.Store(token, job)
	context.AfterFunc(ctx, func() { s.deferredSizes.remove(token, job) })

	response.FolderSizes = &deferredSizeLink{Status: "deferred", Token: token}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		s.deferredSizes.remove(token, job)
		return
	}
	_ = http.NewResponseController(w).Flush()
	if r.Context().Err() != nil {
		s.deferredSizes.remove(token, job)
		return
	}
	go func() {
		job.sizes = s.files.ResolveDeferredDirectorySizes(ctx, listing)
		close(job.done)
	}()
}

func (s *Server) readDeferredFolderSizes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	token := r.URL.Query().Get("token")
	raw, found := s.deferredSizes.jobs.Load(token)
	if !found {
		http.NotFound(w, r)
		return
	}
	job := raw.(*deferredSizeJob)
	if job.session != r.Header.Get(folderSizeSessionHeader) {
		http.NotFound(w, r)
		return
	}
	select {
	case <-r.Context().Done():
		return
	case <-job.ctx.Done():
		http.NotFound(w, r)
	case <-job.done:
		if job.ctx.Err() != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(job.sizes); err == nil {
			s.deferredSizes.remove(token, job)
		}
	}
}
