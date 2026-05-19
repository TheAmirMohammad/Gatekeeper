package openaicompat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
)

// Provider implements provider.Provider for OpenAI-compatible APIs (OpenAI, Ollama, mock).
type Provider struct {
	name       string
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// New creates an OpenAI-compatible provider.
func New(name, baseURL, apiKey string, httpClient *http.Client) *Provider {
	if httpClient == nil {
		httpClient = &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        100,
				MaxIdleConnsPerHost: 20,
				IdleConnTimeout:     90 * time.Second,
			},
		}
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	return &Provider{
		name:       name,
		baseURL:    baseURL,
		apiKey:     apiKey,
		httpClient: httpClient,
	}
}

func (p *Provider) Name() string {
	return p.name
}

func (p *Provider) Chat(ctx context.Context, req *openai.ChatCompletionRequest) (*openai.ChatCompletionResponse, error) {
	stream, err := p.ChatStream(ctx, req)
	if err != nil {
		return nil, err
	}
	return provider.DrainStream(stream, req)
}

func (p *Provider) ChatStream(ctx context.Context, req *openai.ChatCompletionRequest) (provider.Stream, error) {
	reqCopy := *req
	reqCopy.Stream = true
	if reqCopy.StreamOptions == nil {
		reqCopy.StreamOptions = &openai.StreamOptions{IncludeUsage: true}
	}

	bodyBytes, err := json.Marshal(reqCopy)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	url := fmt.Sprintf("%s/chat/completions", p.baseURL)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create http request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, &provider.NormalizedError{
				Provider:   p.name,
				StatusCode: http.StatusGatewayTimeout,
				Message:    "request context cancelled or timed out",
				Kind:       provider.ErrorKindTimeout,
				Retryable:  true,
				Err:        err,
			}
		}
		return nil, &provider.NormalizedError{
			Provider:   p.name,
			StatusCode: http.StatusBadGateway,
			Message:    err.Error(),
			Kind:       provider.ErrorKindUpstream,
			Retryable:  true,
			Err:        err,
		}
	}

	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		msg := string(errBytes)

		var errKind provider.ErrorKind
		var retryable bool

		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			errKind = provider.ErrorKindRateLimited
			retryable = true
		case http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout:
			errKind = provider.ErrorKindOverloaded
			retryable = true
		case http.StatusUnauthorized, http.StatusForbidden:
			errKind = provider.ErrorKindAuth
			retryable = false
		case http.StatusBadRequest:
			errKind = provider.ErrorKindInvalidRequest
			retryable = false
		default:
			errKind = provider.ErrorKindUpstream
			retryable = resp.StatusCode >= 500
		}

		return nil, &provider.NormalizedError{
			Provider:   p.name,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("upstream returned status %d: %s", resp.StatusCode, msg),
			Kind:       errKind,
			Retryable:  retryable,
		}
	}

	return newSSEStream(resp.Body), nil
}

type sseStream struct {
	reader io.ReadCloser
	scan   *bufio.Scanner
	done   bool
}

func newSSEStream(reader io.ReadCloser) *sseStream {
	return &sseStream{
		reader: reader,
		scan:   bufio.NewScanner(reader),
	}
}

func (s *sseStream) Close() error {
	return s.reader.Close()
}

func (s *sseStream) Next() (provider.Event, error) {
	if s.done {
		return provider.Event{}, io.EOF
	}

	for s.scan.Scan() {
		line := strings.TrimSpace(s.scan.Text())
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}

		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			s.done = true
			return provider.Event{
				Type:         provider.EventFinish,
				FinishReason: "stop",
			}, nil
		}

		var chunk openai.ChatCompletionChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return provider.Event{
				Type:  provider.EventError,
				Error: fmt.Errorf("malformed chunk: %w", err),
			}, nil
		}

		if chunk.Usage != nil {
			return provider.Event{
				Type:  provider.EventUsage,
				Usage: chunk.Usage,
			}, nil
		}

		if len(chunk.Choices) > 0 {
			choice := chunk.Choices[0]
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				return provider.Event{
					Type:         provider.EventFinish,
					DeltaContent: choice.Delta.Content,
					FinishReason: *choice.FinishReason,
				}, nil
			}
			return provider.Event{
				Type:         provider.EventDelta,
				DeltaContent: choice.Delta.Content,
			}, nil
		}
	}

	if err := s.scan.Err(); err != nil {
		return provider.Event{}, err
	}

	s.done = true
	return provider.Event{}, io.EOF
}
