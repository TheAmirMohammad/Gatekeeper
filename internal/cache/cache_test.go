package cache

import (
	"context"
	"testing"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/openai"
)

func TestCacheOptInRules(t *testing.T) {
	policy := auth.Policy{CacheAllowed: true}
	req := &openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello world"},
		},
	}

	// 1. Without header -> should not cache
	_, ok := ComputeKey("t1", policy, "", "mock", req)
	if ok {
		t.Fatalf("expected shouldCache=false without header")
	}

	// 2. With header, temperature 0 -> should cache
	zeroTemp := 0.0
	req.Temperature = &zeroTemp
	k1, ok := ComputeKey("t1", policy, "on", "mock", req)
	if !ok || k1 == "" {
		t.Fatalf("expected shouldCache=true with header on and temp 0")
	}

	// 3. With non-zero temperature -> should NOT cache
	hotTemp := 0.7
	req.Temperature = &hotTemp
	_, ok = ComputeKey("t1", policy, "on", "mock", req)
	if ok {
		t.Fatalf("expected shouldCache=false with temperature 0.7")
	}

	// 4. Tenant isolation: different tenants get different keys
	req.Temperature = &zeroTemp
	k2, _ := ComputeKey("t2", policy, "on", "mock", req)
	if k1 == k2 {
		t.Fatalf("tenant 1 and tenant 2 must not have identical cache keys")
	}
}

func TestMemoryCacheStoreAndRetrieve(t *testing.T) {
	c := NewMemoryCache()
	ctx := context.Background()

	entry := &Entry{
		Response: &openai.ChatCompletionResponse{
			ID: "chatcmpl-cached",
		},
		Chunks:       []string{"Hello", " world"},
		InputTokens:  10,
		OutputTokens: 2,
		CreatedAt:    time.Now(),
	}

	key := "test-key"
	if err := c.Set(ctx, key, entry, time.Minute); err != nil {
		t.Fatalf("set failed: %v", err)
	}

	retrieved, hit := c.Get(ctx, key)
	if !hit || retrieved == nil {
		t.Fatalf("expected cache hit")
	}
	if retrieved.Response.ID != "chatcmpl-cached" {
		t.Fatalf("unexpected cached response id: %s", retrieved.Response.ID)
	}
}
