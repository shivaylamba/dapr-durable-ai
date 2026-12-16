// Package wftest runs Dapr workflows in-process for tests: the real workflow
// code and the real durable task engine, on an in-memory store, with no
// sidecar. Activities are whatever the test registers, usually fakes.
//
// The engine replays a workflow's history from the top every time the
// workflow wakes up, exactly as Dapr does. Workflow code that is not
// deterministic therefore fails here the same way it would in production.
//
// What it does not cover: routing to other apps. An activity addressed to
// another app ID runs in this process.
package wftest

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/dapr/durabletask-go/backend"
	"github.com/dapr/durabletask-go/backend/sqlite"
	"github.com/dapr/durabletask-go/workflow"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type quiet struct{}

func (quiet) Debug(...any)          {}
func (quiet) Debugf(string, ...any) {}
func (quiet) Info(...any)           {}
func (quiet) Infof(string, ...any)  {}
func (quiet) Warn(...any)           {}
func (quiet) Warnf(string, ...any)  {}
func (quiet) Error(...any)          {}
func (quiet) Errorf(string, ...any) {}

// Start runs a workflow engine with the given registry and returns a client
// for it. Everything is torn down when the test ends.
func Start(t *testing.T, reg *workflow.Registry) *workflow.Client {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var logger backend.Logger = quiet{}

	be := sqlite.NewSqliteBackend(sqlite.NewSqliteOptions(""), logger)
	srv := grpc.NewServer()
	exec, register := backend.NewGrpcExecutor(be, logger)
	register(srv)
	hub := backend.NewTaskHubWorker(be,
		backend.NewWorkflowWorker(backend.WorkflowWorkerOptions{Backend: be, Executor: exec, Logger: logger, AppID: "test"}),
		backend.NewActivityTaskWorker(be, exec, logger), logger)
	if err := hub.Start(ctx); err != nil {
		cancel()
		t.Fatalf("start task hub: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	client := workflow.NewClientWithLogger(conn, logger)
	if err := client.StartWorker(ctx, reg); err != nil {
		cancel()
		t.Fatalf("start worker: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = exec.Shutdown(stop)
		_ = hub.Shutdown(stop)
		srv.Stop()
		_ = conn.Close()
	})
	return client
}

// Run schedules a workflow and waits for it to finish.
func Run(t *testing.T, c *workflow.Client, name, instanceID string, input any) *workflow.WorkflowMetadata {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	id, err := c.ScheduleWorkflow(ctx, name, workflow.WithInstanceID(instanceID), workflow.WithInput(input))
	if err != nil {
		t.Fatalf("schedule %s: %v", name, err)
	}
	md, err := c.WaitForWorkflowCompletion(ctx, id, workflow.WithFetchPayloads(true))
	if err != nil {
		t.Fatalf("wait for %s: %v", name, err)
	}
	return md
}
