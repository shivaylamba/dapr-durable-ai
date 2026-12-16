// The ingest service hosts the document ingestion workflows. It receives
// document events from pub/sub and turns each one into a durable workflow.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dapr/durabletask-go/workflow"
	dapr "github.com/dapr/go-sdk/client"

	"dapr-durable-ai/pkg/blob"
	"dapr-durable-ai/pkg/config"
	"dapr-durable-ai/pkg/daprx"
	"dapr-durable-ai/pkg/httpx"
	"dapr-durable-ai/pkg/logx"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
	"dapr-durable-ai/services/ingest/internal/app"
)

func main() {
	log := logx.Setup(model.AppIngest)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx, log); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
	log.Info("shut down cleanly")
}

func run(ctx context.Context, log *slog.Logger) error {
	mongoURI, err := config.Must("MONGODB_URI")
	if err != nil {
		return err
	}
	st, err := store.Connect(ctx, mongoURI, config.String("MONGODB_DB", "durable_ai"), model.AppIngest)
	if err != nil {
		return err
	}
	defer st.Close(context.Background())
	if err := st.EnsureSchema(ctx); err != nil {
		return err
	}

	bl, err := blob.New(blob.Config{
		Endpoint: config.String("S3_ENDPOINT", ""), Region: config.String("S3_REGION", "us-east-1"),
		Bucket: config.String("S3_BUCKET", "documents"), AccessKey: os.Getenv("S3_ACCESS_KEY"),
		SecretKey: os.Getenv("S3_SECRET_KEY"), PathStyle: config.Bool("S3_PATH_STYLE", true),
	})
	if err != nil {
		return err
	}

	acts := &app.Activities{Store: st, Blob: bl, Log: log, Cfg: app.Config{
		BatchSize:    config.Int("EMBED_BATCH_SIZE", 64),
		RangeSize:    config.Int("EMBED_RANGE_SIZE", 512),
		MaxDocBytes:  int64(config.Int("MAX_DOCUMENT_BYTES", 25<<20)),
		ChunkSize:    config.Int("CHUNK_SIZE", 1200),
		ChunkOverlap: config.Int("CHUNK_OVERLAP", 150),
	}}
	events := &app.Events{Log: log}
	rec := &app.Reconciler{Store: st, Blob: bl, Events: events, Log: log,
		StuckAfter:     config.Duration("RECONCILE_STUCK_AFTER", 15*time.Minute),
		AbandonedAfter: config.Duration("RECONCILE_ABANDONED_AFTER", 24*time.Hour)}
	reg := workflow.NewRegistry()
	if err := errors.Join(app.Register(reg), acts.Register(reg), rec.Register(reg)); err != nil {
		return err
	}

	dc, err := daprx.Connect(ctx, log)
	if err != nil {
		return err
	}
	defer dc.Close()
	wf, err := daprx.StartWorker(ctx, dc, reg)
	if err != nil {
		return err
	}
	events.WF, rec.WF = wf, wf
	log.Info("workflow worker started")

	// A recurring job in the Dapr Scheduler triggers reconciliation. Every
	// replica declares the same job; the Scheduler keeps one and delivers each
	// trigger to one replica.
	schedule := config.String("RECONCILE_SCHEDULE", "@every 10m")
	job := dapr.NewJob(model.JobReconcile, dapr.WithJobSchedule(schedule))
	job.Overwrite = true
	if err := dc.ScheduleJob(ctx, job); err != nil {
		log.Warn("could not schedule the reconcile job; stuck documents will not be repaired automatically", "error", err)
	} else {
		log.Info("reconcile job scheduled", "schedule", schedule)
	}

	mux := http.NewServeMux()
	httpx.Health(mux, st.Ping)
	mux.Handle("POST /events/documents", daprx.TopicHandler(log, events.Handle))
	mux.HandleFunc("POST /job/"+model.JobReconcile, rec.HandleJob)

	return httpx.Serve(ctx, ":"+config.String("PORT", "8080"),
		httpx.RequireSidecar(os.Getenv("APP_API_TOKEN"), mux), log)
}
