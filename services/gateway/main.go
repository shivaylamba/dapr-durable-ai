// The gateway is the platform's public API. It authenticates callers, issues
// upload URLs, publishes document events, and starts and controls research
// workflows hosted by the agent app.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dapr/durabletask-go/workflow"
	dapr "github.com/dapr/go-sdk/client"
	"github.com/prometheus/client_golang/prometheus"

	"dapr-durable-ai/pkg/auth"
	"dapr-durable-ai/pkg/blob"
	"dapr-durable-ai/pkg/config"
	"dapr-durable-ai/pkg/daprx"
	"dapr-durable-ai/pkg/httpx"
	"dapr-durable-ai/pkg/logx"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
	"dapr-durable-ai/services/gateway/internal/api"
)

func main() {
	log := logx.Setup(model.AppGateway)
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
	st, err := store.Connect(ctx, mongoURI, config.String("MONGODB_DB", "durable_ai"), model.AppGateway)
	if err != nil {
		return err
	}
	defer st.Close(context.Background())
	if err := st.EnsureSchema(ctx); err != nil {
		return err
	}

	bl, err := blob.New(blob.Config{
		Endpoint: config.String("S3_ENDPOINT", ""), PublicEndpoint: config.String("S3_PUBLIC_ENDPOINT", ""),
		Region: config.String("S3_REGION", "us-east-1"), Bucket: config.String("S3_BUCKET", "documents"),
		AccessKey: os.Getenv("S3_ACCESS_KEY"), SecretKey: os.Getenv("S3_SECRET_KEY"),
		PathStyle: config.Bool("S3_PATH_STYLE", true),
	})
	if err != nil {
		return err
	}

	verifier, err := newVerifier(ctx, log)
	if err != nil {
		return err
	}

	dc, err := daprx.Connect(ctx, log)
	if err != nil {
		return err
	}
	defer dc.Close()

	hub := api.NewHub()
	go hub.Run(ctx, st, log)
	httpx.Registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "durableai_sse_subscribers", Help: "Open research event streams on this replica.",
	}, func() float64 { return float64(hub.Subscribers()) }))

	a := &api.API{
		Store: st, Blobs: bl, Hub: hub, Log: log,
		Publisher: publisher{dc},
		Workflows: workflows{workflow.NewClient(dc.GrpcClientConn())},
		Cfg: api.Config{
			MaxDocumentBytes: int64(config.Int("MAX_DOCUMENT_BYTES", 25<<20)),
			UploadURLTTL:     config.Duration("UPLOAD_URL_TTL", 15*time.Minute),
			ApprovalTimeout:  config.Duration("APPROVAL_TIMEOUT", 30*time.Minute),
			AllowedOrigins:   strings.Split(config.String("CORS_ALLOWED_ORIGINS", ""), ","),
		},
	}
	mux := http.NewServeMux()
	httpx.Health(mux, st.Ping)
	mux.Handle("/v1/", a.Handler(verifier))
	return httpx.Serve(ctx, ":"+config.String("PORT", "8080"), mux, log)
}

func newVerifier(ctx context.Context, log *slog.Logger) (auth.Verifier, error) {
	switch mode := config.String("AUTH_MODE", "oidc"); mode {
	case "oidc":
		issuer := config.String("OIDC_ISSUER", "")
		return auth.NewOIDC(ctx, auth.OIDCConfig{
			Issuer:      issuer,
			JWKSURL:     config.String("OIDC_JWKS_URL", strings.TrimRight(issuer, "/")+"/protocol/openid-connect/certs"),
			Audience:    config.String("OIDC_AUDIENCE", "durable-ai-api"),
			TenantClaim: config.String("OIDC_TENANT_CLAIM", "tenant"),
		})
	case "dev":
		log.Warn("AUTH_MODE=dev: tokens are NOT verified. Never use this outside local development.")
		return auth.NewDev(), nil
	default:
		return nil, fmt.Errorf("unknown AUTH_MODE %q", mode)
	}
}

// publisher publishes through the Dapr pub/sub building block, so the broker
// (Kafka here) is a deployment choice, not a code dependency.
type publisher struct{ c dapr.Client }

func (p publisher) Publish(ctx context.Context, topic, key string, event any) error {
	// The partition key keeps all events for one document on one partition,
	// so an upload and a later delete of the same document cannot be reordered.
	return p.c.PublishEvent(ctx, model.PubSubName, topic, event,
		dapr.PublishEventWithMetadata(map[string]string{"partitionKey": key}))
}

// workflows manages instances that live in another app. Dapr routes these
// calls to the agent app's sidecar, where a WorkflowAccessPolicy decides
// whether this app is allowed to make them.
type workflows struct{ c *workflow.Client }

func (w workflows) StartResearch(ctx context.Context, in model.ResearchInput) error {
	_, err := w.c.ScheduleWorkflow(ctx, model.WorkflowResearch,
		workflow.WithInstanceID(in.RunID), workflow.WithInput(in), workflow.WithAppID(model.AppAgent))
	return err
}

func (w workflows) Approve(ctx context.Context, runID string, ev model.ApprovalEvent) error {
	return w.c.RaiseEvent(ctx, runID, model.EventApproval,
		workflow.WithEventPayload(ev), workflow.WithRaiseEventAppID(model.AppAgent))
}

func (w workflows) Cancel(ctx context.Context, runID string) error {
	err := w.c.TerminateWorkflow(ctx, runID,
		workflow.WithRecursiveTerminate(true), workflow.WithTerminateAppID(model.AppAgent))
	if err != nil && strings.Contains(err.Error(), "no such instance") {
		return nil
	}
	return errors.Join(err)
}
