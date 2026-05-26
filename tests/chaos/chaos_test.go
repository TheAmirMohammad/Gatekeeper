package chaos

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/breaker"
	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gatekeeper/gatekeeper/internal/provider/mock"
	"github.com/gatekeeper/gatekeeper/internal/router"
)

func TestChaosFailoverBeforeFirstToken(t *testing.T) {
	primary := mock.New("primary-unhealthy")
	primary.Err = &provider.NormalizedError{
		Provider:   "primary-unhealthy",
		StatusCode: http.StatusServiceUnavailable,
		Message:    "overloaded",
		Kind:       provider.ErrorKindOverloaded,
		Retryable:  true,
	}

	backup := mock.New("backup-healthy")
	backup.Responses = []string{"Recovered response from backup provider"}

	providers := map[string]provider.Provider{
		"primary": primary,
		"backup":  backup,
	}

	cb := breaker.NewMemoryBreaker(3, time.Minute)
	r := router.NewRouter(providers, cb)

	policy := auth.Policy{
		AllowedModels: []string{"*"},
		Aliases: map[string][]string{
			"smart": {"primary/model", "backup/model"},
		},
	}

	req := &openai.ChatCompletionRequest{
		Model: "smart",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Run critical query"},
		},
	}

	resp, target, attempts, err := r.ExecuteChat(context.Background(), req, policy)
	if err != nil {
		t.Fatalf("unexpected failover error: %v", err)
	}

	if attempts != 2 {
		t.Fatalf("expected exactly 2 attempts, got %d", attempts)
	}
	if target.ProviderName != "backup" {
		t.Fatalf("expected target backup, got %s", target.ProviderName)
	}
	if !strings.Contains(resp.Choices[0].Message.Content, "backup provider") {
		t.Fatalf("unexpected reply content: %s", resp.Choices[0].Message.Content)
	}
}

func TestChaosMidStreamTruncationPolicy(t *testing.T) {
	// Provider truncates after emitting 2 chunks
	truncatingProvider := mock.New("truncating-provider")
	truncatingProvider.Responses = []string{"Chunk1 Chunk2 Chunk3 Chunk4"}
	truncatingProvider.TruncateAfter = 2

	stream, err := truncatingProvider.ChatStream(context.Background(), &openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Tell me a story"},
		},
	})
	if err != nil {
		t.Fatalf("failed to start stream: %v", err)
	}
	defer stream.Close()

	chunksReceived := 0
	for {
		ev, err := stream.Next()
		if err != nil {
			break
		}
		if ev.Type == provider.EventDelta {
			chunksReceived++
		}
	}

	if chunksReceived != 2 {
		t.Fatalf("expected stream to truncate cleanly after 2 chunks, got %d", chunksReceived)
	}
}

func TestChaosRateLimitStormTripsBreaker(t *testing.T) {
	cb := breaker.NewMemoryBreaker(3, 100*time.Millisecond)
	ctx := context.Background()

	// 429 storm
	for i := 0; i < 3; i++ {
		cb.RecordFailure(ctx, "rate-limited-provider", "model-x")
	}

	if cb.Allow(ctx, "rate-limited-provider", "model-x") {
		t.Fatalf("circuit breaker should have opened after 3 failures")
	}
	if cb.GetState(ctx, "rate-limited-provider", "model-x") != breaker.StateOpen {
		t.Fatalf("expected state Open")
	}
}
