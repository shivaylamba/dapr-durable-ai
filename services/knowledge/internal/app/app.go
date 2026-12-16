// Package app implements the knowledge service: the only component that talks
// to the embedding provider. It hosts the EmbedBatch activity that ingestion
// workflows call across apps, and the search endpoint the agent calls.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/dapr/durabletask-go/workflow"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/time/rate"

	"dapr-durable-ai/pkg/embed"
	"dapr-durable-ai/pkg/httpx"
	"dapr-durable-ai/pkg/ids"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
)

var (
	chunksEmbedded = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "durableai_chunks_embedded_total", Help: "Chunks sent to the embedding provider, by purpose.",
	}, []string{"purpose", "model"})
	embeddingTokens = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "durableai_embedding_tokens_total", Help: "Tokens billed by the embedding provider, by purpose.",
	}, []string{"purpose", "model"})
	searches = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "durableai_searches_total", Help: "Knowledge searches by outcome.",
	}, []string{"outcome"})
)

func init() { httpx.Registry.MustRegister(chunksEmbedded, embeddingTokens, searches) }

// Service holds the knowledge service's dependencies.
type Service struct {
	Store    *store.Store
	Provider embed.Provider
	Log      *slog.Logger
	// Limiter smooths this replica's calls to the provider. The fleet-wide cap
	// is the Dapr global concurrency limit on the EmbedBatch activity.
	Limiter *rate.Limiter
}

// Register adds the service's activities to a registry.
func (s *Service) Register(r *workflow.Registry) error {
	return errors.Join(
		r.AddActivityN(model.ActivityEmbedBatch, s.EmbedBatch),
		r.AddActivityN(model.ActivityEnsureIndex, s.EnsureTargetIndex),
		r.AddActivityN(model.ActivityReembedPage, s.ReembedPage),
		r.AddActivityN(model.ActivityIndexReady, s.CheckIndexReady),
	)
}

// active returns the live knowledge collection and a provider for its model.
// The collection pointer, not this process's configuration, decides which
// model is in use: after a backfill flips the pointer, every replica starts
// embedding with the new model on its next call, with no redeploy.
func (s *Service) active(ctx context.Context) (model.ActiveConfig, embed.Provider, error) {
	cfg, err := s.Store.Active(ctx)
	if err != nil {
		return cfg, nil, err
	}
	p, err := embed.For(s.Provider, cfg.Model, cfg.Dim)
	return cfg, p, err
}

// EmbedBatch embeds staged chunks [From, To) of one document version and
// stores the vectors back on the staged rows.
//
// It is idempotent: chunks that already carry a vector from the current model
// are skipped, so a retry after a partial failure, or a duplicate execution
// after a sidecar restart, costs no extra provider calls for work already done.
func (s *Service) EmbedBatch(actx workflow.ActivityContext) (any, error) {
	var in model.EmbedBatchInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	ctx := actx.Context()
	if !ids.ValidTenant(in.TenantID) || in.To <= in.From {
		return nil, fmt.Errorf("invalid embed batch input: tenant=%q range=[%d,%d)", in.TenantID, in.From, in.To)
	}

	_, provider, err := s.active(ctx)
	if err != nil {
		return nil, err
	}
	staged, err := s.Store.StagedRange(ctx, in.TenantID, in.DocID, in.ContentHash, in.From, in.To)
	if err != nil {
		return nil, err
	}
	var (
		pendingIDs []string
		texts      []string
		res        model.EmbedResult
	)
	for _, ch := range staged {
		if len(ch.Embedding) == provider.Dim() && ch.Model == provider.Model() {
			res.Skipped++
			continue
		}
		pendingIDs = append(pendingIDs, ch.ID)
		texts = append(texts, ch.Text)
	}
	if len(texts) == 0 {
		// Nothing staged (a newer upload replaced this version) or all done.
		return res, nil
	}

	if err := s.Limiter.Wait(ctx); err != nil {
		return nil, err
	}
	start := time.Now()
	vectors, tokens, err := provider.Embed(ctx, texts, embed.KindDocument)
	if err != nil {
		return nil, fmt.Errorf("embed %d chunks: %w", len(texts), err)
	}
	if err := s.Store.SetEmbeddings(ctx, pendingIDs, vectors, provider.Model()); err != nil {
		return nil, err
	}
	res.Embedded, res.Tokens = len(texts), tokens
	chunksEmbedded.WithLabelValues("ingest", provider.Model()).Add(float64(len(texts)))
	embeddingTokens.WithLabelValues("ingest", provider.Model()).Add(float64(tokens))
	s.Log.Info("embedded batch", "tenant", in.TenantID, "doc", in.DocID, "from", in.From, "to", in.To,
		"embedded", res.Embedded, "skipped", res.Skipped, "tokens", tokens, "took_ms", time.Since(start).Milliseconds(),
		"model", provider.Model(), "task", actx.GetTaskExecutionID())
	return res, nil
}

// EnsureTargetIndex creates the collection and vector index a backfill will
// fill, and reports which collection is live right now.
func (s *Service) EnsureTargetIndex(actx workflow.ActivityContext) (any, error) {
	var in model.EnsureIndexInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	ctx := actx.Context()
	cur, err := s.Store.Active(ctx)
	if err != nil {
		return nil, err
	}
	if in.Target == "" || in.Target == cur.Collection || in.Dim <= 0 || in.Model == "" {
		return nil, fmt.Errorf("invalid backfill target %q (active is %q)", in.Target, cur.Collection)
	}
	if err := s.Store.EnsureKnowledge(ctx, in.Target, in.Index, in.Model, in.Dim); err != nil {
		return nil, err
	}
	s.Log.Info("backfill target ready", "target", in.Target, "source", cur.Collection, "model", in.Model, "dim", in.Dim)
	return model.EnsureIndexResult{Source: cur.Collection}, nil
}

