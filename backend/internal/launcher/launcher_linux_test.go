//go:build linux

package launcher

import (
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestElevatedStateLockFencesRecoveryUntilWorkerExits(t *testing.T) {
	state := t.TempDir()
	worker, err := LockElevatedState(state)
	if err != nil {
		t.Fatal(err)
	}
	if lock, err := LockElevatedState(state); !errors.Is(err, syscall.EWOULDBLOCK) {
		if lock != nil {
			_ = lock.Close()
		}
		t.Fatalf("recovery was not fenced by the live worker: %v", err)
	}
	if err := worker.Close(); err != nil {
		t.Fatal(err)
	}
	recovery, err := LockElevatedState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer recovery.Close()
}

func TestDropElevationRetainsTokenUntilWorkerExitIsConfirmed(t *testing.T) {
	command := exec.Command("sleep", "60")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done, exited := make(chan struct{}), make(chan struct{})
	confirmExit := make(chan struct{})
	confirm := sync.OnceFunc(func() { close(confirmExit) })
	go func() {
		_ = command.Wait()
		close(exited)
		<-confirmExit
		close(done)
	}()
	t.Cleanup(func() {
		confirm()
		_ = command.Process.Kill()
		<-done
	})
	token, err := RandomElevationToken()
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{elevated: map[string]workerProcess{token: {cmd: command, done: done}}}
	client, launcher := net.Pipe()
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(6 * time.Second))
	go server.handle(launcher, 0)
	if err := json.NewEncoder(client).Encode(Request{Action: "drop-elevation", ElevationToken: token}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("launcher did not stop the worker")
	}
	server.mu.Lock()
	_, tracked := server.elevated[token]
	server.mu.Unlock()
	if !tracked {
		t.Fatal("a concurrent revocation could succeed before the launcher confirmed exit")
	}
	confirm()
	var response Response
	if err := json.NewDecoder(client).Decode(&response); err != nil || !response.OK {
		t.Fatalf("drop elevation: %+v %v", response, err)
	}
	select {
	case <-done:
	default:
		t.Fatal("launcher acknowledged revocation while the worker was still running")
	}
}

func TestWorkerLivenessDuringExitAndShutdown(t *testing.T) {
	command := exec.Command("sh", "-c", "sleep 0.02")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	worker := workerProcess{cmd: command, done: done}
	go func() { _ = command.Wait(); close(done) }()
	server := &Server{workers: map[uint32]workerProcess{}, elevated: map[string]workerProcess{}}
	deadline := time.Now().Add(5 * time.Second)
	for worker.alive() {
		server.mu.Lock()
		server.workers[1000] = worker
		server.elevated["test"] = worker
		server.mu.Unlock()
		server.stopAll()
		if time.Now().After(deadline) {
			t.Fatal("worker exit was not observed")
		}
		runtime.Gosched()
	}
	if (workerProcess{}).alive() {
		t.Fatal("missing worker reported alive")
	}
}

func TestElevationHistoryDistinguishesUnknownAndDrainingWorkers(t *testing.T) {
	token, err := RandomElevationToken()
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{elevated: map[string]workerProcess{token: {done: make(chan struct{})}}}
	read := func() Response {
		t.Helper()
		client, launcher := net.Pipe()
		defer client.Close()
		_ = client.SetDeadline(time.Now().Add(time.Second))
		go server.handle(launcher, 0)
		if err := json.NewEncoder(client).Encode(Request{Action: "elevation-history", ElevationToken: token}); err != nil {
			t.Fatal(err)
		}
		var response Response
		if err := json.NewDecoder(client).Decode(&response); err != nil || !response.OK {
			t.Fatalf("elevation history: %+v %v", response, err)
		}
		return response
	}
	if response := read(); response.Finished {
		t.Fatal("a tracked worker was reported finished")
	}
	server.mu.Lock()
	delete(server.elevated, token)
	server.mu.Unlock()
	if response := read(); !response.Finished || len(response.Tasks) != 0 {
		t.Fatalf("unknown worker did not return empty final history: %+v", response)
	}
}

func TestRandomElevationTokenIsValidAndUnique(t *testing.T) {
	first, err := RandomElevationToken()
	if err != nil {
		t.Fatal(err)
	}
	second, err := RandomElevationToken()
	if err != nil {
		t.Fatal(err)
	}
	if !validToken(first) || !validToken(second) {
		t.Fatalf("generated invalid tokens: %q %q", first, second)
	}
	if first == second {
		t.Fatal("generated duplicate elevation tokens")
	}
}

func TestValidTokenRejectsMalformedValues(t *testing.T) {
	for _, value := range []string{"", "abc", string(make([]byte, 64))} {
		if validToken(value) {
			t.Fatalf("accepted malformed token %q", value)
		}
	}
}
