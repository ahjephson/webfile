package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"webfile/internal/operations"
)

func TestSameFilesystemMovePassesOverlappingQueuedTask(t *testing.T) {
	s, root := testDownloadServer(t)
	t.Cleanup(s.files.Close)
	s.ops = operations.New(50)
	t.Cleanup(func() { _ = s.ops.Close(context.Background()) })
	for _, dir := range []string{"destination", "busy", "archive-source"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"item", "busy/item", "conflict", "destination/conflict"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	block := func(ctx context.Context, _ operations.Reporter) error {
		<-ctx.Done()
		return ctx.Err()
	}
	options := operations.TaskOptions{Cancellable: true}
	copy := s.startTask("copy", []string{"/Files/busy"}, "/Files/copy-output", options, block)
	archive := s.startTask("archive", []string{"/Files/archive-source"}, "", options, block)
	if _, err := s.ops.StartNow(archive.ID); err != nil {
		t.Fatal(err)
	}
	queued := s.startTask("copy", []string{"/Files/item"}, "/Files/other-output", options, block)
	if queued.State != operations.StateQueued || queued.QueuePosition != 1 {
		t.Fatalf("copy was not first in the queue: %+v", queued)
	}
	startMove := func(source string) operations.Operation {
		t.Helper()
		body, err := json.Marshal(operationRequest{Kind: "move", Sources: []string{source}, Destination: "/Files/destination"})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		s.startOperation(response, httptest.NewRequest(http.MethodPost, "/api/fs/operations", bytes.NewReader(body)))
		if response.Code != http.StatusAccepted {
			t.Fatal(response.Code, response.Body.String())
		}
		var op operations.Operation
		if err := json.Unmarshal(response.Body.Bytes(), &op); err != nil {
			t.Fatal(err)
		}
		return op
	}
	move := startMove("/Files/item")
	deadline := time.Now().Add(5 * time.Second)
	for move.State != operations.StateCompleted {
		if time.Now().After(deadline) || move.State == operations.StateFailed {
			t.Fatalf("move did not complete while both regular slots were busy: %+v", move)
		}
		time.Sleep(time.Millisecond)
		move, _ = s.ops.Get(move.ID)
	}
	if !move.UndoAvailable {
		t.Fatal("early move did not retain undo")
	}
	if data, err := os.ReadFile(filepath.Join(root, "destination", "item")); err != nil || string(data) != "item" {
		t.Fatalf("destination contains %q: %v", data, err)
	}
	for _, test := range []struct {
		source string
		name   string
	}{
		{"/Files/busy/item", "overlapping move"},
		{"/Files/conflict", "move with a destination conflict"},
	} {
		if op := startMove(test.source); op.State != operations.StateQueued {
			t.Errorf("%s should stay queued: %+v", test.name, op)
		}
	}
	if op, _ := s.ops.Get(copy.ID); op.State != operations.StateRunning {
		t.Fatalf("the running copy was interrupted: %+v", op)
	}
	if op, _ := s.ops.Get(queued.ID); op.State != operations.StateQueued || op.QueuePosition != 1 {
		t.Fatalf("the queued copy lost its place: %+v", op)
	}
}
