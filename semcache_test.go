package langrails

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// parisEmbedder is a fake embedder: prompts mentioning paris map to one
// direction, everything else to an orthogonal one, so "paris" prompts are
// similar to each other (cosine 1) and dissimilar to the rest (cosine 0).
func parisEmbedder(_ context.Context, text string) ([]float32, error) {
	if strings.Contains(strings.ToLower(text), "paris") {
		return []float32{1, 0}, nil
	}
	return []float32{0, 1}, nil
}

func userReq(content string) *CompletionRequest {
	return &CompletionRequest{Model: "m", Messages: []Message{{Role: RoleUser, Content: content}}}
}

func TestSemanticCacheHitsOnSimilarPrompt(t *testing.T) {
	var calls int
	p := WithSemanticCache(countingProvider(&calls), parisEmbedder, WithSemanticThreshold(0.9))
	ctx := context.Background()

	first, _ := p.Complete(ctx, userReq("what's the weather in Paris?"))
	second, _ := p.Complete(ctx, userReq("tell me the Paris weather"))

	if calls != 1 {
		t.Fatalf("a semantically similar prompt should hit the cache, calls = %d", calls)
	}
	if first.Content != second.Content {
		t.Fatalf("hit returned a different response: %q vs %q", first.Content, second.Content)
	}
}

func TestSemanticCacheMissesOnDissimilarPrompt(t *testing.T) {
	var calls int
	p := WithSemanticCache(countingProvider(&calls), parisEmbedder, WithSemanticThreshold(0.9))
	ctx := context.Background()

	_, _ = p.Complete(ctx, userReq("weather in Paris"))
	_, _ = p.Complete(ctx, userReq("weather in London"))

	if calls != 2 {
		t.Fatalf("an unrelated prompt should miss, calls = %d", calls)
	}
}

func TestSemanticCacheTreatsEmbedderFailureAsMiss(t *testing.T) {
	var calls int
	failEmbed := func(context.Context, string) ([]float32, error) { return nil, errors.New("down") }
	p := WithSemanticCache(countingProvider(&calls), failEmbed)
	ctx := context.Background()

	if _, err := p.Complete(ctx, userReq("hi")); err != nil {
		t.Fatalf("embedder failure must not fail the request: %v", err)
	}
	if _, _ = p.Complete(ctx, userReq("hi")); calls != 2 {
		t.Fatalf("without embeddings every call misses, calls = %d", calls)
	}
}

func TestSemanticCacheDoesNotCacheErrorsAndPassesStream(t *testing.T) {
	var calls int
	p := WithSemanticCache(countingProvider(&calls), parisEmbedder)
	ctx := context.Background()

	_, _ = p.Complete(ctx, &CompletionRequest{Model: "fail", Messages: []Message{{Role: RoleUser, Content: "paris"}}})
	_, _ = p.Complete(ctx, &CompletionRequest{Model: "fail", Messages: []Message{{Role: RoleUser, Content: "paris"}}})
	if calls != 2 {
		t.Fatalf("errors must not be cached, calls = %d", calls)
	}

	if _, err := p.Stream(ctx, userReq("paris")); err != nil {
		t.Fatalf("stream passthrough: %v", err)
	}
	if calls != 3 {
		t.Fatalf("stream should pass through to the provider, calls = %d", calls)
	}
}

func TestSemanticCacheDoesNotCrossConfigs(t *testing.T) {
	var calls int
	p := WithSemanticCache(countingProvider(&calls), parisEmbedder, WithSemanticThreshold(0.9))
	ctx := context.Background()

	// Same prompt text, but the second request asks for a different model and
	// JSON output — it must not be answered from the first's cache entry.
	_, _ = p.Complete(ctx, &CompletionRequest{Model: "a", Messages: []Message{{Role: RoleUser, Content: "paris"}}})
	_, _ = p.Complete(ctx, &CompletionRequest{Model: "b", Messages: []Message{{Role: RoleUser, Content: "paris"}}})
	if calls != 2 {
		t.Fatalf("a different model must not hit the cache, calls = %d", calls)
	}

	_, _ = p.Complete(ctx, &CompletionRequest{Model: "a", OutputSchema: []byte(`{"type":"object"}`), Messages: []Message{{Role: RoleUser, Content: "paris"}}})
	if calls != 3 {
		t.Fatalf("a different output schema must not hit the cache, calls = %d", calls)
	}
}

func TestSemanticCacheReadsContentPartsText(t *testing.T) {
	var calls int
	p := WithSemanticCache(countingProvider(&calls), parisEmbedder, WithSemanticThreshold(0.9))
	ctx := context.Background()

	// Both messages carry their text in ContentParts (empty Content) under the
	// same system prompt. "paris" and "london" differ, so they must not share
	// an answer — they would if only Content were embedded.
	partsReq := func(text string) *CompletionRequest {
		return &CompletionRequest{
			Model:        "m",
			SystemPrompt: "help",
			Messages:     []Message{{Role: RoleUser, ContentParts: []ContentPart{TextPart(text)}}},
		}
	}
	_, _ = p.Complete(ctx, partsReq("paris"))
	_, _ = p.Complete(ctx, partsReq("london"))
	if calls != 2 {
		t.Fatalf("different ContentParts text must miss, calls = %d", calls)
	}
}

func TestCosine(t *testing.T) {
	if got := cosine([]float32{1, 0}, []float32{1, 0}); got < 0.999 {
		t.Fatalf("identical vectors should be ~1, got %v", got)
	}
	if got := cosine([]float32{1, 0}, []float32{0, 1}); got != 0 {
		t.Fatalf("orthogonal vectors should be 0, got %v", got)
	}
	if got := cosine([]float32{1, 0}, []float32{1}); got != 0 {
		t.Fatalf("mismatched lengths should be 0, got %v", got)
	}
}
