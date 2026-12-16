// Package embed defines the embedding and reranking provider contract and its
// implementations: Voyage AI for real deployments and a deterministic local
// provider for development, CI and tests.
package embed

import (
	"context"
	"fmt"
)

// Input kinds. Retrieval models embed queries and documents differently.
const (
	KindDocument = "document"
	KindQuery    = "query"
)

// Ranked is one reranked document.
type Ranked struct {
	Index int
	Score float64
}

// Provider embeds text and reranks candidates.
type Provider interface {
	Name() string
	Model() string
	Dim() int
	Embed(ctx context.Context, texts []string, kind string) (vectors [][]float32, tokens int, err error)
	Rerank(ctx context.Context, query string, docs []string, topN int) ([]Ranked, error)
}

// Config selects and configures a provider.
type Config struct {
	Provider    string // "voyage" | "local"
	Model       string
	RerankModel string
	Dim         int
	BaseURL     string            // for voyage: the Dapr HTTPEndpoint invoke URL
	Headers     map[string]string // extra request headers (for example dapr-api-token)
}

// New builds the configured provider.
func New(c Config) (Provider, error) {
	if c.Dim <= 0 {
		c.Dim = 1024
	}
	switch c.Provider {
	case "local", "":
		return NewLocal(c.Dim), nil
	case "voyage":
		if c.BaseURL == "" {
			return nil, fmt.Errorf("voyage provider needs a base URL")
		}
		return NewVoyage(c), nil
	default:
		return nil, fmt.Errorf("unknown embedding provider %q", c.Provider)
	}
}
