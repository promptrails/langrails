package langrails

import (
	"container/list"
	"context"
	"math"
	"strings"
	"sync"
	"time"
)

// Embedder turns text into a vector. LangRails does not embed anything itself —
// the caller supplies an embedder (MemoryRails, a provider embeddings endpoint,
// a local model). It is what [WithSemanticCache] uses to compare prompts.
type Embedder func(ctx context.Context, text string) ([]float32, error)

// SemanticCacheProvider wraps a Provider and answers a request from an earlier
// one whose prompt is semantically similar — close in the embedding space —
// rather than byte-identical the way [CacheProvider] requires. It is for the
// case where "what's the weather in Paris?" and "tell me Paris's weather"
// should hit the same cached answer.
//
// It never embeds on its own; the [Embedder] does. Embedding failures are
// treated as a miss, never a request failure, so a flaky embedder cannot take
// completions down. Stream is passed through uncached.
type SemanticCacheProvider struct {
	inner     Provider
	embed     Embedder
	threshold float64
	text      func(*CompletionRequest) string
	store     *semanticStore
}

type semanticCacheConfig struct {
	threshold  float64
	maxEntries int
	ttl        time.Duration
	text       func(*CompletionRequest) string
}

// SemanticCacheOption configures [WithSemanticCache].
type SemanticCacheOption func(*semanticCacheConfig)

// WithSemanticThreshold sets the minimum cosine similarity (0–1) for a cached
// entry to count as a hit. Higher is stricter. The default is 0.95.
func WithSemanticThreshold(t float64) SemanticCacheOption {
	return func(c *semanticCacheConfig) { c.threshold = t }
}

// WithSemanticMaxEntries bounds how many entries the cache keeps, evicting the
// least recently used past the limit. 0 (the default) is unbounded.
func WithSemanticMaxEntries(n int) SemanticCacheOption {
	return func(c *semanticCacheConfig) { c.maxEntries = n }
}

// WithSemanticTTL expires an entry this long after it was stored. 0 (the
// default) never expires.
func WithSemanticTTL(d time.Duration) SemanticCacheOption {
	return func(c *semanticCacheConfig) { c.ttl = d }
}

// WithSemanticText overrides what of a request is embedded and compared. The
// default is the system prompt and every message's text content joined. Use it
// to key on, say, only the last user message.
func WithSemanticText(fn func(*CompletionRequest) string) SemanticCacheOption {
	return func(c *semanticCacheConfig) {
		if fn != nil {
			c.text = fn
		}
	}
}

// WithSemanticCache wraps a provider with an embedding-similarity response
// cache.
//
// Example:
//
//	// embed is any func(ctx, text) ([]float32, error) — e.g. from MemoryRails.
//	provider := langrails.WithSemanticCache(openai.New("sk-..."), embed,
//	    langrails.WithSemanticThreshold(0.92),
//	    langrails.WithSemanticMaxEntries(1000),
//	    langrails.WithSemanticTTL(time.Hour),
//	)
//
// Only successful responses are stored, and a hit is returned as a copy. As
// with [WithCache], sampling makes this a poor fit for chat and a good fit for
// evals, idempotent pipelines and FAQ-style traffic.
func WithSemanticCache(provider Provider, embed Embedder, opts ...SemanticCacheOption) *SemanticCacheProvider {
	cfg := semanticCacheConfig{threshold: 0.95, text: defaultSemanticText}
	for _, opt := range opts {
		opt(&cfg)
	}
	return &SemanticCacheProvider{
		inner:     provider,
		embed:     embed,
		threshold: cfg.threshold,
		text:      cfg.text,
		store:     newSemanticStore(cfg.maxEntries, cfg.ttl),
	}
}

// Complete returns a cached response for a semantically similar earlier
// request, or calls the provider and caches its response.
//
// A semantic hit requires more than a close prompt: the rest of the request —
// model, output schema, tools, sampling, and any non-text content such as
// images — must match exactly, so a plain-text answer is never returned for a
// JSON-mode request and two different images never share one answer. Only the
// natural-language prompt is matched by similarity.
func (c *SemanticCacheProvider) Complete(ctx context.Context, req *CompletionRequest) (*CompletionResponse, error) {
	text := c.text(req)
	key, keyErr := configKey(req)

	var vec []float32
	if text != "" && keyErr == nil && c.embed != nil {
		if v, err := c.embed(ctx, text); err == nil {
			vec = v
			if resp, ok := c.store.nearest(key, v, c.threshold); ok {
				return cloneResponse(resp), nil
			}
		}
	}

	resp, err := c.inner.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	if len(vec) > 0 {
		c.store.add(key, vec, cloneResponse(resp))
	}
	return resp, nil
}

