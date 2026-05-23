package router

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
)

func TestRouterFallbackOnRetryableError(t *testing.T) {
	// Primary mock fails with 503
	primaryMock := mock.New("primary")
	primaryMock.Err = &provider.NormalizedError{
		Provider:   "primary",
		StatusCode: http.StatusServiceUnavailable,
		Message:    "overloaded",
		Kind:       provider.ErrorKindOverloaded,
		Retryable:  true,
	}

	// Secondary mock succeeds
	secondaryMock := mock.New("secondary")
	secondaryMock.Responses = []string{"Hello from secondary provider!"}

	providers := map[string]provider.Provider{
		"primary":   primaryMock,
		"secondary": secondaryMock,
	}
	cb := breaker.NewMemoryBreaker(3, time.Minute)
	r := NewRouter(providers, cb)

	policy := auth.Policy{
		AllowedModels: []string{"*"},
		Aliases: map[string][]string{
			"smart": {"primary/model-a", "secondary/model-b"},
		},
	}

	req := &openai.ChatCompletionRequest{
		Model: "smart",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello"},
		},
	}

	resp, target, attempts, err := r.ExecuteChat(context.Background(), req, policy)
	if err != nil {
		t.Fatalf("unexpected router error: %v", err)
	}

	if attempts != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts)
	}
	if target.ProviderName != "secondary" {
		t.Fatalf("expected fallback to secondary, got %s", target.ProviderName)
	}
	if !strings.Contains(resp.Choices[0].Message.Content, "secondary provider") {
		t.Fatalf("unexpected content: %s", resp.Choices[0].Message.Content)
	}
}

func TestRouterNonRetryableStopsFallback(t *testing.T) {
	// Primary fails with 400 Bad Request (non-retryable)
	primaryMock := mock.New("primary")
	primaryMock.Err = &provider.NormalizedError{
		Provider:   "primary",
		StatusCode: http.StatusBadRequest,
		Message:    "invalid prompt formatting",
		Kind:       provider.ErrorKindInvalidRequest,
		Retryable:  false,
	}

	secondaryMock := mock.New("secondary")
	providers := map[string]provider.Provider{
		"primary":   primaryMock,
		"secondary": secondaryMock,
	}
	r := NewRouter(providers, nil)

	policy := auth.Policy{
		AllowedModels: []string{"*"},
		Aliases: map[string][]string{
			"smart": {"primary/model-a", "secondary/model-b"},
		},
	}

	req := &openai.ChatCompletionRequest{
		Model: "smart",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello"},
		},
	}

	_, _, attempts, err := r.ExecuteChat(context.Background(), req, policy)
	if err == nil {
		t.Fatalf("expected error from non-retryable 400")
	}
	if attempts != 1 {
		t.Fatalf("expected 1 attempt (no fallback), got %d", attempts)
	}
}

func TestRouterModelAllowList(t *testing.T) {
	mockP := mock.New("mock")
	r := NewRouter(map[string]provider.Provider{"mock": mockP}, nil)

	policy := auth.Policy{
		AllowedModels: []string{"gpt-4o", "mock-echo"},
	}

	req := &openai.ChatCompletionRequest{
		Model: "unapproved-model",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello"},
		},
	}

	_, _, _, err := r.ExecuteChat(context.Background(), req, policy)
	if err == nil {
		t.Fatalf("expected error when model is not in allowed list")
	}
	if !strings.Contains(err.Error(), "not in the allowed models") {
		t.Fatalf("unexpected error message: %v", err)
	}
}
