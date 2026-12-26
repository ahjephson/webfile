package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/operations"
	"webfile/internal/persistence"
	"webfile/internal/thumbnailsettings"
	"webfile/internal/worker"
)

func TestUnifiedTasksReportExpiredTransfersAndKeepNormalTasks(t *testing.T) {
	draining := &worker.Process{ElevationExpiresAt: time.Now().Add(-time.Minute)}
	queues := []taskQueue{
		{tasks: []operations.Operation{{ID: "normal", Kind: "copy", State: operations.StateRunning}}},
		{process: draining, grant: elevationState{token: "old", process: draining}, tasks: []operations.Operation{
			{ID: "draining", Kind: "move", State: operations.StateRunning, Cancellable: true, UndoAvailable: true},
		}},
	}
	history := []operations.Operation{{ID: "old-finished", Kind: "copy", State: operations.StateCompleted, Elevated: true, ElevationEnded: true}}
	response := httptest.NewRecorder()
	new(MainServer).writeUnifiedTasks(response, queues, history)
	var snapshot struct {
		Tasks        []operations.Operation `json:"operations"`
		ElevatedWork bool                   `json:"elevated_work_in_progress"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if !snapshot.ElevatedWork || len(snapshot.Tasks) != 3 {
		t.Fatalf("unexpected unified snapshot: %+v", snapshot)
	}
	for _, task := range snapshot.Tasks {
		switch task.ID {
		case "normal":
			if task.Elevated || task.ElevationEnded {
				t.Fatalf("normal task marked elevated: %+v", task)
			}
		case "draining":
			if !task.Elevated || !task.ElevationEnded || !task.Cancellable || task.UndoAvailable {
				t.Fatalf("unexpected controls on draining task: %+v", task)
			}
		}
	}
	queues[1].tasks[0].State = operations.StateCompleted
	response = httptest.NewRecorder()
	new(MainServer).writeUnifiedTasks(response, queues, history)
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil || snapshot.ElevatedWork {
		t.Fatalf("normal running task or completed elevated task triggered warning: %+v, %v", snapshot, err)
	}
	queues[1].tasks[0].State = operations.StateRunning
	history = append(history, operations.Operation{ID: "draining", Kind: "move", State: operations.StateCompleted, Elevated: true, ElevationEnded: true})
	response = httptest.NewRecorder()
	new(MainServer).writeUnifiedTasks(response, queues, history)
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil || len(snapshot.Tasks) != 3 || snapshot.ElevatedWork {
		t.Fatalf("stale queue row duplicated or replaced archived history: %+v, %v", snapshot, err)
	}
}

func TestUnifiedTaskControlsUseOwningWorker(t *testing.T) {
	proxy := func(name string) *httputil.ReverseProxy {
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Worker", name)
			w.Header().Set("X-Worker-Path", r.URL.Path)
			if strings.HasSuffix(name, "-fs") || name == "normal" {
				var settings thumbnailsettings.Settings
				if r.Header.Get("X-WebFile-Proxy-Token") != "" || r.Header.Get(folderSizeSessionHeader) != "" ||
					json.Unmarshal([]byte(r.Header.Get(thumbnailsettings.Header)), &settings) != nil || settings.ScanVideoThumbnails != (name == "normal") {
					t.Errorf("incorrect worker configuration for %s: %v", name, r.Header)
				}
			}
			w.WriteHeader(http.StatusAccepted)
		}))
		t.Cleanup(backend.Close)
		target, err := url.Parse(backend.URL)
		if err != nil {
			t.Fatal(err)
		}
		return httputil.NewSingleHostReverseProxy(target)
	}
	draining := &worker.Process{Proxy: proxy("expired-fs"), TaskProxy: proxy("expired-tasks"), ElevationExpiresAt: time.Now().Add(-time.Minute)}
	current := &worker.Process{Proxy: proxy("elevated-fs"), TaskProxy: proxy("elevated-tasks"), ElevationExpiresAt: time.Now().Add(time.Minute)}
	old, active := elevationState{token: "old", process: draining}, elevationState{token: "active", process: current}
	state, err := persistence.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defaults := thumbnailsettings.Default()
	defaults.ScanVideoThumbnails = true
	s := &MainServer{opts: MainOptions{State: state, ThumbnailDefaults: defaults}, elevations: map[string][]elevationState{"session": {old, active}}}
	queues := []taskQueue{
		{process: &worker.Process{Proxy: proxy("normal")}, tasks: []operations.Operation{{ID: "normal"}, {ID: "upload-normal", Kind: "upload"}}},
		{process: draining, grant: old, tasks: []operations.Operation{{ID: "draining"}, {ID: "upload-draining", Kind: "upload"}}},
		{process: current, grant: active, tasks: []operations.Operation{{ID: "elevated"}}},
	}
	for _, tc := range []struct {
		method, action, path, body, worker, workerPath string
		status                                         int
	}{
		{http.MethodPost, "/normal/pause", "/api/fs/operations/normal/pause", "", "normal", "/api/fs/operations/normal/pause", http.StatusAccepted},
		{http.MethodPost, "/elevated/reorder", "/api/fs/operations/elevated/reorder", "", "elevated-fs", "/api/fs/operations/elevated/reorder", http.StatusAccepted},
		{http.MethodPost, "/cancel", "/api/fs/operations/cancel", `{"id":"draining"}`, "expired-tasks", "/internal/tasks/cancel", http.StatusAccepted},
		{http.MethodPost, "/draining/undo", "/api/fs/operations/draining/undo", "", "", "", http.StatusForbidden},
		{http.MethodPut, "/upload-normal", "/api/fs/uploads/chunk?id=normal", "chunk", "normal", "/api/fs/uploads/chunk", http.StatusAccepted},
		{http.MethodPost, "/upload-normal", "/api/fs/uploads/failure", `{"id":"upload-normal","attempt_id":"attempt"}`, "normal", "/api/fs/uploads/failure", http.StatusAccepted},
		{http.MethodPost, "/upload-draining", "/api/fs/uploads/failure", `{"id":"upload-draining","attempt_id":"attempt"}`, "expired-tasks", "/internal/tasks/upload-failure", http.StatusAccepted},
	} {
		t.Run(tc.action, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			request.Header.Set(thumbnailsettings.Header, "forged")
			request.Header.Set("X-WebFile-Proxy-Token", "forged")
			request.Header.Set(folderSizeSessionHeader, "forged")
			s.routeUnifiedTaskAction(response, request, "alex", "session", tc.action, queues, nil, true)
			if response.Code != tc.status || response.Header().Get("X-Worker") != tc.worker || response.Header().Get("X-Worker-Path") != tc.workerPath {
				t.Fatalf("status %d, headers %v, body %s", response.Code, response.Header(), response.Body)
			}
		})
	}
}

func TestElevatedTaskSocketDoesNotExposeFilesystemOrTaskCreation(t *testing.T) {
	handler := new(Server).ElevationTaskHandler(func() {})
	for _, path := range []string{"/api/fs/dir", "/api/fs/operations", "/internal/tasks/a/undo"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("GET %s returned %d", path, response.Code)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/internal/tasks", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("task creation returned %d", response.Code)
	}
}
