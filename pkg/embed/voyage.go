package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Voyage calls the Voyage AI embeddings and rerank APIs.
//
// In the cluster BaseURL is not api.voyageai.com but the Dapr sidecar's invoke
// URL for the "voyage" HTTPEndpoint resource. The sidecar adds the API key from
// the secret store and applies the Resiliency policy (timeout and circuit
// breaker), so this process never holds the key and a Voyage outage trips one
// breaker instead of piling up blocked activities.
type Voyage struct {
	cfg  Config
	http *http.Client
}

// NewVoyage returns a Voyage provider.
func NewVoyage(c Config) *Voyage {
	if c.Model == "" {
		c.Model = "voyage-3.5"
	}
	if c.RerankModel == "" {
		c.RerankModel = "rerank-2.5"
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	return &Voyage{cfg: c, http: &http.Client{Timeout: 90 * time.Second}}
}

func (v *Voyage) Name() string  { return "voyage" }
func (v *Voyage) Model() string { return v.cfg.Model }
func (v *Voyage) Dim() int      { return v.cfg.Dim }

// Derive returns a Voyage provider for another model and dimension.
func (v *Voyage) Derive(model string, dim int) Provider {
	c := v.cfg
	c.Model, c.Dim = model, dim
	return &Voyage{cfg: c, http: v.http}
}

// StatusError is a non-2xx provider response.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string { return fmt.Sprintf("voyage: HTTP %d: %s", e.Code, e.Body) }

// Retryable reports whether the request may succeed if repeated.
func (e *StatusError) Retryable() bool { return e.Code == 429 || e.Code >= 500 }

func (v *Voyage) Embed(ctx context.Context, texts []string, kind string) ([][]float32, int, error) {
	req := map[string]any{"input": texts, "model": v.cfg.Model, "input_type": kind, "output_dimension": v.cfg.Dim}
	var resp struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		} `json:"data"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := v.post(ctx, "/v1/embeddings", req, &resp); err != nil {
		return nil, 0, err
	}
	if len(resp.Data) != len(texts) {
		return nil, 0, fmt.Errorf("voyage: asked for %d embeddings, got %d", len(texts), len(resp.Data))
	}
	out := make([][]float32, len(texts))
	for _, d := range resp.Data {
		if d.Index < 0 || d.Index >= len(out) {
			return nil, 0, fmt.Errorf("voyage: embedding index %d out of range", d.Index)
		}
		out[d.Index] = d.Embedding
	}
	return out, resp.Usage.TotalTokens, nil
}

func (v *Voyage) Rerank(ctx context.Context, query string, docs []string, topN int) ([]Ranked, error) {
	req := map[string]any{"query": query, "documents": docs, "model": v.cfg.RerankModel}
	if topN > 0 {
		req["top_k"] = topN
	}
	var resp struct {
		Data []struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		} `json:"data"`
	}
	if err := v.post(ctx, "/v1/rerank", req, &resp); err != nil {
		return nil, err
	}
	out := make([]Ranked, len(resp.Data))
	for i, d := range resp.Data {
		out[i] = Ranked{Index: d.Index, Score: d.Score}
	}
	return out, nil
}

func (v *Voyage) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.cfg.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, val := range v.cfg.Headers {
		req.Header.Set(k, val)
	}
	res, err := v.http.Do(req)
	if err != nil {
		return fmt.Errorf("voyage: %w", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if res.StatusCode/100 != 2 {
		msg := string(raw)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &StatusError{Code: res.StatusCode, Body: msg}
	}
	return json.Unmarshal(raw, out)
}
