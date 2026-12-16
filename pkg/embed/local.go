package embed

import (
	"context"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"unicode"
)

// Local is a deterministic, dependency-free provider. It hashes word unigrams
// and bigrams into a fixed-size vector (the "hashing trick"), so texts that
// share vocabulary land close together under cosine similarity. It is not a
// semantic model. It exists so the whole pipeline, including vector search,
// runs end to end in CI and on a laptop with no API keys.
type Local struct {
	dim   int
	model string
}

// LocalModel is the default model name of the Local provider.
const LocalModel = "local-hash-v1"

// NewLocal returns a Local provider producing dim-sized vectors.
func NewLocal(dim int) *Local { return &Local{dim: dim, model: LocalModel} }

func (l *Local) Name() string  { return "local" }
func (l *Local) Model() string { return l.model }
func (l *Local) Dim() int      { return l.dim }

// Derive returns a Local provider under another model name and dimension, so
// a model migration can be rehearsed without a real provider.
func (l *Local) Derive(model string, dim int) Provider { return &Local{dim: dim, model: model} }

func (l *Local) Embed(_ context.Context, texts []string, _ string) ([][]float32, int, error) {
	out := make([][]float32, len(texts))
	tokens := 0
	for i, t := range texts {
		toks := tokenize(t)
		tokens += len(toks)
		out[i] = l.vector(toks)
	}
	return out, tokens, nil
}

func (l *Local) vector(toks []string) []float32 {
	v := make([]float32, l.dim)
	add := func(s string, w float32) {
		h := fnv.New64a()
		_, _ = h.Write([]byte(s))
		sum := h.Sum64()
		idx := int(sum % uint64(l.dim))
		if sum>>63 == 1 {
			w = -w
		}
		v[idx] += w
	}
	for i, t := range toks {
		add(t, 1)
		if i > 0 {
			add(toks[i-1]+" "+t, 0.5)
		}
	}
	var norm float64
	for _, x := range v {
		norm += float64(x) * float64(x)
	}
	if norm == 0 {
		v[0] = 1 // a zero vector is invalid for cosine similarity
		return v
	}
	n := float32(math.Sqrt(norm))
	for i := range v {
		v[i] /= n
	}
	return v
}

// Rerank scores candidates by the share of distinct query terms they contain.
func (l *Local) Rerank(_ context.Context, query string, docs []string, topN int) ([]Ranked, error) {
	q := map[string]bool{}
	for _, t := range tokenize(query) {
		q[t] = true
	}
	out := make([]Ranked, len(docs))
	for i, d := range docs {
		seen := map[string]bool{}
		for _, t := range tokenize(d) {
			if q[t] {
				seen[t] = true
			}
		}
		score := 0.0
		if len(q) > 0 {
			score = float64(len(seen)) / float64(len(q))
		}
		out[i] = Ranked{Index: i, Score: score}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Score > out[b].Score })
	if topN > 0 && topN < len(out) {
		out = out[:topN]
	}
	return out, nil
}

var stop = map[string]bool{"the": true, "a": true, "an": true, "of": true, "to": true, "and": true, "is": true,
	"in": true, "it": true, "for": true, "on": true, "what": true, "how": true, "does": true, "do": true, "are": true,
	"with": true, "that": true, "this": true, "be": true, "as": true, "by": true, "or": true, "at": true}

func tokenize(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := fields[:0]
	for _, f := range fields {
		if len(f) < 2 || stop[f] {
			continue
		}
		// Crude plural folding keeps "workflow" and "workflows" together.
		if len(f) > 4 && strings.HasSuffix(f, "s") && !strings.HasSuffix(f, "ss") {
			f = f[:len(f)-1]
		}
		out = append(out, f)
	}
	return out
}
