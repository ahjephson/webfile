package main

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"webfile/internal/operations"
)

func TestElevatedWorkerClosesRequestAccessAndCanBeRevokedWhileDraining(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	manager := operations.New(20)
	defer func() { _ = manager.Close(ctx) }()

	protected := make(chan struct{})
	transfer := manager.Start("move", nil, "", func(ctx context.Context, _ operations.Reporter) error {
		<-ctx.Done()
		close(protected)
		return ctx.Err()
	})
	expiresAt := time.Now().Add(500 * time.Millisecond)
	manager.SetElevationDeadline(expiresAt)
	served := make(chan error, 1)
	entered := make(chan struct{})
	accessEnded := make(chan struct{})
	releaseHandler := make(chan struct{})
	defer close(releaseHandler)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(accessEnded)
		<-releaseHandler
	})
	backgroundStopped := make(chan struct{})
	go func() {
		served <- serveFilesystemWorker(workerCtx, expiresAt, listener, func(context.Context) http.Handler { return handler }, manager, func() {
			close(backgroundStopped)
		})
	}()
	url := "http://" + listener.Addr().String()
	client := &http.Client{Timeout: time.Second}
	requestDone := make(chan error, 1)
	go func() {
		response, err := client.Get(url)
		if err == nil {
			_ = response.Body.Close()
		}
		requestDone <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("worker never accepted the request")
	}
	select {
	case <-accessEnded:
	case <-ctx.Done():
		t.Fatal("existing elevated request outlived its deadline")
	}
	if err := <-requestDone; err == nil {
		t.Fatal("existing request remained connected after expiry")
	}
	response, err := client.Get(url)
	if err == nil {
		defer response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("unexpected response from expired worker: %s", response.Status)
		}
	}
	if op, _ := manager.Get(transfer.ID); op.State != operations.StateRunning {
		t.Fatalf("expiry stopped a running move: %+v", op)
	}
	select {
	case <-backgroundStopped:
	case <-ctx.Done():
		t.Fatal("expiry left detached background work running")
	}

	// The launcher sends SIGTERM on manual revocation, which cancels workerCtx.
	stop()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("manual revocation did not end the drain")
	}
	if err := manager.Close(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-protected:
		if op, _ := manager.Get(transfer.ID); op.State != operations.StateCancelled {
			t.Fatalf("manual revocation did not cancel move: %+v", op)
		}
	default:
		t.Fatal("manual revocation did not cancel the transfer context")
	}
}
