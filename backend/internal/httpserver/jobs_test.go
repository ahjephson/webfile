package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"webfile/internal/operations"
)

func TestRemoveFailedJobsOnlyRemovesConfirmedFailureVersions(t *testing.T) {
	target, _ := testDownloadServer(t)
	defer target.files.Close()
	database := filepath.Join(t.TempDir(), "tasks.db")
	store, err := operations.OpenStore(database)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, operation := range []operations.Operation{
		{ID: "scan", Kind: "calculate_size", State: operations.StateFailed, StartedAt: now, UpdatedAt: now},
		{ID: "other-scan", Kind: "calculate_size", State: operations.StateFailed, StartedAt: now, UpdatedAt: now},
		{ID: "copy", Kind: "copy", State: operations.StateFailed, StartedAt: now, UpdatedAt: now},
		{ID: "completed-scan", Kind: "calculate_size", State: operations.StateCompleted, StartedAt: now, UpdatedAt: now},
		{ID: "interrupted-scan", Kind: "calculate_size", State: operations.StateInterrupted, StartedAt: now, UpdatedAt: now},
	} {
		if err := store.Upsert(operation, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err := operations.Open(database, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(t.Context())
	for _, id := range []string{"video", "retried-video"} {
		if err := manager.RecordThumbnailFailure(operations.ThumbnailFailure{ID: id, Path: "/Files/" + id + ".mp4", UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	server := NewWorker(target.files, nil, nil, nil, manager, t.TempDir())
	expected := []operations.FailedJobRef{
		{Kind: "calculate_size", ID: "scan", UpdatedAt: now},
		{Kind: "video_thumbnail", ID: "video", UpdatedAt: now},
	}
	selection := append(append([]operations.FailedJobRef{}, expected...),
		expected[0],
		operations.FailedJobRef{Kind: "video_thumbnail", ID: "retried-video", UpdatedAt: now.Add(-time.Nanosecond)},
		operations.FailedJobRef{Kind: "calculate_size", ID: "copy", UpdatedAt: now},
		operations.FailedJobRef{Kind: "calculate_size", ID: "completed-scan", UpdatedAt: now},
		operations.FailedJobRef{Kind: "calculate_size", ID: "interrupted-scan", UpdatedAt: now},
	)
	payload, err := json.Marshal(map[string]any{"jobs": selection})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/fs/jobs/remove-failures", bytes.NewReader(payload)))
	var result struct {
		Removed []operations.FailedJobRef `json:"removed"`
	}
	if response.Code != http.StatusOK {
		t.Fatalf("remove returned %d: %s", response.Code, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || !slices.Equal(result.Removed, expected) {
		t.Fatalf("removed %+v, want %+v, err=%v", result.Removed, expected, err)
	}

	// Check both the live manager and what a new process would load from SQLite.
	if _, exists := manager.Get("scan"); exists {
		t.Fatal("removed scan remains in memory")
	}
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	reopened, err := operations.Open(database, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close(t.Context())
	if _, exists := reopened.Get("scan"); exists {
		t.Fatal("removed scan remains in SQLite")
	}
	for _, id := range []string{"other-scan", "copy", "completed-scan", "interrupted-scan"} {
		if _, exists := reopened.Get(id); !exists {
			t.Errorf("unexpected removal of %q", id)
		}
	}
	failures, err := reopened.ListThumbnailFailures(t.Context())
	if err != nil || len(failures) != 1 || failures[0].ID != "retried-video" {
		t.Fatalf("remaining thumbnail failures: %+v, err=%v", failures, err)
	}
}
