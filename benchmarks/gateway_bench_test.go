package benchmarks

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gatekeeper/gatekeeper/internal/gateway"
	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gatekeeper/gatekeeper/internal/provider/mock"
)

func BenchmarkMockProviderDirect(b *testing.B) {
	mockP := mock.New("mock-direct")
	mockP.Responses = []string{"Benchmark direct response"}

	req := &openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Benchmarking direct latency"},
		},
	}
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := mockP.Chat(ctx, req)
		if err != nil {
			b.Fatalf("direct error: %v", err)
		}
	}
}

func BenchmarkGatewayProxyOverhead(b *testing.B) {
	mockP := mock.New("mock-proxied")
	mockP.Responses = []string{"Benchmark proxied response"}

	srv := gateway.NewServer(gateway.Config{MaxBodyBytes: 1 << 20}, map[string]provider.Provider{"mock": mockP}, mockP)

	reqPayload := openai.ChatCompletionRequest{
		Model: "mock-echo",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Benchmarking gateway proxy latency overhead"},
		},
		Stream: false,
	}
	bodyBytes, _ := json.Marshal(reqPayload)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("proxy error: status %d", w.Code)
		}
	}
}
