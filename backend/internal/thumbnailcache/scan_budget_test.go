package thumbnailcache

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanPermitIsSharedAcrossWorkerClients(t *testing.T) {
	const entriesPerSecond = 1
	socket := filepath.Join(t.TempDir(), "scan.sock")
	listener, err := Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	auth := NewAuthorizer()
	first, err := auth.Issue(uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	second, err := auth.Issue(uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{
		Handler: auth.Handler(NewScanBudget(entriesPerSecond).Handler(
			NewScanBudget(entriesPerSecond).FolderSizeHandler(http.NotFoundHandler()))),
		ConnContext: ConnContext,
	}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })
	firstWorker, secondWorker := NewClient(socket, first), NewClient(socket, second)
	if err := firstWorker.WaitForScanPermit(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	quick, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if err := secondWorker.WaitForScanPermit(quick, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second worker was able to bypass shared pacing: %v", err)
	}
	if err := NewClient(socket, "unissued").WaitForScanPermit(t.Context(), 1); err == nil {
		t.Fatal("unauthorized client obtained a scan permit")
	}
	if err := firstWorker.WaitForScanPermit(t.Context(), MaxScanBatch+1); err == nil {
		t.Fatal("broker accepted an oversized scan batch")
	}
	if err := firstWorker.WaitForFolderSizeScanPermit(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	quickFolderSize, cancelFolderSize := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancelFolderSize()
	if err := secondWorker.WaitForFolderSizeScanPermit(quickFolderSize, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second worker was able to bypass the shared folder-size limit: %v", err)
	}
	if err := NewClient(socket, "unissued").WaitForFolderSizeScanPermit(t.Context(), 1); err == nil {
		t.Fatal("unauthorized client obtained a folder-size scan permit")
	}
}
