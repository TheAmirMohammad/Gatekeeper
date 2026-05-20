package anthropic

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

// Provider implements provider.Provider for Anthropic Messages API.
type Provider struct {
	name       string
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// New creates an Anthropic provider.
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
	if baseURL == "" {
		baseURL = "https://api.anthropic.com/v1"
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

// Anthropic message wire types
type anthropicMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type anthropicRequest struct {
	Model       string             `json:"model"`
	Messages    []anthropicMessage `json:"messages"`
	System      string             `json:"system,omitempty"`
	MaxTokens   int                `json:"max_tokens"`
	Temperature *float64           `json:"temperature,omitempty"`
	Stream      bool               `json:"stream"`
}

func (p *Provider) ChatStream(ctx context.Context, req *openai.ChatCompletionRequest) (provider.Stream, error) {
	// Translate OpenAI messages -> Anthropic Messages API format
	var systemPrompt string
	var messages []anthropicMessage

	for _, msg := range req.Messages {
		if strings.EqualFold(msg.Role, "system") {
			if systemPrompt != "" {
				systemPrompt += "\n\n"
			}
			systemPrompt += msg.Content
		} else {
			role := msg.Role
			if role != "user" && role != "assistant" {
				role = "user"
			}
			// Anthropic requires strictly alternating user/assistant turns
			if len(messages) > 0 && messages[len(messages)-1].Role == role {
				messages[len(messages)-1].Content += "\n\n" + msg.Content
			} else {
				messages = append(messages, anthropicMessage{
					Role:    role,
					Content: msg.Content,
				})
			}
		}
	}

	maxTokens := 4096
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTokens = *req.MaxTokens
	}

	anthropicReq := anthropicRequest{
		Model:       req.Model,
		Messages:    messages,
		System:      systemPrompt,
		MaxTokens:   maxTokens,
		Temperature: req.Temperature,
		Stream:      true,
	}

	bodyBytes, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal anthropic request: %w", err)
	}

	url := fmt.Sprintf("%s/messages", p.baseURL)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create http request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("x-api-key", p.apiKey)
	httpReq.Header.Set("anthropic-version", "2023-06-01")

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

		var kind provider.ErrorKind
		var retryable bool
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			kind = provider.ErrorKindRateLimited
			retryable = true
		case http.StatusServiceUnavailable, http.StatusBadGateway, 529:
			kind = provider.ErrorKindOverloaded
			retryable = true
		case http.StatusUnauthorized, http.StatusForbidden:
			kind = provider.ErrorKindAuth
			retryable = false
		case http.StatusBadRequest:
			kind = provider.ErrorKindInvalidRequest
			retryable = false
		default:
			kind = provider.ErrorKindUpstream
			retryable = resp.StatusCode >= 500
		}

		return nil, &provider.NormalizedError{
			Provider:   p.name,
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("anthropic returned status %d: %s", resp.StatusCode, msg),
			Kind:       kind,
			Retryable:  retryable,
		}
	}

	return newAnthropicStream(resp.Body), nil
}

type anthropicStream struct {
	reader io.ReadCloser
	scan   *bufio.Scanner
	done   bool
	inputTokens int
	outputTokens int
}

func newAnthropicStream(reader io.ReadCloser) *anthropicStream {
	return &anthropicStream{
		reader: reader,
		scan:   bufio.NewScanner(reader),
	}
}

func (s *anthropicStream) Close() error {
	return s.reader.Close()
}

func (s *anthropicStream) Next() (provider.Event, error) {
	if s.done {
		return provider.Event{}, io.EOF
	}

	for s.scan.Scan() {
		line := strings.TrimSpace(s.scan.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}

		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var raw map[string]any
		if err := json.Unmarshal([]byte(data), &raw); err != nil {
			continue
		}

		eventType, _ := raw["type"].(string)
		switch eventType {
		case "content_block_delta":
			if delta, ok := raw["delta"].(map[string]any); ok {
				if text, ok := delta["text"].(string); ok {
					return provider.Event{
						Type:         provider.EventDelta,
						DeltaContent: text,
					}, nil
				}
			}

		case "message_start":
			if msg, ok := raw["message"].(map[string]any); ok {
				if usage, ok := msg["usage"].(map[string]any); ok {
					if in, ok := usage["input_tokens"].(float64); ok {
						s.inputTokens = int(in)
					}
				}
			}

		case "message_delta":
			if usage, ok := raw["usage"].(map[string]any); ok {
				if out, ok := usage["output_tokens"].(float64); ok {
					s.outputTokens = int(out)
				}
			}
			stopReason := "stop"
			if delta, ok := raw["delta"].(map[string]any); ok {
				if sr, ok := delta["stop_reason"].(string); ok {
					switch sr {
					case "end_turn":
						stopReason = "stop"
					case "max_tokens":
						stopReason = "length"
					case "tool_use":
						stopReason = "tool_calls"
					default:
						stopReason = sr
					}
				}
			}
			return provider.Event{
				Type:         provider.EventFinish,
				FinishReason: stopReason,
				Usage: &openai.Usage{
					PromptTokens:     s.inputTokens,
					CompletionTokens: s.outputTokens,
					TotalTokens:      s.inputTokens + s.outputTokens,
				},
			}, nil

		case "message_stop":
			s.done = true
			return provider.Event{}, io.EOF

		case "error":
			s.done = true
			errMsg := "anthropic stream error"
			if errMap, ok := raw["error"].(map[string]any); ok {
				if m, ok := errMap["message"].(string); ok {
					errMsg = m
				}
			}
			return provider.Event{
				Type:  provider.EventError,
				Error: fmt.Errorf("anthropic error: %s", errMsg),
			}, nil
		}
	}

	if err := s.scan.Err(); err != nil {
		return provider.Event{}, err
	}

	s.done = true
	return provider.Event{}, io.EOF
}
