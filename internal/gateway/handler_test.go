package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gatekeeper/gatekeeper/internal/provider/mock"
)

func TestGatewayNonStreamingRoundTrip(t *testing.T) {
	mockP := mock.New("mock-test")
	mockP.Responses = []string{"Hello from Gatekeeper proxy!"}

	srv := NewServer(Config{MaxBodyBytes: 1 << 20}, nil, mockP)

	reqBody := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Ping"},
		},
		Stream: false,
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
	}

	var resp openai.ChatCompletionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(resp.Choices) == 0 || !strings.Contains(resp.Choices[0].Message.Content, "Hello from Gatekeeper proxy!") {
		t.Fatalf("unexpected response content: %+v", resp)
	}

	if w.Header().Get("X-Gatekeeper-Provider") != "mock-test" {
		t.Fatalf("expected X-Gatekeeper-Provider header")
	}
}

func TestGatewayStreamingSSERelay(t *testing.T) {
	mockP := mock.New("mock-test")
	mockP.Responses = []string{"Streamed chunk test"}

	srv := NewServer(Config{MaxBodyBytes: 1 << 20}, nil, mockP)

	reqBody := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Stream me"},
		},
		Stream: true,
		StreamOptions: &openai.StreamOptions{
			IncludeUsage: true,
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	contentType := w.Header().Get("Content-Type")
	if !strings.Contains(contentType, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %s", contentType)
	}

	body := w.Body.String()
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("expected [DONE] in stream body, got: %s", body)
	}
	if !strings.Contains(body, "chat.completion.chunk") {
		t.Fatalf("expected chat.completion.chunk in stream body, got: %s", body)
	}
}

func TestGatewayRequestBodyLimit(t *testing.T) {
	mockP := mock.New("mock-test")
	// Set small limit of 50 bytes
	srv := NewServer(Config{MaxBodyBytes: 50}, nil, mockP)

	hugePayload := strings.Repeat("A", 200)
	reqBody := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: hugePayload},
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 Request Entity Too Large, got %d", w.Code)
	}
}

func TestGatewayUpstreamErrorMapping(t *testing.T) {
	mockP := mock.New("failing-mock")
	mockP.Err = &provider.NormalizedError{
		Provider:   "failing-mock",
		StatusCode: http.StatusTooManyRequests,
		Message:    "upstream rate limit exceeded",
		Kind:       provider.ErrorKindRateLimited,
		Retryable:  true,
	}

	srv := NewServer(Config{MaxBodyBytes: 1 << 20}, nil, mockP)

	reqBody := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello"},
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests, got %d", w.Code)
	}

	if !strings.Contains(w.Body.String(), "rate_limited") {
		t.Fatalf("expected rate_limited in error body: %s", w.Body.String())
	}
}

func TestGatewayClientCancelStream(t *testing.T) {
	mockP := mock.New("slow-mock")
	mockP.Responses = []string{"Long response that will be cancelled mid-stream"}
	mockP.Latency = 50 * time.Millisecond

	srv := NewServer(Config{MaxBodyBytes: 1 << 20}, nil, mockP)

	reqBody := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Stream me slowly"},
		},
		Stream: true,
	}
	bodyBytes, _ := json.Marshal(reqBody)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	// Cancel after 10ms
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	srv.Handler().ServeHTTP(w, req)
	// Server should cleanly exit without hanging
}
