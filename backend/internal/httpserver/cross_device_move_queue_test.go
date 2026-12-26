package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"webfile/internal/filesystem"
	"webfile/internal/operations"
)

func crossDeviceMoveServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	root := t.TempDir()
	targetRoot, err := os.MkdirTemp("/dev/shm", "webfile-queued-moves-")
	if err != nil {
		t.Skipf("a second filesystem is unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(targetRoot) })
	sourceInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	targetInfo, err := os.Stat(targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	if sourceInfo.Sys().(*syscall.Stat_t).Dev == targetInfo.Sys().(*syscall.Stat_t).Dev {
		t.Skip("test requires two separate filesystems")
	}
	resolver, err := filesystem.NewResolver([]filesystem.Root{
		{Name: "Files", Path: root, ExcludedNames: []string{"retained.marker"}},
		{Name: "Other disk", Path: targetRoot, ExcludedNames: []string{"retained.marker"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{files: filesystem.NewService(resolver, 1024)}
	t.Cleanup(server.files.Close)
	manager, err := operations.Open(filepath.Join(t.TempDir(), "tasks.db"), 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	server.ops = manager
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	return server, root, targetRoot
}

func TestCrossDeviceQueuedMovesRemainInHistoryWhenOneFailsAndAnotherNeedsInput(t *testing.T) {
	server, root, targetRoot := crossDeviceMoveServer(t)
	manager := server.ops
	destination := filepath.Join(targetRoot, "destination")
	if err := os.Mkdir(destination, 0700); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	manager.StartTask("copy", nil, "", operations.TaskOptions{Paths: []string{root}}, func(ctx context.Context, _ operations.Reporter) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	request := func(method, url string, body []byte, handler http.HandlerFunc, code int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(method, url, bytes.NewReader(body)))
		if w.Code != code {
			t.Fatalf("%s %s: got %d, body %s", method, url, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	const count = 6
	var tasks [count]operations.Operation
	var files [count]map[string][]byte
	for index := range tasks {
		name := fmt.Sprintf("move-%d", index)
		sources := []string{"/Files/" + name}
		files[index] = map[string][]byte{name: []byte(name)}
		switch index {
		case 2:
			files[index][name] = bytes.Repeat([]byte(name), 32768)
		case 3:
			files[index] = map[string][]byte{name + "/one": []byte("one"), name + "/two": []byte("two")}
			if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, name, "retained.marker"), []byte("excluded from transfer"), 0600); err != nil {
				t.Fatal(err)
			}
		case 4:
			files[index][name+"-extra"] = []byte("extra")
			sources = append(sources, "/Files/"+name+"-extra")
		}
		for path, data := range files[index] {
			if err := os.WriteFile(filepath.Join(root, path), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		target := "/Other disk/destination"
		if index == 0 {
			target = "/Other disk/absent"
		}
		body, err := json.Marshal(operationRequest{Kind: "move", Sources: sources, Destination: target})
		if err != nil {
			t.Fatal(err)
		}
		result := request(http.MethodPost, "/api/fs/operations", body, server.startOperation, http.StatusAccepted)
		if err := json.Unmarshal(result, &tasks[index]); err != nil || tasks[index].State != operations.StateQueued {
			t.Fatalf("move %d was not queued: %s (%v)", index, result, err)
		}
	}
	if err := os.Remove(filepath.Join(root, "move-1")); err != nil {
		t.Fatal(err)
	}
	close(release)
	for index, task := range tasks {
		want := operations.StateCompleted
		switch index {
		case 0:
			want = operations.StateFailed
		case 1:
			want = operations.StateAwaitingInput
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			current, ok := manager.Get(task.ID)
			if ok && current.State == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("move %d never reached %s: %+v", index, want, current)
			}
			time.Sleep(time.Millisecond)
		}
		if index >= 2 {
			for name, want := range files[index] {
				data, err := os.ReadFile(filepath.Join(destination, name))
				if err != nil || !bytes.Equal(data, want) {
					t.Fatalf("move %d has missing or incorrect destination data for %s: %v", index, name, err)
				}
				if _, err := os.Stat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("move %d still present at the source: %v", index, err)
				}
			}
		}
	}
	if !manager.Cancel(tasks[1].ID) {
		t.Fatal("could not cancel the move waiting for input")
	}
	body := request(http.MethodGet, "/api/fs/operations", nil, server.listOperations, http.StatusOK)
	var history struct{ Operations []operations.Operation }
	if err := json.Unmarshal(body, &history); err != nil {
		t.Fatal(err)
	}
	recorded := make(map[string]operations.Operation)
	for _, task := range history.Operations {
		if task.Kind == "undo_move" {
			t.Fatalf("unexpected undo task: %+v", task)
		}
		recorded[task.ID] = task
	}
	for index, task := range tasks {
		want := operations.StateCompleted
		if index == 0 {
			want = operations.StateFailed
		} else if index == 1 {
			want = operations.StateCancelled
		}
		if recorded[task.ID].State != want {
			t.Fatalf("move %d is missing its history state %s: %+v", index, want, recorded[task.ID])
		}
	}
	if _, err := os.Stat(filepath.Join(root, "move-3", "retained.marker")); err != nil {
		t.Fatalf("excluded source was moved or removed: %v", err)
	}
	partial := recorded[tasks[3].ID]
	if len(partial.Diagnostics) != 1 || !partial.Diagnostics[0].Warning ||
		partial.Diagnostics[0].Detail != "Source folder /Files/move-3 was kept because it still contains items." {
		t.Fatalf("partially moved folder should be visible under Needs attention: %+v", partial)
	}
}

func TestCrossDeviceUndoReportsRetainedSource(t *testing.T) {
	server, root, targetRoot := crossDeviceMoveServer(t)
	folder := filepath.Join(root, "folder")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "visible"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	waitForMove := func(response *httptest.ResponseRecorder) operations.Operation {
		t.Helper()
		if response.Code != http.StatusAccepted {
			t.Fatalf("request returned %d: %s", response.Code, response.Body)
		}
		var started operations.Operation
		if err := json.Unmarshal(response.Body.Bytes(), &started); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			current, _ := server.ops.Get(started.ID)
			if current.State == operations.StateCompleted {
				return current
			}
			if current.State == operations.StateFailed {
				t.Fatalf("task failed: %+v", current)
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("task did not finish")
		return operations.Operation{}
	}
	response := httptest.NewRecorder()
	server.startOperation(response, httptest.NewRequest(http.MethodPost, "/api/fs/operations",
		bytes.NewBufferString(`{"kind":"move","sources":["/Files/folder"],"destination":"/Other disk"}`)))
	original := waitForMove(response)
	if !original.UndoAvailable {
		t.Fatalf("completed move has no Undo: %+v", original)
	}
	retained := filepath.Join(targetRoot, "folder", "retained.marker")
	if err := os.WriteFile(retained, []byte("excluded from undo"), 0600); err != nil {
		t.Fatal(err)
	}
	undo := httptest.NewRequest(http.MethodPost, "/api/fs/operations/"+original.ID+"/undo", nil)
	undo.SetPathValue("id", original.ID)
	response = httptest.NewRecorder()
	server.undoOperation(response, undo)
	result := waitForMove(response)
	if result.Message != "Move partially undone · 1 source folder retained" || len(result.Diagnostics) != 1 ||
		!result.Diagnostics[0].Warning || result.Diagnostics[0].Detail != "Source folder /Other disk/folder was kept because it still contains items." {
		t.Fatalf("partial undo did not report its result: %+v", result)
	}
	if _, err := os.Stat(retained); err != nil {
		t.Fatalf("excluded item was not kept: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(folder, "visible")); err != nil || string(data) != "original" {
		t.Fatalf("visible item was not restored: %q, %v", data, err)
	}
}
