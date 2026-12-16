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
	mu      sync.RWMutex
	subs    map[string]map[chan model.Run]struct{}
	tenants map[string]string // run ID -> tenant of its subscribers
}

// NewHub returns an empty Hub.
func NewHub() *Hub {
	return &Hub{subs: map[string]map[chan model.Run]struct{}{}, tenants: map[string]string{}}
}

// Subscribe registers interest in one run of one tenant. The caller must call cancel.
func (h *Hub) Subscribe(tenantID, runID string) (<-chan model.Run, func()) {
	ch := make(chan model.Run, 4)
	h.mu.Lock()
	if h.subs[runID] == nil {
		h.subs[runID] = map[chan model.Run]struct{}{}
	}
	h.subs[runID][ch] = struct{}{}
	h.tenants[runID] = tenantID
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs[runID], ch)
		if len(h.subs[runID]) == 0 {
			delete(h.subs, runID)
			delete(h.tenants, runID)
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

// Source is where the Hub gets run updates from.
type Source interface {
	WatchRuns(ctx context.Context, ready func(), fn func(model.Run)) error
	GetRun(ctx context.Context, tenantID, runID string) (model.Run, error)
}

// Run pumps the change stream into the Hub until ctx ends, reconnecting with
// backoff.
//
// A change stream delivers nothing for the time it was down. So every time the
// stream opens, the Hub re-reads each run that has a subscriber and publishes
// its current state: connected clients catch up without having to reconnect.
func (h *Hub) Run(ctx context.Context, src Source, log *slog.Logger) {
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := src.WatchRuns(ctx, func() { go h.resync(ctx, src, log) }, h.Publish)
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

func (h *Hub) resync(ctx context.Context, src Source, log *slog.Logger) {
	h.mu.RLock()
	following := make(map[string]string, len(h.tenants))
	for id, tenant := range h.tenants {
		following[id] = tenant
	}
	h.mu.RUnlock()
	for id, tenant := range following {
		run, err := src.GetRun(ctx, tenant, id)
		if err != nil {
			log.Warn("resync run after change stream reconnect", "run", id, "error", err)
			continue
		}
		h.Publish(run)
	}
}
