//go:build linux

package watch

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestWatchAliasesShareEventsUntilLastSubscriptionCloses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	manager, err := New(Options{Polling: PollingDisabled})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	originalEvents, closeOriginal, err := manager.Subscribe(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOriginal()
	aliasEvents, closeAlias, err := manager.Subscribe(alias)
	if err != nil {
		t.Fatal(err)
	}
	defer closeAlias()
	wait := func(events <-chan Event) {
		t.Helper()
		select {
		case <-events:
		case <-time.After(2 * time.Second):
			t.Fatal("shared watch stopped sending events")
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "first"), 0o700); err != nil {
		t.Fatal(err)
	}
	wait(originalEvents)
	wait(aliasEvents)
	closeAlias()
	if err := os.Mkdir(filepath.Join(dir, "second"), 0o700); err != nil {
		t.Fatal(err)
	}
	wait(originalEvents)
}

func TestWatchingReplacementDirectoryContinuesInvalidating(t *testing.T) {
	t.Parallel()
	for _, polling := range []PollingMode{PollingAuto, PollingDisabled} {
		for _, replacement := range []string{"rename", "delete"} {
			t.Run(string(polling)+"/"+replacement, func(t *testing.T) {
				t.Parallel()
				parent := t.TempDir()
				dir := filepath.Join(parent, "current")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				manager, err := New(Options{Polling: polling, PollInterval: 25 * time.Millisecond})
				if err != nil {
					t.Fatal(err)
				}
				defer manager.Close()
				events, cancel, err := manager.Subscribe(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer cancel()
				wait := func() {
					t.Helper()
					select {
					case <-events:
					case <-time.After(2 * time.Second):
						t.Fatal("replacement directory stopped invalidating")
					}
				}
				for round := 0; round < 3; round++ {
					if replacement == "rename" {
						err = os.Rename(dir, filepath.Join(parent, fmt.Sprintf("parked-%d", round)))
					} else {
						err = os.RemoveAll(dir)
					}
					if err != nil {
						t.Fatal(err)
					}
					wait() // Consume the event while the path is absent.
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "initial"), []byte("new"), 0o600); err != nil {
						t.Fatal(err)
					}
					wait() // Reappearance must also invalidate the old listing.
					if err := os.WriteFile(filepath.Join(dir, "later"), []byte("later"), 0o600); err != nil {
						t.Fatal(err)
					}
					wait()
				}
			})
		}
	}
}

func TestWatchingCurrentDirectoryInvalidatesOnChange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manager, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	events, cancel, err := manager.Subscribe(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()

	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case event := <-events:
		if event.Kind != "invalidate" {
			t.Fatalf("got %q", event.Kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for inotify invalidation")
	}
}

func TestDirectorySnapshotChangesWhenDirectoryContentsChange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	before, err := readDirectorySnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := readDirectorySnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if maps.Equal(before.entries, after.entries) || len(addedDirectories(before.entries, after.entries)) != 0 {
		t.Fatal("a new file should change the snapshot without reporting a directory addition")
	}
}

func TestDirectorySnapshotIgnoresExtractionStaging(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	before, err := readDirectorySnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".webfile-extract-operation"), 0o700); err != nil {
		t.Fatal(err)
	}
	after, err := readDirectorySnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before.entries, after.entries) {
		t.Fatal("hidden extraction staging changed the visible directory snapshot")
	}
}

func TestWatchReportsOnlyUnambiguousNewDirectories(t *testing.T) {
	dir := t.TempDir()
	manager, err := New(Options{Polling: PollingDisabled})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	events, unsubscribe, err := manager.Subscribe(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	if err := os.Mkdir(filepath.Join(dir, "new"), 0700); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		if !slices.Equal(event.AddedDirectories, []string{"new"}) || event.PreviousModified.IsZero() || event.Modified.IsZero() {
			t.Fatalf("new directory was not identified: %+v", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing directory addition")
	}
	if err := os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "renamed")); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		if len(event.AddedDirectories) != 0 {
			t.Fatalf("rename was reported as an addition: %+v", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing directory rename")
	}
}

func TestDisabledPollingUsesOnlyInotify(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manager, err := New(Options{Polling: PollingDisabled})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	_, cancel, err := manager.Subscribe(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()

	manager.mu.Lock()
	poll := manager.dirs[dir].poll
	manager.mu.Unlock()
	if poll {
		t.Fatal("polling was enabled")
	}
}

func TestWatchBurstIsCoalescedAfterQuietPeriod(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manager, err := New(Options{Polling: PollingDisabled})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	events, cancel, err := manager.Subscribe(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	for index := 0; index < 5; index++ {
		name := filepath.Join(dir, string(rune('a'+index)))
		if err := os.WriteFile(name, []byte("value"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-events:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalesced event")
	}
	select {
	case event := <-events:
		t.Fatalf("unexpected extra event: %v", event)
	case <-time.After(350 * time.Millisecond):
	}
}

func TestWatchingDeletedDirectoryStillInvalidates(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "watched")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manager, err := New(Options{Polling: PollingDisabled})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	events, cancel, err := manager.Subscribe(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		if event.Kind != "invalidate" {
			t.Fatalf("got %q", event.Kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for deleted-directory invalidation")
	}
}

func TestExplicitInvalidationNotifiesEvenWhenFingerprintIsUnchanged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manager, err := New(Options{Polling: PollingDisabled})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	events, cancel, err := manager.Subscribe(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	manager.Invalidate(dir, "operation")
	select {
	case event := <-events:
		if event.Kind != "operation" {
			t.Fatalf("kind=%q", event.Kind)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for explicit invalidation")
	}
}
