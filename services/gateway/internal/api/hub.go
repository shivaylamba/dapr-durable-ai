package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"dapr-durable-ai/pkg/model"
)

// Hub fans research run updates out to the SSE connections on this replica.
//
// Each replica keeps exactly one MongoDB change stream open, however many
// clients are connected. Every event carries the full current state of a run,
// so a slow client can safely miss intermediate events: the next one it reads
// is complete on its own.
type Hub struct {
	mu   sync.RWMutex
	subs map[string]map[chan model.Run]struct{}
}

// NewHub returns an empty Hub.
func NewHub() *Hub { return &Hub{subs: map[string]map[chan model.Run]struct{}{}} }

// Subscribe registers interest in one run. The caller must call cancel.
func (h *Hub) Subscribe(runID string) (<-chan model.Run, func()) {
	ch := make(chan model.Run, 4)
	h.mu.Lock()
	if h.subs[runID] == nil {
		h.subs[runID] = map[chan model.Run]struct{}{}
	}
	h.subs[runID][ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs[runID], ch)
		if len(h.subs[runID]) == 0 {
			delete(h.subs, runID)
		}
		h.mu.Unlock()
	}
}

// Publish delivers a run update to its subscribers without ever blocking: if a
// subscriber's buffer is full, the oldest queued update is replaced.
func (h *Hub) Publish(r model.Run) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[r.ID] {
		select {
		case ch <- r:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- r:
			default:
			}
		}
	}
}

// Subscribers returns the number of open subscriptions; exported as a metric.
func (h *Hub) Subscribers() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for _, m := range h.subs {
		n += len(m)
	}
	return n
}

// Watcher is the change stream source.
type Watcher interface {
	WatchRuns(ctx context.Context, fn func(model.Run)) error
}

// Run pumps the change stream into the Hub until ctx ends, reconnecting with
// backoff. Clients recover from a gap on their own because the SSE handler
// re-reads the run from the database on every (re)connect.
func (h *Hub) Run(ctx context.Context, w Watcher, log *slog.Logger) {
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := w.WatchRuns(ctx, h.Publish)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		log.Warn("run change stream ended, reconnecting", "error", err, "in", backoff.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}
