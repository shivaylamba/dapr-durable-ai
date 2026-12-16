// The knowledge service owns embeddings and retrieval. It is the only service
// that reaches the embedding provider.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/dapr/durabletask-go/workflow"
	"golang.org/x/time/rate"

	"dapr-durable-ai/pkg/config"
	"dapr-durable-ai/pkg/daprx"
	"dapr-durable-ai/pkg/embed"
	"dapr-durable-ai/pkg/httpx"
	"dapr-durable-ai/pkg/logx"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
	"dapr-durable-ai/services/knowledge/internal/app"
)

func main() {
	log := logx.Setup(model.AppKnowledge)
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
	st, err := store.Connect(ctx, mongoURI, config.String("MONGODB_DB", "durable_ai"), model.AppKnowledge)
	if err != nil {
		return err
	}
	defer st.Close(context.Background())

	provider, err := embed.New(embed.Config{
		Provider:    config.String("EMBED_PROVIDER", "local"),
		Model:       config.String("EMBED_MODEL", ""),
		RerankModel: config.String("RERANK_MODEL", ""),
		Dim:         config.Int("EMBED_DIM", 1024),
		// The provider is reached through the sidecar's HTTPEndpoint, which adds
		// the API key and applies the resiliency policy.
		BaseURL: daprx.HTTPBase() + "/v1.0/invoke/" + config.String("EMBED_ENDPOINT_NAME", "voyage") + "/method",
		Headers: daprx.APIHeaders(),
	})
	if err != nil {
		return err
	}
	if err := st.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := st.EnsureKnowledge(ctx, config.String("KNOWLEDGE_COLLECTION", store.DefaultKnowledge),
		config.String("KNOWLEDGE_INDEX", store.DefaultIndex), provider.Model(), provider.Dim()); err != nil {
		return err
	}
	log.Info("embedding provider ready", "provider", provider.Name(), "model", provider.Model(), "dim", provider.Dim())

	svc := &app.Service{Store: st, Provider: provider, Log: log,
		Limiter: rate.NewLimiter(rate.Limit(config.Int("EMBED_RPS", 20)), config.Int("EMBED_BURST", 20))}
	reg := workflow.NewRegistry()
	if err := svc.Register(reg); err != nil {
		return err
	}

	dc, err := daprx.Connect(ctx, log)
	if err != nil {
		return err
	}
	defer dc.Close()
	if _, err := daprx.StartWorker(ctx, dc, reg); err != nil {
		return err
	}
	log.Info("workflow worker started")

	mux := http.NewServeMux()
	httpx.Health(mux, st.Ping)
	svc.Routes(mux)
	return httpx.Serve(ctx, ":"+config.String("PORT", "8080"),
		httpx.RequireSidecar(os.Getenv("APP_API_TOKEN"), mux), log)
}
