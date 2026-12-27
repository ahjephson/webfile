package operations

import (
	"context"
	"testing"
	"time"

	"webfile/internal/taskcontrol"
)

func TestMaintenanceSuspensionParksRunningWorkAndHoldsQueuedJobs(t *testing.T) {
	manager := New(20)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	defer func() { _ = manager.Close(ctx) }()
	checkpoint, resumed, first := make(chan struct{}), make(chan struct{}), make(chan struct{})
	manager.StartTask(ManagedSizeJobKind, []string{"/first"}, "", TaskOptions{Cancellable: true}, func(ctx context.Context, _ Reporter) error {
		close(first)
		select {
		case <-checkpoint:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := taskcontrol.Wait(ctx); err != nil {
			return err
		}
		close(resumed)
		return nil
	})
	wait := func(label string, result <-chan struct{}) {
		t.Helper()
		select {
		case <-result:
		case <-ctx.Done():
			t.Fatalf("%s did not start", label)
		}
	}
	wait("initial refresh", first)
	if _, err := manager.SetMaintenanceSuspension(ctx, ManagedSizeJobKind, true); err != nil {
		t.Fatal(err)
	}
	close(checkpoint)
	next := make(chan struct{})
	queued := manager.StartTask(ManagedSizeJobKind, []string{"/next"}, "", TaskOptions{Cancellable: true}, func(context.Context, Reporter) error {
		close(next)
		return nil
	})
	if queued.State != StateQueued || !queued.Paused {
		t.Fatalf("new refresh was not held: %+v", queued)
	}
	thumbnail := make(chan struct{})
	manager.StartTask(ThumbnailScanJobKind, []string{"/thumbnails"}, "", TaskOptions{}, func(context.Context, Reporter) error {
		close(thumbnail)
		return nil
	})
	wait("independent thumbnail scan", thumbnail)
	select {
	case <-resumed:
		t.Fatal("running folder refresh crossed a suspended checkpoint")
	default:
	}
	if _, err := manager.SetMaintenanceSuspension(ctx, ManagedSizeJobKind, false); err != nil {
		t.Fatal(err)
	}
	wait("resumed refresh", resumed)
	wait("queued refresh", next)
}

func TestIndividualMaintenancePauseSurvivesWorkerResume(t *testing.T) {
	for _, kind := range []string{ManagedSizeJobKind, ThumbnailScanJobKind} {
		t.Run(kind, func(t *testing.T) {
			manager := New(20)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			defer func() { _ = manager.Close(ctx) }()
			started, checkpoint, continued := make(chan struct{}), make(chan struct{}), make(chan struct{})
			job := manager.StartTask(kind, []string{"/first"}, "", TaskOptions{Cancellable: true}, func(ctx context.Context, _ Reporter) error {
				close(started)
				select {
				case <-checkpoint:
				case <-ctx.Done():
					return ctx.Err()
				}
				if err := taskcontrol.Wait(ctx); err != nil {
					return err
				}
				close(continued)
				return nil
			})
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("job did not start")
			}
			if _, err := manager.SetPaused(job.ID, true); err != nil {
				t.Fatal(err)
			}
			close(checkpoint)
			next := manager.StartTask(kind, []string{"/next"}, "", TaskOptions{Cancellable: true}, func(context.Context, Reporter) error { return nil })
			waitForState(t, manager, next.ID, StateCompleted)
			for _, suspended := range []bool{true, false} {
				if _, err := manager.SetMaintenanceSuspension(ctx, kind, suspended); err != nil {
					t.Fatal(err)
				}
				if view, _ := manager.Get(job.ID); !view.Paused || view.WorkerPaused != suspended {
					t.Fatalf("unexpected pause after worker suspension=%t: %+v", suspended, view)
				}
			}
			select {
			case <-continued:
				t.Fatal("resuming the worker cleared an individual pause")
			default:
			}
			if _, err := manager.SetPaused(job.ID, false); err != nil {
				t.Fatal(err)
			}
			waitForState(t, manager, job.ID, StateCompleted)
		})
	}
}
