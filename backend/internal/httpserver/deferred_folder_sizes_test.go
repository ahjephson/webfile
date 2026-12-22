package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"webfile/internal/filesystem"
	"webfile/internal/foldersizecache"
	"webfile/internal/operations"
)

func TestWideDirectoryStartsDeferredLookupAndBindsTokenToSession(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "wide")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 1000 {
		if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("%04d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	resolver, err := filesystem.NewResolver([]filesystem.Root{{Name: "Files", Path: root}})
	if err != nil {
		t.Fatal(err)
	}
	policy, _ := foldersizecache.DefaultOptions().Policy()
	policy.DirectSQLite = true
	cache, err := foldersizecache.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "sizes.db"), policy)
	if err != nil {
		t.Fatal(err)
	}
	service := filesystem.NewServiceWithOptions(resolver, 1024, filesystem.ThumbnailOptions{}, cache)
	t.Cleanup(service.Close)
	if err := cache.Persist(t.Context(), []foldersizecache.Update{{
		Path: filepath.Join(dir, "0999"), Entry: foldersizecache.Entry{Size: 25, CalculatedAt: time.Now()},
	}}); err != nil {
		t.Fatal(err)
	}
	manager := operations.New(10)
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	worker := NewWorker(service, nil, nil, nil, manager, t.TempDir())
	handler := worker.Handler()
	get := func(path, session string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set(folderSizeSessionHeader, session)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	listPath := "/api/fs/dir?path=/Files/wide"
	initial := get(listPath+"&defer_folder_sizes=1", "owner")
	var listing directoryResponse
	if err := json.Unmarshal(initial.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if initial.Code != http.StatusOK || !initial.Flushed || listing.FolderSizes == nil ||
		listing.FolderSizes.Status != "deferred" || len(listing.Entries) != 1000 || listing.Entries[999].SizeStatus != "" {
		t.Fatalf("expected names-only listing with deferred sizes, status %d", initial.Code)
	}
	token := listing.FolderSizes.Token
	job, ok := worker.deferredSizes.jobs.Load(token)
	if !ok {
		t.Fatal("missing lookup job")
	}
	select {
	case <-job.(*deferredSizeJob).done:
	case <-time.After(3 * time.Second):
		t.Fatal("lookup did not finish before the follow-up request")
	}
	sizesPath := "/api/fs/dir/folder-sizes?token=" + url.QueryEscape(token)
	if response := get(sizesPath, "other-session"); response.Code != http.StatusNotFound {
		t.Fatalf("wrong session received cache data: %d", response.Code)
	}
	response := get(sizesPath, "owner")
	var sizes []filesystem.DirectoryFolderSize
	if err := json.Unmarshal(response.Body.Bytes(), &sizes); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || len(sizes) != 1 || sizes[0].Path != "/Files/wide/0999" || sizes[0].Size != 25 {
		t.Fatalf("unexpected deferred response: %d %s", response.Code, response.Body.String())
	}
	if response := get(sizesPath, "owner"); response.Code != http.StatusNotFound {
		t.Fatalf("consumed token was accepted again: %d", response.Code)
	}

	legacy := get(listPath, "owner")
	var inline directoryResponse
	if err := json.Unmarshal(legacy.Body.Bytes(), &inline); err != nil {
		t.Fatal(err)
	}
	if inline.FolderSizes != nil || len(inline.Entries) != 1000 || inline.Entries[999].Size != 25 {
		t.Fatal("legacy client did not receive inline sizes")
	}
}
