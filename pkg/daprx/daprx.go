// Package daprx holds the small amount of glue every service needs to talk to
// its Dapr sidecar: connecting, running a workflow worker, answering pub/sub
// deliveries, and calling other apps.
package daprx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	dapr "github.com/dapr/go-sdk/client"
	"github.com/dapr/durabletask-go/workflow"
)

// Connect dials the sidecar, retrying until ctx ends. The app container and
// the sidecar start together, so the first attempts are expected to fail.
func Connect(ctx context.Context, log *slog.Logger) (dapr.Client, error) {
	var lastErr error
	for attempt := 1; ; attempt++ {
		c, err := dapr.NewClient()
		if err == nil {
			return c, nil
		}
		lastErr = err
		if attempt%5 == 0 {
			log.Warn("waiting for dapr sidecar", "attempt", attempt, "error", err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("dapr sidecar not reachable: %w", lastErr)
		case <-time.After(time.Second):
		}
	}
}

// StartWorker connects a workflow registry to the sidecar. It returns the
// workflow client, which is also used to schedule and manage instances. The
// worker stops when ctx is cancelled.
func StartWorker(ctx context.Context, c dapr.Client, r *workflow.Registry) (*workflow.Client, error) {
	wf := workflow.NewClient(c.GrpcClientConn())
	if err := wf.StartWorker(ctx, r); err != nil {
		return nil, fmt.Errorf("start workflow worker: %w", err)
	}
	return wf, nil
}

// HTTPBase is the sidecar's HTTP API base URL.
func HTTPBase() string {
	if v := os.Getenv("DAPR_HTTP_ENDPOINT"); v != "" {
		return v
	}
	port := os.Getenv("DAPR_HTTP_PORT")
	if port == "" {
		port = "3500"
	}
	return "http://127.0.0.1:" + port
}

// APIHeaders returns the headers required to call the sidecar API.
func APIHeaders() map[string]string {
	h := map[string]string{}
	if t := os.Getenv("DAPR_API_TOKEN"); t != "" {
		h["dapr-api-token"] = t
	}
	return h
}

// Secret reads one key of one secret from a Dapr secret store.
func Secret(ctx context.Context, c dapr.Client, store, name, key string) (string, error) {
	m, err := c.GetSecret(ctx, store, name, nil)
	if err != nil {
		return "", fmt.Errorf("secret %s/%s: %w", store, name, err)
	}
	v, ok := m[key]
	if !ok {
		return "", fmt.Errorf("secret %s/%s has no key %q", store, name, key)
	}
	return v, nil
}

// InvokeJSON calls a method on another app through service invocation.
func InvokeJSON(ctx context.Context, c dapr.Client, appID, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	raw, err := c.InvokeMethodWithContent(ctx, appID, method, http.MethodPost,
		&dapr.DataContent{Data: body, ContentType: "application/json"})
	if err != nil {
		return fmt.Errorf("invoke %s/%s: %w", appID, method, err)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Pub/sub delivery outcomes understood by the sidecar.
const (
	StatusSuccess = "SUCCESS" // processed, acknowledge
	StatusRetry   = "RETRY"   // transient failure, redeliver
	StatusDrop    = "DROP"    // poison message, send to the dead letter topic
)

// CloudEvent is the envelope Dapr wraps published messages in.
type CloudEvent struct {
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Topic       string          `json:"topic"`
	PubsubName  string          `json:"pubsubname"`
	TraceParent string          `json:"traceparent"`
	Data        json.RawMessage `json:"data"`
}

// TopicHandler adapts a typed handler to the pub/sub HTTP contract. The handler
// returns one of the Status constants; an error is logged with the outcome.
func TopicHandler[T any](log *slog.Logger, fn func(ctx context.Context, ev T, meta CloudEvent) (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		status := StatusDrop
		var ce CloudEvent
		if err == nil {
			err = json.Unmarshal(raw, &ce)
		}
		if err == nil {
			var ev T
			if err = json.Unmarshal(bytes.TrimSpace(ce.Data), &ev); err == nil {
				status, err = fn(r.Context(), ev, ce)
			}
		}
		if err != nil {
			log.Error("pubsub delivery", "topic", ce.Topic, "event_id", ce.ID, "outcome", status, "error", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
	}
}
