package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/clienterror"
	"webfile/internal/filesystem"
	"webfile/internal/operations"
)

func TestAbandonedUploadExpiresInHistoryAndCanBeRetried(t *testing.T) {
	target, _ := testDownloadServer(t)
	manager, err := operations.Open(filepath.Join(t.TempDir(), "tasks.db"), 50, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	uploads := filesystem.NewUploadManager(target.files.Resolver(), t.TempDir())
	server := NewWorker(target.files, uploads, nil, nil, manager, "")
	init := func(attempt string) operations.Operation {
		t.Helper()
		w := httptest.NewRecorder()
		body := `{"dir":"/Files","name":"abandoned.txt","size":1,"queued":true,"attempt_id":"` + attempt + `"}`
		server.initUpload(w, httptest.NewRequest(http.MethodPost, "/api/fs/uploads/init", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("queue upload: HTTP %d %s", w.Code, w.Body.String())
		}
		var result struct{ Operation operations.Operation }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Operation
	}
	first := init(strings.Repeat("a", 32))
	if err := uploads.Prune(time.Now().Add(8 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	failed, found := manager.Get(first.ID)
	if !found || failed.State != operations.StateFailed || failed.Phase != "expired" || len(failed.Diagnostics) == 0 ||
		!strings.Contains(failed.Diagnostics[0].Detail, "seven days") {
		t.Fatalf("expired upload did not explain why it stopped: %+v", failed)
	}
	retry := init(strings.Repeat("b", 32))
	if retry.State != operations.StateQueued || retry.AttemptID == first.AttemptID {
		t.Fatalf("expired upload blocked a new attempt: %+v", retry)
	}
}

func TestPartialUploadExpiryUpdatesFailedAndInterruptedHistory(t *testing.T) {
	for _, state := range []operations.State{operations.StateFailed, operations.StateInterrupted} {
		t.Run(string(state), func(t *testing.T) {
			target, _ := testDownloadServer(t)
			database := filepath.Join(t.TempDir(), "tasks.db")
			open := func() *operations.Manager {
				manager, err := operations.Open(database, 50, 2)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = manager.Close(t.Context()) })
				return manager
			}
			manager := open()
			uploads := filesystem.NewUploadManager(target.files.Resolver(), t.TempDir())
			server := NewWorker(target.files, uploads, nil, nil, manager, "")
			initial := initializeReportedUpload(t, server)
			response := httptest.NewRecorder()
			server.uploadChunk(response, httptest.NewRequest(http.MethodPut,
				"/api/fs/uploads/chunk?id="+initial.Upload.ID+"&offset=0&attempt_id="+initial.Operation.AttemptID, strings.NewReader("ab")))
			if response.Code != http.StatusOK {
				t.Fatalf("stage partial upload: %d %s", response.Code, response.Body.String())
			}
			if state == operations.StateFailed {
				reportFailedUpload(t, server, initial.Operation)
			} else {
				// Reopen running history as a worker would after a restart,
				// retaining the checkpoint from the previous process.
				manager.SetExternalCancel(initial.Operation.ID, func() {})
				if err := manager.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				manager = open()
				uploads.SetExpiryHandler(manager.ExpireUpload)
			}
			before, _ := manager.Get(initial.Operation.ID)
			if before.State != state || before.BytesDone != 2 || before.FinishedAt == nil {
				t.Fatalf("expected a stopped partial upload: %+v", before)
			}
			if err := uploads.Prune(time.Now().Add(8 * 24 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			expired, _ := manager.Get(initial.Operation.ID)
			if expired.State != state || expired.Phase != "expired" || expired.Error != string(clienterror.UploadExpired) ||
				expired.BytesDone != 2 || expired.FinishedAt == nil || !expired.FinishedAt.Equal(*before.FinishedAt) {
				t.Fatalf("expiry did not update stopped history: %+v", expired)
			}
			if _, advanced := manager.AdvanceExternal(operations.Operation{ID: expired.ID, State: operations.StateCompleted}, expired.AttemptID); advanced {
				t.Fatal("a late result revived an expired upload")
			}
			if err := manager.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			manager = open()
			stored, _ := manager.Get(initial.Operation.ID)
			if stored.Phase != "expired" || stored.Error != expired.Error {
				t.Fatalf("expiry lost after restart: %+v", stored)
			}
			retry := initializeReportedUpload(t, NewWorker(target.files, uploads, nil, nil, manager, ""))
			if retry.Upload.Offset != 0 || retry.Operation.AttemptID == initial.Operation.AttemptID || retry.Operation.Phase == "expired" {
				t.Fatalf("retry did not start from zero: %+v", retry)
			}
		})
	}
}

func TestQueuedUploadsStartIndividuallyAndCancelledUploadsCannotRestart(t *testing.T) {
	target, root := testDownloadServer(t)
	target.uploads = filesystem.NewUploadManager(target.files.Resolver(), t.TempDir())
	target.ops = operations.New(50)
	defer target.ops.Close(context.Background())
	attempt := strings.Repeat("a", 32)
	type initialUpload struct {
		Upload    filesystem.UploadSession `json:"upload"`
		Operation operations.Operation     `json:"operation"`
	}
	init := func(name string) initialUpload {
		t.Helper()
		response := httptest.NewRecorder()
		target.initUpload(response, httptest.NewRequest(http.MethodPost, "/api/fs/uploads/init", strings.NewReader(`{"dir":"/Files","name":"`+name+`","size":1,"queued":true,"attempt_id":"`+attempt+`"}`)))
		if response.Code != http.StatusOK {
			t.Fatalf("init: HTTP %d %s", response.Code, response.Body.String())
		}
		var result initialUpload
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Operation.State != operations.StateQueued || !result.Operation.Cancellable {
			t.Fatalf("not queued: %#v", result.Operation)
		}
		return result
	}
	first, second := init("first.txt"), init("second.txt")
	chunk := func(upload initialUpload, suppliedAttempt string) int {
		response := httptest.NewRecorder()
		target.uploadChunk(response, httptest.NewRequest(http.MethodPut, "/api/fs/uploads/chunk?id="+upload.Upload.ID+"&offset=0&attempt_id="+suppliedAttempt, strings.NewReader("x")))
		return response.Code
	}
	if code := chunk(first, strings.Repeat("b", 32)); code != http.StatusConflict {
		t.Fatalf("stale attempt: HTTP %d", code)
	}
	if code := chunk(first, attempt); code != http.StatusOK {
		t.Fatalf("first upload: HTTP %d", code)
	}
	if data, err := os.ReadFile(filepath.Join(root, "first.txt")); err != nil || string(data) != "x" {
		t.Fatalf("publication: %q %v", data, err)
	}
	if op, _ := target.ops.Get(second.Operation.ID); op.State != operations.StateQueued {
		t.Fatalf("second started early: %#v", op)
	}
	if !target.ops.Cancel(second.Operation.ID) {
		t.Fatal("queued cancellation failed")
	}
	if code := chunk(second, attempt); code != http.StatusConflict {
		t.Fatalf("cancelled upload restarted: HTTP %d", code)
	}
	if _, err := os.Stat(filepath.Join(root, "second.txt")); !os.IsNotExist(err) {
		t.Fatalf("cancelled file published: %v", err)
	}
	// Cancellation must remove the staging record, not merely hide the task.
	if err := target.uploads.Cancel(second.Upload.ID); !os.IsNotExist(err) {
		t.Fatalf("cancelled staging remains: %v", err)
	}
}

func TestQueuedUploadRejectsDuplicateAndRecoversAbandonedAttempt(t *testing.T) {
	target, _ := testDownloadServer(t)
	target.uploads = filesystem.NewUploadManager(target.files.Resolver(), t.TempDir())
	target.ops = operations.New(50)
	defer target.ops.Close(context.Background())
	init := func(attempt string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		target.initUpload(response, httptest.NewRequest(http.MethodPost, "/api/fs/uploads/init", strings.NewReader(`{"dir":"/Files","name":"retry.txt","size":1,"queued":true,"attempt_id":"`+attempt+`"}`)))
		return response
	}
	attempt := strings.Repeat("a", 32)
	response := init(attempt)
	var first struct {
		Operation operations.Operation `json:"operation"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if response = init(strings.Repeat("b", 32)); response.Code != http.StatusPreconditionFailed {
		t.Fatalf("duplicate replaced queued attempt: HTTP %d", response.Code)
	}
	failed, _ := target.ops.ReportExternalFailure(first.Operation.ID, attempt, nil)
	if failed.State != operations.StateFailed {
		t.Fatalf("abandoned queue remains active: %#v", failed)
	}
	if response = init(strings.Repeat("b", 32)); response.Code != http.StatusOK {
		t.Fatalf("retry: HTTP %d %s", response.Code, response.Body.String())
	}
}
