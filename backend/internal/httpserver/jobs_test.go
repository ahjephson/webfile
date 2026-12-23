package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"webfile/internal/operations"
)

func TestRemoveJobHistoryOnlyRemovesConfirmedFinishedVersions(t *testing.T) {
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
		{ID: "cancelled-scan", Kind: "calculate_size", State: operations.StateCancelled, StartedAt: now, UpdatedAt: now},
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
	started := make(chan struct{})
	running := manager.Start("calculate_size", []string{"/running"}, "", func(ctx context.Context, _ operations.Reporter) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("scan did not start")
	}
	running, _ = manager.Get(running.ID)
	for _, id := range []string{"video", "retried-video"} {
		if err := manager.RecordThumbnailFailure(operations.ThumbnailFailure{ID: id, Path: "/Files/" + id + ".mp4", UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	server := NewWorker(target.files, nil, nil, nil, manager, t.TempDir())
	expected := []operations.JobHistoryRef{
		{Kind: "calculate_size", ID: "scan", UpdatedAt: now},
		{Kind: "video_thumbnail", ID: "video", UpdatedAt: now, Path: "/Files/video.mp4"},
		{Kind: "calculate_size", ID: "completed-scan", UpdatedAt: now},
		{Kind: "calculate_size", ID: "interrupted-scan", UpdatedAt: now},
		{Kind: "calculate_size", ID: "cancelled-scan", UpdatedAt: now},
	}
	selection := append(slices.Clone(expected),
		expected[0],
		operations.JobHistoryRef{Kind: "video_thumbnail", ID: "retried-video", UpdatedAt: now.Add(-time.Nanosecond)},
		operations.JobHistoryRef{Kind: "calculate_size", ID: "copy", UpdatedAt: now},
		operations.JobHistoryRef{Kind: "calculate_size", ID: running.ID, UpdatedAt: running.UpdatedAt},
	)
	payload, err := json.Marshal(map[string]any{"jobs": selection})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/fs/jobs/remove-history", bytes.NewReader(payload)))
	var result struct {
		Removed []operations.JobHistoryRef `json:"removed"`
	}
	if response.Code != http.StatusOK {
		t.Fatalf("remove returned %d: %s", response.Code, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || !slices.Equal(result.Removed, expected) {
		t.Fatalf("removed %+v, want %+v, err=%v", result.Removed, expected, err)
	}

	// Check both the live manager and what a new process would load from SQLite.
	if operation, exists := manager.Get(running.ID); !exists || operation.State != operations.StateRunning {
		t.Fatal("running scan was affected")
	}
	if err := manager.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	reopened, err := operations.Open(database, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close(t.Context())
	for _, removed := range expected {
		if _, exists := reopened.Get(removed.ID); exists {
			t.Errorf("removed job %q remains in SQLite", removed.ID)
		}
	}
	for _, id := range []string{"other-scan", "copy"} {
		if _, exists := reopened.Get(id); !exists {
			t.Errorf("unexpected removal of %q", id)
		}
	}
	page, err := reopened.ListThumbnailFailures(t.Context(), "", "", false, nil, time.Time{})
	failures := page.Failures
	if err != nil || len(failures) != 1 || failures[0].ID != "retried-video" {
		t.Fatalf("remaining thumbnail failures: %+v, err=%v", failures, err)
	}
}
