package ratelimit

import (
	"context"
	"testing"

	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/openai"
)

func TestMemoryLimiterTokenBucket(t *testing.T) {
	limiter := NewMemoryLimiter()
	ctx := context.Background()

	policy := auth.Policy{
		RequestsPerMin: 5,
		TokensPerMin:   50000,
	}

	req := &openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello world"},
		},
	}

	// First 5 requests succeed
	for i := 0; i < 5; i++ {
		res, err := limiter.Reserve(ctx, "tenant-test", "key-1", policy, req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Allowed {
			t.Fatalf("request %d should have been allowed", i+1)
		}
	}

	// 6th request is rejected by requests/min limit
	res, err := limiter.Reserve(ctx, "tenant-test", "key-1", policy, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Allowed {
		t.Fatalf("6th request should have been rejected by rate limit")
	}
	if res.RetryAfterSeconds <= 0 {
		t.Fatalf("expected positive retry-after seconds, got %d", res.RetryAfterSeconds)
	}
}

func TestMemoryLimiterSettleRefund(t *testing.T) {
	limiter := NewMemoryLimiter()
	ctx := context.Background()

	policy := auth.Policy{
		RequestsPerMin: 100,
		TokensPerMin:   10000,
	}

	maxTok := 2000
	req := &openai.ChatCompletionRequest{
		Model:     "mock-echo",
		MaxTokens: &maxTok,
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello"},
		},
	}

	res, err := limiter.Reserve(ctx, "tenant-refund", "key-1", policy, req)
	if err != nil || !res.Allowed {
		t.Fatalf("expected allowed: %v", err)
	}

	// Settle: worst case was ~2010 tokens, actual used was 50 tokens
	err = limiter.Settle(ctx, "tenant-refund", res.WorstCaseAllocated, 50)
	if err != nil {
		t.Fatalf("settle error: %v", err)
	}
}