// ReembedPage copies one page of chunks from the source collection into the
// target, embedded with the target model. Chunks keep their IDs, so running
// the same page twice overwrites rather than duplicates.
func (s *Service) ReembedPage(actx workflow.ActivityContext) (any, error) {
	var in model.ReembedInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	ctx := actx.Context()
	provider, err := embed.For(s.Provider, in.Model, in.Dim)
	if err != nil {
		return nil, err
	}
	chunks, err := s.Store.PageChunks(ctx, in.Source, in.AfterID, in.PageSize, in.Since)
	if err != nil {
		return nil, err
	}
	if len(chunks) == 0 {
		return model.ReembedResult{}, nil
	}
	texts := make([]string, len(chunks))
	for i, ch := range chunks {
		texts[i] = ch.Text
	}
	if err := s.Limiter.Wait(ctx); err != nil {
		return nil, err
	}
	vectors, tokens, err := provider.Embed(ctx, texts, embed.KindDocument)
	if err != nil {
		return nil, fmt.Errorf("re-embed %d chunks: %w", len(texts), err)
	}
	now := time.Now().UTC()
	for i := range chunks {
		chunks[i].Embedding, chunks[i].Model, chunks[i].UpdatedAt = vectors[i], provider.Model(), now
	}
	if err := s.Store.UpsertChunks(ctx, in.Target, chunks); err != nil {
		return nil, err
	}
	chunksEmbedded.WithLabelValues("backfill", provider.Model()).Add(float64(len(chunks)))
	embeddingTokens.WithLabelValues("backfill", provider.Model()).Add(float64(tokens))
	return model.ReembedResult{Count: len(chunks), LastID: chunks[len(chunks)-1].ID, Tokens: tokens}, nil
}

// CheckIndexReady reports whether a vector index can serve queries yet.
func (s *Service) CheckIndexReady(actx workflow.ActivityContext) (any, error) {
	var in model.IndexReadyInput
	if err := actx.GetInput(&in); err != nil {
		return nil, err
	}
	_, queryable, err := s.Store.SearchIndexStatus(actx.Context(), in.Collection, in.Index)
	return queryable, err
}

// Search embeds the query, runs a tenant-filtered vector search, and reranks.
func (s *Service) Search(ctx context.Context, req model.SearchRequest) (model.SearchResponse, error) {
	if req.K <= 0 {
		req.K = 20
	}
	req.K = min(req.K, 100)
	if req.TopN <= 0 {
		req.TopN = 6
	}
	req.TopN = min(req.TopN, req.K)

	active, provider, err := s.active(ctx)
	if err != nil {
		return model.SearchResponse{}, err
	}
	if err := s.Limiter.Wait(ctx); err != nil {
		return model.SearchResponse{}, err
	}
	vecs, _, err := provider.Embed(ctx, []string{req.Query}, embed.KindQuery)
	if err != nil {
		return model.SearchResponse{}, fmt.Errorf("embed query: %w", err)
	}
	hits, err := s.Store.VectorSearch(ctx, active, req.TenantID, vecs[0], req.K, req.DocIDs)
	if err != nil {
		return model.SearchResponse{}, err
	}
	out := model.SearchResponse{Model: active.Model, Hits: hits}
	if len(hits) == 0 {
		out.Hits = []model.SearchHit{}
		return out, nil
	}

	docs := make([]string, len(hits))
	for i, h := range hits {
		docs[i] = h.Text
	}
	ranked, err := provider.Rerank(ctx, req.Query, docs, req.TopN)
	if err != nil {
		// Reranking improves precision but is not essential. Degrade to vector
		// order rather than failing the user's question.
		s.Log.Warn("rerank failed, returning vector order", "error", err)
		out.Hits = hits[:min(req.TopN, len(hits))]
		return out, nil
	}
	reranked := make([]model.SearchHit, 0, len(ranked))
	for _, r := range ranked {
		if r.Index < 0 || r.Index >= len(hits) {
			continue
		}
		h := hits[r.Index]
		h.Score = r.Score
		reranked = append(reranked, h)
	}
	out.Hits, out.Reranked = reranked, true
	return out, nil
}

// Routes returns the service's HTTP handlers. They are reached through Dapr
// service invocation, where access control limits which apps may call them.
func (s *Service) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /search", func(w http.ResponseWriter, r *http.Request) {
		var req model.SearchRequest
		if err := httpx.Decode(w, r, &req, 64<<10); err != nil {
			httpx.Error(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if !ids.ValidTenant(req.TenantID) {
			httpx.Error(w, http.StatusBadRequest, "tenant_id is required")
			return
		}
		if len(req.Query) == 0 || len(req.Query) > 4000 {
			httpx.Error(w, http.StatusBadRequest, "query must be between 1 and 4000 characters")
			return
		}
		res, err := s.Search(r.Context(), req)
		if err != nil {
			searches.WithLabelValues("error").Inc()
			s.Log.Error("search failed", "tenant", req.TenantID, "error", err)
			httpx.Error(w, http.StatusBadGateway, "search is temporarily unavailable")
			return
		}
		outcome := "hit"
		if len(res.Hits) == 0 {
			outcome = "empty"
		}
		searches.WithLabelValues(outcome).Inc()
		httpx.JSON(w, http.StatusOK, res)
	})
}
