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

	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/budget"
	"github.com/gatekeeper/gatekeeper/internal/cache"
	"github.com/gatekeeper/gatekeeper/internal/filters"
	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gatekeeper/gatekeeper/internal/provider/mock"
	"github.com/gatekeeper/gatekeeper/internal/router"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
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

func TestGatewayContentSafetyFilter(t *testing.T) {
	mockP := mock.New("mock-test")
	mockP.Responses = []string{"Response text"}

	blockFilter := filters.NewBlocklistFilter([]string{"malicious_payload", "drop database"})
	deps := Dependencies{
		RequestFilters: []filters.RequestFilter{blockFilter},
	}

	srv := NewServerWithDeps(Config{MaxBodyBytes: 1 << 20}, deps, nil, mockP)

	reqBody := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Please run malicious_payload right now"},
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "content_blocked") {
		t.Fatalf("expected content_blocked error code, got: %s", w.Body.String())
	}
}

func TestGatewayCacheHitExactMatch(t *testing.T) {
	mockP := mock.New("mock-cacheable")
	mockP.Responses = []string{"Deterministic response for caching"}

	cCache := cache.NewMemoryCache()
	deps := Dependencies{
		Cache: cCache,
	}

	srv := NewServerWithDeps(Config{MaxBodyBytes: 1 << 20}, deps, nil, mockP)

	zeroTemp := 0.0
	reqBody := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "What is 2+2?"},
		},
		Temperature: &zeroTemp,
	}
	bodyBytes, _ := json.Marshal(reqBody)

	// First Request: Cache Miss -> Populates cache
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("X-Gatekeeper-Cache", "true")
	w1 := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on first call, got %d", w1.Code)
	}

	// Second Request: Cache Hit!
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Gatekeeper-Cache", "true")
	w2 := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on second call, got %d", w2.Code)
	}

	if w2.Header().Get("X-Gatekeeper-Cache") != "hit" {
		t.Fatalf("expected X-Gatekeeper-Cache: hit header on cache hit, got: %s", w2.Header().Get("X-Gatekeeper-Cache"))
	}
}

func TestGatewayBudgetExceeded(t *testing.T) {
	mockP := mock.New("mock-test")
	bMgr := budget.NewMemoryManager()
	tenantID := uuid.New()

	deps := Dependencies{
		Budget: bMgr,
		AuthMiddleware: func(c *gin.Context) {
			policy := auth.DefaultPolicy()
			policy.MonthlyBudget = 10 // only 10 micro-dollars (< $0.0001)
			c.Set("tenant", &auth.Tenant{
				ID:     tenantID,
				Name:   "Broke Tenant",
				Policy: policy,
			})
			c.Next()
		},
	}

	srv := NewServerWithDeps(Config{MaxBodyBytes: 1 << 20}, deps, nil, mockP)

	reqBody := openai.ChatCompletionRequest{
		Model: "claude-3-5-sonnet-20241022",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Run expensive completion"},
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusPaymentRequired {
		t.Fatalf("expected 402 Payment Required, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "budget_exceeded") {
		t.Fatalf("expected budget_exceeded error, got: %s", w.Body.String())
	}
}

func TestGatewayAdaptiveAutoRouting(t *testing.T) {
	fastMock := mock.New("fast-mock")
	fastMock.Responses = []string{"Fast response"}

	smartMock := mock.New("smart-mock")
	smartMock.Responses = []string{"Smart analytical reasoning response"}

	providers := map[string]provider.Provider{
		"fast-mock":  fastMock,
		"smart-mock": smartMock,
	}

	rEngine := router.NewRouter(providers, nil)
	deps := Dependencies{
		Router: rEngine,
		AuthMiddleware: func(c *gin.Context) {
			policy := auth.DefaultPolicy()
			policy.Aliases = map[string][]string{
				"fast":  {"fast-mock/model"},
				"smart": {"smart-mock/model"},
			}
			c.Set("tenant", &auth.Tenant{
				ID:     uuid.New(),
				Name:   "Smart Routing Tenant",
				Policy: policy,
			})
			c.Next()
		},
	}

	srv := NewServerWithDeps(Config{MaxBodyBytes: 1 << 20}, deps, providers, fastMock)

	// Complex reasoning request with keywords "prove step by step algorithm"
	reqBody := openai.ChatCompletionRequest{
		Model: "auto",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Explain step by step and prove the complexity tradeoff of this algorithm func solve()"},
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
	}

	if w.Header().Get("X-Gatekeeper-Provider") != "smart-mock" {
		t.Fatalf("expected routing to smart-mock for complex reasoning task, got: %s", w.Header().Get("X-Gatekeeper-Provider"))
	}
}
