package thumbnailcache

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

const MaxScanBatch = 16

// ScanBudget spaces grants across all workers. Idle time does not accrue credit.
type ScanBudget struct {
	gate     chan struct{}
	next     time.Time
	perEntry time.Duration
}

func NewScanBudget(entriesPerSecond int) *ScanBudget {
	return &ScanBudget{gate: make(chan struct{}, 1), perEntry: time.Second / time.Duration(max(1, entriesPerSecond))}
}

func (b *ScanBudget) Wait(ctx context.Context, entries int) error {
	if entries < 1 || entries > MaxScanBatch {
		return fmt.Errorf("scan grant must contain between 1 and %d entries", MaxScanBatch)
	}
	select {
	case b.gate <- struct{}{}:
		defer func() { <-b.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if delay := time.Until(b.next); delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b.next = time.Now().Add(time.Duration(entries) * b.perEntry)
	return nil
}

func (b *ScanBudget) Handler(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /cache/scan-permit", func(w http.ResponseWriter, r *http.Request) {
		entries, err := strconv.Atoi(r.URL.Query().Get("entries"))
		if err != nil || entries < 1 || entries > MaxScanBatch {
			http.Error(w, "invalid scan grant size", http.StatusBadRequest)
			return
		}
		if b.Wait(r.Context(), entries) == nil {
			w.WriteHeader(http.StatusNoContent)
		}
	})
	mux.Handle("/", next)
	return mux
}

func (c *Client) WaitForScanPermit(ctx context.Context, entries int) error {
	request, err := c.request(ctx, http.MethodPost, "scan-permit?entries="+strconv.Itoa(entries), nil)
	if err != nil {
		return err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("thumbnail scan grant: %s", response.Status)
	}
	return nil
}
