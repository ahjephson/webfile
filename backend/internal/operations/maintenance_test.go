package operations

import (
	"context"
	"testing"
	"time"
)

func TestMaintenanceJobsUseSeparateSlotsAndFileHistoryClearPreservesThem(t *testing.T) {
	manager := New(1)
	defer manager.Close(t.Context())
	release := make(chan struct{})
	hold := func(ctx context.Context, _ Reporter) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	thumb := manager.Start(ThumbnailScanJobKind, []string{"/Files/videos"}, "", hold)
	duplicate := manager.Start(ThumbnailScanJobKind, []string{"/Files/videos"}, "", hold)
	queued := manager.Start(ThumbnailScanJobKind, []string{"/Files/other"}, "", hold)
	sizes := manager.Start(ManagedSizeJobKind, []string{"/Files/videos"}, "", hold)
	move := manager.Start("move", []string{"/Files/videos"}, "/Files/archive", hold)
	if duplicate.ID != thumb.ID || queued.State != StateQueued || thumb.State != StateRunning ||
		sizes.State != StateRunning || move.State != StateRunning {
		t.Fatalf("unexpected slot state: thumbnail=%s duplicate=%s queued=%s sizes=%s move=%s",
			thumb.State, duplicate.State, queued.State, sizes.State, move.State)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		finished := 0
		for _, operation := range manager.List() {
			if operation.State == StateCompleted {
				finished++
			}
		}
		if finished == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("all jobs and the file task should have completed")
		}
		time.Sleep(time.Millisecond)
	}
	if count, err := manager.ClearFileTaskHistory(); count != 1 || err != nil {
		t.Fatalf("cleared %d file tasks, err=%v", count, err)
	}
	if got := manager.List(); len(got) != 3 {
		t.Fatalf("file-task history clearing removed a maintenance job: %+v", got)
	}
}
