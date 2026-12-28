package filesystem

import (
	"context"
	"slices"
	"strings"
	"time"

	"webfile/internal/foldersizecache"
)

type ManagedSizeScheduledCheck struct {
	Path  string    `json:"path"`
	DueAt time.Time `json:"due_at"`
}

type managedSizeCandidate struct {
	Root     string
	DueAt    time.Time
	priority bool
}

func (root *managedSizeRoot) candidate(path string) managedSizeCandidate {
	return managedSizeCandidate{Root: path, DueAt: root.due, priority: len(root.changes) != 0 || root.queueUrgent}
}

func compareManagedSizeCandidates(a, b managedSizeCandidate) int {
	if a.priority != b.priority {
		if a.priority {
			return -1
		}
		return 1
	}
	if order := a.DueAt.Compare(b.DueAt); order != 0 {
		return order
	}
	return strings.Compare(a.Root, b.Root)
}

func (s *Service) ManagedSizeSchedule(ctx context.Context, now time.Time) ([]ManagedSizeScheduledCheck, error) {
	type trackedRoot struct {
		path    string
		due     time.Time
		current string
		working bool
	}
	m := &s.managedSizes
	m.mu.Lock()
	var roots []trackedRoot
	if m.enabled.Load() {
		for path, root := range m.roots {
			roots = append(roots, trackedRoot{path: path, due: root.due, current: root.current, working: root.work != nil})
		}
	}
	queue := m.queue
	m.mu.Unlock()

	type candidate struct {
		ManagedSizeScheduledCheck
		checkDue time.Time
		priority bool
	}
	var pending []candidate
	for _, root := range roots {
		var checks []foldersizecache.ScheduledCheck
		if queue != nil {
			var err error
			checks, err = queue.ManagedSizeFolderSchedule(ctx, root.path, root.current, managedSizePreviewLimit)
			if err != nil {
				return nil, err
			}
		}
		if len(checks) == 0 && !root.working {
			// A newly tracked root starts with discovery at the root itself.
			checks = []foldersizecache.ScheduledCheck{{Path: root.path, DueAt: root.due}}
		}
		for _, check := range checks {
			due := check.DueAt
			if !root.working && now.Before(root.due) && due.Before(root.due) {
				due = root.due
			}
			pending = append(pending, candidate{ManagedSizeScheduledCheck: ManagedSizeScheduledCheck{Path: check.Path, DueAt: due},
				checkDue: check.DueAt, priority: check.Priority})
		}
	}
	slices.SortFunc(pending, func(a, b candidate) int {
		// Changes outrank periodic checks once both folders are eligible.
		if a.priority != b.priority && (a.DueAt.Equal(b.DueAt) || !now.Before(a.DueAt) && !now.Before(b.DueAt)) {
			if a.priority {
				return -1
			}
			return 1
		}
		if order := a.DueAt.Compare(b.DueAt); order != 0 {
			return order
		}
		if order := a.checkDue.Compare(b.checkDue); order != 0 {
			return order
		}
		return strings.Compare(a.Path, b.Path)
	})
	checks := make([]ManagedSizeScheduledCheck, min(managedSizePreviewLimit, len(pending)))
	for i := range checks {
		checks[i] = pending[i].ManagedSizeScheduledCheck
	}
	return checks, nil
}
