package anthropic

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

func TestAnthropicContractFixture(t *testing.T) {
	fixtureData, err := os.ReadFile("../../../testdata/anthropic/stream.sse")
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "test-anthropic-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("anthropic-version") != "2023-06-01" {
			http.Error(w, "missing header", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(fixtureData)
	}))
	defer server.Close()

	client := New("claude", server.URL, "test-anthropic-key", server.Client())

	req := &openai.ChatCompletionRequest{
		Model: "claude-3-5-sonnet-20241022",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: "Be helpful"},
			{Role: "user", Content: "Hello"},
		},
		Stream: true,
	}

	resp, err := client.Chat(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := "Hello from Claude!"
	if resp.Choices[0].Message.Content != expected {
		t.Fatalf("expected content %q, got %q", expected, resp.Choices[0].Message.Content)
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Fatalf("expected finish_reason stop, got %q", resp.Choices[0].FinishReason)
	}
	if resp.Usage.PromptTokens != 25 || resp.Usage.CompletionTokens != 15 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
}

func TestAnthropicErrorNormalization(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"rate limit exceeded"}}`))
	}))
	defer server.Close()

	client := New("claude", server.URL, "key", server.Client())
	req := &openai.ChatCompletionRequest{
		Model: "claude-3-5-sonnet",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hi"},
		},
	}

	_, err := client.Chat(context.Background(), req)
	if err == nil {
		t.Fatalf("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "rate_limited") {
		t.Fatalf("expected rate_limited in error, got %v", err)
	}
}
