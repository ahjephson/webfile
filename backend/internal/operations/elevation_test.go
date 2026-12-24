package operations

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestElevationExpiryFinishesRunningCopiesAndMovesOnly(t *testing.T) {
	m := newManager(nil, 20, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defer func() { _ = m.Close(ctx) }()

	finish := make(chan struct{})
	transfer := func(ctx context.Context, _ Reporter) error {
		select {
		case <-finish:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	copy := m.StartTask("copy", nil, "", TaskOptions{Paths: []string{"/copy"}}, transfer)
	move := m.StartTask("move", nil, "", TaskOptions{Paths: []string{"/move"}}, transfer)
	if _, err := m.StartNow(move.ID); err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 2)
	unexpected := func(_ context.Context, r Reporter) error {
		started <- r.ID()
		return nil
	}
	queued := m.Start("copy", nil, "", unexpected)
	job := m.Start(ManagedSizeJobKind, []string{"/folder"}, "", func(ctx context.Context, _ Reporter) error {
		<-ctx.Done()
		return ctx.Err()
	})

	drained := make(chan error, 1)
	go func() { drained <- m.DrainElevatedTransfers(ctx) }()
	awaitTask(t, m, queued.ID, StateInterrupted)
	awaitTask(t, m, job.ID, StateCancelled)
	if added := m.Start("move", nil, "", unexpected); added.State != StateFailed {
		t.Fatalf("admitted a new transfer after expiry: %+v", added)
	}
	if _, err := m.StartNow(queued.ID); err == nil {
		t.Fatal("started a queued transfer after expiry")
	}
	for _, id := range []string{copy.ID, move.ID} {
		awaitTask(t, m, id, StateRunning)
	}
	select {
	case err := <-drained:
		t.Fatalf("worker drained before completing its transfers: %v", err)
	default:
	}
	close(finish)
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
	awaitTask(t, m, copy.ID, StateCompleted)
	awaitTask(t, m, move.ID, StateCompleted)
	select {
	case id := <-started:
		t.Fatalf("unexpected transfer started: %s", id)
	default:
	}
}

func TestElevatedTransferCannotWaitForInputAfterDeadline(t *testing.T) {
	m := New(20)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defer func() { _ = m.Close(ctx) }()
	conflict := make(chan struct{})
	task := m.StartTask("copy", nil, "", TaskOptions{InputHandler: func(json.RawMessage) error { return nil }}, func(ctx context.Context, r Reporter) error {
		select {
		case <-conflict:
			if err := r.SetInput("conflict"); err != nil {
				return err
			}
			return ErrAwaitingInput
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	m.SetElevationDeadline(time.Now().Add(-time.Second))
	close(conflict)
	awaitTask(t, m, task.ID, StateCancelled)
	if _, err := m.SubmitInput(task.ID, nil); err == nil {
		t.Fatal("accepted a decision after expiry")
	}
}
