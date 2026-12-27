// Package taskcontrol supplies cancellation-aware pause checkpoints for tasks.
package taskcontrol

import (
	"context"
	"sync"
)

type contextKey struct{}
type parkObserverKey struct{}

type Control struct {
	mu        sync.Mutex
	paused    bool
	changed   chan struct{}
	processes map[int]struct{}
}

func New() *Control { return &Control{changed: make(chan struct{}), processes: make(map[int]struct{})} }

func With(ctx context.Context, control *Control) context.Context {
	return context.WithValue(ctx, contextKey{}, control)
}

// SharePause carries the task's control into a separately leased operation.
func SharePause(ctx, task context.Context) context.Context {
	ctx = With(ctx, from(task))
	if observe, ok := task.Value(parkObserverKey{}).(func()); ok {
		ctx = OnPark(ctx, observe)
	}
	return ctx
}

// WhenPaused wakes a task waiting on another worker when its pause is requested.
func WhenPaused(ctx context.Context) <-chan struct{} {
	control := from(ctx)
	if control == nil {
		return nil
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.paused {
		ready := make(chan struct{})
		close(ready)
		return ready
	}
	return control.changed
}

// OnPark observes the worker reaching a pause checkpoint before it blocks.
func OnPark(ctx context.Context, observe func()) context.Context {
	if previous, ok := ctx.Value(parkObserverKey{}).(func()); ok {
		return context.WithValue(ctx, parkObserverKey{}, func() {
			observe()
			previous()
		})
	}
	return context.WithValue(ctx, parkObserverKey{}, observe)
}

// FinishBatch lets the parent reach the pause checkpoint after its bounded
// group of workers joins. The workers still observe cancellation.
func FinishBatch(ctx context.Context) context.Context {
	if ctx.Value(parkObserverKey{}) != nil {
		return With(ctx, nil)
	}
	return ctx
}

func from(ctx context.Context) *Control {
	control, _ := ctx.Value(contextKey{}).(*Control)
	return control
}

// Wait is a checkpoint, not a replacement for context cancellation semantics.
func Wait(ctx context.Context) error {
	control := from(ctx)
	if control == nil {
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		control.mu.Lock()
		paused, changed := control.paused, control.changed
		control.mu.Unlock()
		if !paused {
			return ctx.Err()
		}
		if observe, ok := ctx.Value(parkObserverKey{}).(func()); ok {
			observe()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}
