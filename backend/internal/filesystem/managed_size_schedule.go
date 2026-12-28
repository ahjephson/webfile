package filesystem

import (
	"context"
	"slices"
	"strings"
	"time"
)

type ManagedSizeScheduledJob struct {
	Root  string    `json:"root"`
	DueAt time.Time `json:"due_at"`
}

type managedSizeCandidate struct {
	ManagedSizeScheduledJob
	priority    bool
	queueLoaded bool
}

func (root *managedSizeRoot) candidate(path string) managedSizeCandidate {
	return managedSizeCandidate{ManagedSizeScheduledJob: ManagedSizeScheduledJob{Root: path, DueAt: root.due},
		priority: len(root.changes) != 0 || root.queueUrgent, queueLoaded: root.queueLoaded}
}

func compareManagedSizeCandidates(a, b managedSizeCandidate, now time.Time) int {
	// Changes get priority among eligible jobs. Future jobs are listed in due order.
	if a.priority != b.priority && (a.DueAt.Equal(b.DueAt) || !now.Before(a.DueAt) && !now.Before(b.DueAt)) {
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

func (s *Service) ManagedSizeSchedule(ctx context.Context, now time.Time) ([]ManagedSizeScheduledJob, error) {
	m := &s.managedSizes
	m.mu.Lock()
	var candidates []managedSizeCandidate
	if m.enabled.Load() {
		for path, root := range m.roots {
			if root.work == nil {
				candidates = append(candidates, root.candidate(path))
			}
		}
	}
	queue := m.queue
	m.mu.Unlock()

	// Before the scheduler loads a restored root's queue, its in-memory due
	// time is only the startup gate. Consult the persisted schedule for display.
	for i := range candidates {
		candidate := &candidates[i]
		if queue == nil || candidate.queueLoaded {
			continue
		}
		due, err := queue.NextManagedSizeDue(ctx, candidate.Root)
		if err != nil {
			return nil, err
		}
		if due.IsZero() {
			continue
		}
		if now.Before(candidate.DueAt) && due.Before(candidate.DueAt) {
			due = candidate.DueAt
		}
		candidate.DueAt = due
		if !candidate.priority {
			eligible := now
			if due.After(eligible) {
				eligible = due
			}
			folder, err := queue.NextManagedSizeFolder(ctx, candidate.Root, eligible)
			if err != nil {
				return nil, err
			}
			candidate.priority = folder.Changed != ""
		}
	}
	slices.SortFunc(candidates, func(a, b managedSizeCandidate) int {
		return compareManagedSizeCandidates(a, b, now)
	})
	const limit = 5
	jobs := make([]ManagedSizeScheduledJob, min(limit, len(candidates)))
	for i := range jobs {
		jobs[i] = candidates[i].ManagedSizeScheduledJob
	}
	return jobs, nil
}
