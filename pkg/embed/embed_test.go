package embed

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func TestLocalIsDeterministicAndLexical(t *testing.T) {
	p := NewLocal(1024)
	ctx := context.Background()
	docs := []string{
		"Dapr workflows persist history in the actor state store.",
		"Bananas are rich in potassium and grow in bunches.",
	}
	a, _, _ := p.Embed(ctx, docs, KindDocument)
	b, _, _ := p.Embed(ctx, docs, KindDocument)
	if cosine(a[0], b[0]) < 0.9999 {
		t.Fatal("same text produced different vectors")
	}
	q, _, _ := p.Embed(ctx, []string{"where does a dapr workflow store its history?"}, KindQuery)
	if near, far := cosine(q[0], a[0]), cosine(q[0], a[1]); near <= far {
		t.Fatalf("related doc should score higher: near=%.3f far=%.3f", near, far)
	}
	if len(a[0]) != 1024 {
		t.Fatalf("dim = %d", len(a[0]))
	}
}

func TestLocalRerank(t *testing.T) {
	p := NewLocal(64)
	got, _ := p.Rerank(context.Background(), "scheduler etcd storage", []string{
		"cats and dogs", "the scheduler keeps jobs in etcd storage", "etcd",
	}, 2)
	if len(got) != 2 || got[0].Index != 1 {
		t.Fatalf("unexpected ranking: %+v", got)
	}
}

func TestVoyageRequestsAndErrors(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("dapr-api-token") != "tok" {
			t.Errorf("missing sidecar token header")
		}
		if calls == 1 {
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		var in struct {
			Input     []string `json:"input"`
			InputType string   `json:"input_type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.InputType != KindDocument {
			t.Errorf("input_type = %q", in.InputType)
		}
		// Reply out of order to prove results are placed by index.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":  []map[string]any{{"index": 1, "embedding": []float32{2}}, {"index": 0, "embedding": []float32{1}}},
			"usage": map[string]int{"total_tokens": 7},
		})
	}))
	defer srv.Close()

	v := NewVoyage(Config{BaseURL: srv.URL, Dim: 1, Headers: map[string]string{"dapr-api-token": "tok"}})
	_, _, err := v.Embed(context.Background(), []string{"a", "b"}, KindDocument)
	se, ok := err.(*StatusError)
	if !ok || !se.Retryable() {
		t.Fatalf("want retryable StatusError, got %v", err)
	}
	vecs, tokens, err := v.Embed(context.Background(), []string{"a", "b"}, KindDocument)
	if err != nil {
		t.Fatal(err)
	}
	if tokens != 7 || vecs[0][0] != 1 || vecs[1][0] != 2 {
		t.Fatalf("bad result: %v tokens=%d", vecs, tokens)
	}
}
