//go:build linux

package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"webfile/internal/identity"
	"webfile/internal/thumbnailcache"
)

func TestStartingWorkerDoesNotBlockReadyWorker(t *testing.T) {
	id, err := identity.Current()
	if err != nil {
		t.Fatal(err)
	}
	id.Home = t.TempDir()
	wrapper := filepath.Join(id.Home, "slow-worker")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > worker-args\ntouch starting\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	configuration := filepath.Join(id.Home, "config.json")
	if err := os.WriteFile(configuration, []byte(`{"roots":[{"name":"Files","path":"{home}"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", fmt.Sprintf("@webfile-worker-ready-%d", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	manager := NewManager(wrapper, configuration, t.TempDir(), "", "", thumbnailcache.NewAuthorizer())
	stateDir := t.TempDir()
	manager.SetLocalStateDir(stateDir)
	defer manager.Close()
	readyID := identity.Identity{UID: id.UID + 1}
	ready := &Process{Socket: listener.Addr().String()}
	manager.workers[readyID.UID] = ready
	startup, stopStartup := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopStartup()
	result := make(chan error, 1)
	go func() {
		_, err := manager.Ensure(startup, id)
		result <- err
	}()
	for {
		if _, err := os.Stat(filepath.Join(id.Home, "starting")); err == nil {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("startup finished before the ready-worker check: %v", err)
		case <-startup.Done():
			t.Fatal("slow worker did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	request, stopRequest := context.WithTimeout(context.Background(), time.Second)
	args, err := os.ReadFile(filepath.Join(id.Home, "worker-args"))
	if err != nil || !strings.Contains(string(args), "-state-dir\n"+stateDir+"\n") {
		t.Errorf("development state directory was not forwarded: %q, %v", args, err)
	}
	defer stopRequest()
	got, err := manager.Ensure(request, readyID)
	if err != nil || got != ready || request.Err() != nil {
		t.Fatalf("ready worker was delayed: process=%v err=%v context=%v", got, err, request.Err())
	}
	stopStartup()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("startup returned %v after cancellation", err)
	}
}

func TestWorkerExitHelper(t *testing.T) {
	if os.Getenv("WEBFILE_WORKER_EXIT_HELPER") != "1" {
		return
	}
	var socket string
	for index, argument := range os.Args {
		if argument == "-socket" && index+1 < len(os.Args) {
			socket = os.Args[index+1]
		}
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connection, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()
	time.Sleep(20 * time.Millisecond)
}

func TestLocalWorkerExitCanBeCheckedConcurrently(t *testing.T) {
	t.Setenv("WEBFILE_WORKER_EXIT_HELPER", "1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "worker-helper")
	if err := os.WriteFile(wrapper, []byte(fmt.Sprintf("#!/bin/sh\nexec %q -test.run '^TestWorkerExitHelper$' -- \"$@\"\n", executable)), 0700); err != nil {
		t.Fatal(err)
	}
	id, err := identity.Current()
	if err != nil {
		t.Fatal(err)
	}
	id.Home = t.TempDir()
	configuration := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configuration, []byte(`{"roots":[{"name":"Files","path":"{home}"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(wrapper, configuration, t.TempDir(), "", "", thumbnailcache.NewAuthorizer())
	t.Cleanup(func() { _ = manager.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	process, err := manager.Ensure(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for process.alive() {
		if ctx.Err() != nil {
			t.Fatal("worker exit was not observed")
		}
		runtime.Gosched()
	}
}
