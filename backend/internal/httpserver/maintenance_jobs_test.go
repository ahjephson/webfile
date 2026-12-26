package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/filesystem"
	"webfile/internal/operations"
)

func TestManagedSizeEnrollmentComesFromManualCalculationAndSurvivesRestart(t *testing.T) {
	target, root := testDownloadServer(t)
	for _, name := range []string{"manual", "details"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if os.Geteuid() != 0 {
		blocked := filepath.Join(root, "manual", "unreadable")
		if err := os.Mkdir(blocked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	}
	database := filepath.Join(t.TempDir(), "tasks.db")
	manager, err := operations.Open(database, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	defer target.files.Close()
	server := NewWorker(target.files, nil, nil, nil, manager, t.TempDir())
	request := func(server *Server, method, path, body string, code int) []byte {
		t.Helper()
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(body)))
		if response.Code != code {
			t.Fatalf("%s %s returned %d: %s", method, path, response.Code, response.Body)
		}
		return response.Body.Bytes()
	}
	request(server, http.MethodPut, "/api/fs/jobs/managed-sizes", `{"enabled":true}`, http.StatusOK)
	request(server, http.MethodPut, "/api/fs/jobs/suspension", `{"worker":"folder_sizes","suspended":true}`, http.StatusOK)
	request(server, http.MethodPut, "/api/fs/jobs/suspension", `{"worker":"thumbnails","suspended":true}`, http.StatusOK)
	request(server, http.MethodGet, "/api/fs/details?path=/Files/details", "", http.StatusOK)
	var op operations.Operation
	body := request(server, http.MethodPost, "/api/fs/operations", `{"kind":"calculate_size","sources":["/Files/manual"]}`, http.StatusAccepted)
	if err := json.Unmarshal(body, &op); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		current, _ := manager.Get(op.ID)
		if current.State == operations.StateCompleted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("manual calculation did not finish: %+v", current)
		}
		time.Sleep(25 * time.Millisecond)
	}
	request(server, http.MethodPut, "/api/fs/jobs/managed-sizes", `{"enabled":false}`, http.StatusOK)
	target.files.Close()
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	reopened, err := operations.Open(database, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close(t.Context())
	resolver, err := filesystem.NewResolver([]filesystem.Root{{Name: "Files", Path: root}})
	if err != nil {
		t.Fatal(err)
	}
	files := filesystem.NewService(resolver, 1024)
	defer files.Close()
	server = NewWorker(files, nil, nil, nil, reopened, t.TempDir())
	var suspension operations.MaintenanceSuspension
	body = request(server, http.MethodGet, "/api/fs/jobs/suspension", "", http.StatusOK)
	if err := json.Unmarshal(body, &suspension); err != nil || !suspension.FolderSizes || !suspension.Thumbnails {
		t.Fatalf("worker suspensions did not survive restart: %s, %v", body, err)
	}
	body = request(server, http.MethodGet, "/api/fs/jobs/managed-sizes", "", http.StatusOK)
	var settings operations.FolderSizeManagement
	if err := json.Unmarshal(body, &settings); err != nil || settings.Enabled ||
		len(settings.Roots) != 1 || settings.Roots[0] != "/Files/manual" {
		t.Fatalf("restored disabled settings and tracked folders: %s, %v", body, err)
	}
	request(server, http.MethodPut, "/api/fs/jobs/managed-sizes", `{"enabled":true}`, http.StatusOK)
	body = request(server, http.MethodGet, "/api/fs/jobs/managed-sizes?path=/Files/manual", "", http.StatusOK)
	var status filesystem.ManagedSizeStatus
	if err := json.Unmarshal(body, &status); err != nil || status.Status != "suspended" || status.Root != "/Files/manual" {
		t.Fatalf("suspension lost the tracked folder: %s, %v", body, err)
	}
	body = request(server, http.MethodPut, "/api/fs/jobs/suspension", `{"worker":"folder_sizes","suspended":false}`, http.StatusOK)
	if err := json.Unmarshal(body, &suspension); err != nil || suspension.FolderSizes || !suspension.Thumbnails {
		t.Fatalf("resume changed the wrong worker: %s, %v", body, err)
	}
	body = request(server, http.MethodGet, "/api/fs/jobs/managed-sizes?path=/Files/manual", "", http.StatusOK)
	status = filesystem.ManagedSizeStatus{}
	if err := json.Unmarshal(body, &status); err != nil || status.Root != "/Files/manual" || status.Size != nil {
		t.Fatalf("restored status: %s, %v", body, err)
	}
	if os.Geteuid() != 0 && (status.Status != "attention" || len(status.Issues) != 1 ||
		status.Issues[0].Path != "/Files/manual/unreadable" || !strings.Contains(status.Issues[0].Reason, "permission denied")) {
		t.Fatalf("unreadable entry and reason were not restored after restart: %s", body)
	}
	request(server, http.MethodDelete, "/api/fs/jobs/managed-sizes?path=/Files/manual", "", http.StatusOK)
	body = request(server, http.MethodGet, "/api/fs/jobs/managed-sizes?path=/Files/manual", "", http.StatusOK)
	if err := json.Unmarshal(body, &status); err != nil || status.Status != "unmanaged" {
		t.Fatalf("stopped status: %s, %v", body, err)
	}
}