// configKey fingerprints everything in a request that must match exactly for a
// cached response to be valid — model, output schema, tools, sampling, and any
// non-text content — leaving only the natural-language text to the embedding.
// It blanks the system prompt and each message's text (that is what is
// embedded) and drops text content parts, keeping non-text parts (images,
// documents) so that different media never collide, then keys on the rest with
// the exact-cache's [CacheKey].
func configKey(req *CompletionRequest) (string, error) {
	clone := *req
	clone.SystemPrompt = ""
	clone.Messages = make([]Message, len(req.Messages))
	for i, m := range req.Messages {
		m.Content = ""
		if len(m.ContentParts) > 0 {
			kept := make([]ContentPart, 0, len(m.ContentParts))
			for _, p := range m.ContentParts {
				if p.Type == ContentText {
					continue
				}
				kept = append(kept, p)
			}
			m.ContentParts = kept
		}
		clone.Messages[i] = m
	}
	return CacheKey(&clone)
}

// Stream is not cached; it calls the wrapped provider directly.
func (c *SemanticCacheProvider) Stream(ctx context.Context, req *CompletionRequest) (<-chan StreamEvent, error) {
	return c.inner.Stream(ctx, req)
}

// defaultSemanticText embeds the system prompt and every message's text,
// reading both Content and the text of any ContentParts (the multimodal form),
// which providers give precedence over Content — so a message that carries its
// text only in ContentParts is not invisible to the match.
func defaultSemanticText(req *CompletionRequest) string {
	var b strings.Builder
	if req.SystemPrompt != "" {
		b.WriteString(req.SystemPrompt)
		b.WriteByte('\n')
	}
	for _, m := range req.Messages {
		if m.Content != "" {
			b.WriteString(m.Content)
			b.WriteByte('\n')
		}
		for _, p := range m.ContentParts {
			if p.Type == ContentText && p.Text != "" {
				b.WriteString(p.Text)
				b.WriteByte('\n')
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// semanticStore is an in-process, LRU-bounded set of (vector, response) pairs
// scanned linearly for the nearest neighbour above a threshold.
type semanticStore struct {
	mu         sync.Mutex
	maxEntries int
	ttl        time.Duration
	ll         *list.List
	now        func() time.Time
}

type semanticEntry struct {
	key     string
	vec     []float32
	resp    *CompletionResponse
	expires time.Time
}

func newSemanticStore(maxEntries int, ttl time.Duration) *semanticStore {
	return &semanticStore{maxEntries: maxEntries, ttl: ttl, ll: list.New(), now: time.Now}
}

// nearest returns the nearest stored response above threshold whose config key
// matches key — entries with a different model, output schema, tools or
// non-text content are never considered.
func (s *semanticStore) nearest(key string, query []float32, threshold float64) (*CompletionResponse, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var best *list.Element
	bestSim := threshold
	for el := s.ll.Front(); el != nil; {
		next := el.Next()
		e := el.Value.(*semanticEntry)
		if !e.expires.IsZero() && s.now().After(e.expires) {
			s.ll.Remove(el)
			el = next
			continue
		}
		if e.key == key {
			if sim := cosine(query, e.vec); sim >= bestSim {
				bestSim = sim
				best = el
			}
		}
		el = next
	}
	if best == nil {
		return nil, false
	}
	s.ll.MoveToFront(best)
	return best.Value.(*semanticEntry).resp, true
}

func (s *semanticStore) add(key string, vec []float32, resp *CompletionResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var expires time.Time
	if s.ttl > 0 {
		expires = s.now().Add(s.ttl)
	}
	s.ll.PushFront(&semanticEntry{key: key, vec: vec, resp: resp, expires: expires})
	if s.maxEntries > 0 {
		for s.ll.Len() > s.maxEntries {
			s.ll.Remove(s.ll.Back())
		}
	}
}

// cosine is the cosine similarity of two vectors, in [-1, 1]. Mismatched
// lengths or a zero vector yield 0 (never a hit).
func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
