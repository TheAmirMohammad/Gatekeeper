package mockprovider

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

func TestMockProviderNonStreaming(t *testing.T) {
	server := NewServer(ChaosConfig{})

	reqPayload := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello world testing"},
		},
		Stream: false,
	}
	data, _ := json.Marshal(reqPayload)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	server.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp openai.ChatCompletionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if len(resp.Choices) == 0 {
		t.Fatalf("expected at least one choice")
	}
	if !strings.Contains(resp.Choices[0].Message.Content, "Hello world testing") {
		t.Errorf("expected echo response, got: %s", resp.Choices[0].Message.Content)
	}
	if resp.Usage == nil || resp.Usage.TotalTokens <= 0 {
		t.Errorf("expected token usage in response")
	}
}

func TestMockProviderStreamingSSE(t *testing.T) {
	server := NewServer(ChaosConfig{})

	reqPayload := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Stream test"},
		},
		Stream: true,
	}
	data, _ := json.Marshal(reqPayload)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(data))
	w := httptest.NewRecorder()

	server.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "data: [DONE]") {
		t.Errorf("expected SSE to terminate with data: [DONE]")
	}
	if !strings.Contains(body, "chat.completion.chunk") {
		t.Errorf("expected SSE chunks in body")
	}
}

func TestMockProviderChaosKnobs(t *testing.T) {
	server := NewServer(ChaosConfig{})

	// Test 429 Rate Limit with Retry-After
	reqPayload := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Chaos test"},
		},
	}
	data, _ := json.Marshal(reqPayload)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(data))
	req.Header.Set("X-Chaos-Error-Code", "429")
	w := httptest.NewRecorder()

	server.ServeHTTP(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", w.Code)
	}
	if w.Header().Get("Retry-After") != "2" {
		t.Errorf("expected Retry-After header, got %s", w.Header().Get("Retry-After"))
	}
}
