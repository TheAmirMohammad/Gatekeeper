package gemini

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

func TestGeminiContractFixture(t *testing.T) {
	fixtureData, err := os.ReadFile("../../../testdata/gemini/stream.sse")
	if err != nil {
		t.Fatalf("failed to read fixture: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "streamGenerateContent") {
			http.Error(w, "invalid path", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(fixtureData)
	}))
	defer server.Close()

	client := New("gemini", server.URL, "test-gemini-key", server.Client())

	req := &openai.ChatCompletionRequest{
		Model: "gemini-1.5-flash",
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

	expected := "Hello from Gemini!"
	if resp.Choices[0].Message.Content != expected {
		t.Fatalf("expected content %q, got %q", expected, resp.Choices[0].Message.Content)
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Fatalf("expected finish_reason stop, got %q", resp.Choices[0].FinishReason)
	}
	if resp.Usage.PromptTokens != 18 || resp.Usage.CompletionTokens != 10 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
}

func TestGeminiErrorNormalization(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":503,"message":"The model is overloaded."}}`))
	}))
	defer server.Close()

	client := New("gemini", server.URL, "key", server.Client())
	req := &openai.ChatCompletionRequest{
		Model: "gemini-1.5-flash",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hi"},
		},
	}

	_, err := client.Chat(context.Background(), req)
	if err == nil {
		t.Fatalf("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "overloaded") {
		t.Fatalf("expected overloaded in error, got %v", err)
	}
}
