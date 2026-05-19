package provider

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

// EventType distinguishes stream events.
type EventType string

const (
	EventDelta  EventType = "delta"
	EventUsage  EventType = "usage"
	EventFinish EventType = "finish"
	EventError  EventType = "error"
)

// Event is the normalized event emitted by all providers.
type Event struct {
	Type         EventType
	DeltaContent string
	FinishReason string
	Usage        *openai.Usage
	Error        error
}

// Stream defines the streaming interface from an upstream provider.
type Stream interface {
	Next() (Event, error)
	Close() error
}

// ErrorKind categorizes upstream provider errors.
type ErrorKind string

const (
	ErrorKindRateLimited    ErrorKind = "rate_limited"
	ErrorKindOverloaded     ErrorKind = "overloaded"
	ErrorKindInvalidRequest ErrorKind = "invalid_request"
	ErrorKindAuth           ErrorKind = "auth"
	ErrorKindTimeout        ErrorKind = "timeout"
	ErrorKindUpstream       ErrorKind = "upstream"
)

// NormalizedError standardizes provider error responses.
type NormalizedError struct {
	Provider   string    `json:"provider"`
	StatusCode int       `json:"status_code"`
	Message    string    `json:"message"`
	Kind       ErrorKind `json:"kind"`
	Retryable  bool      `json:"retryable"`
	Err        error     `json:"-"`
}

func (e *NormalizedError) Error() string {
	return fmt.Sprintf("[%s] %s (HTTP %d, kind: %s, retryable: %v)", e.Provider, e.Message, e.StatusCode, e.Kind, e.Retryable)
}

func (e *NormalizedError) Unwrap() error {
	return e.Err
}

// Provider represents an upstream LLM provider.
type Provider interface {
	Name() string
	ChatStream(ctx context.Context, req *openai.ChatCompletionRequest) (Stream, error)
	Chat(ctx context.Context, req *openai.ChatCompletionRequest) (*openai.ChatCompletionResponse, error)
}

// DrainStream drains a stream and compiles it into a single ChatCompletionResponse.
func DrainStream(stream Stream, req *openai.ChatCompletionRequest) (*openai.ChatCompletionResponse, error) {
	defer stream.Close()

	var sb strings.Builder
	var lastUsage *openai.Usage
	finishReason := "stop"

	for {
		ev, err := stream.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}

		switch ev.Type {
		case EventDelta:
			sb.WriteString(ev.DeltaContent)
		case EventFinish:
			if ev.FinishReason != "" {
				finishReason = ev.FinishReason
			}
		case EventUsage:
			if ev.Usage != nil {
				lastUsage = ev.Usage
			}
		case EventError:
			return nil, ev.Error
		}
	}

	content := sb.String()
	if lastUsage == nil {
		promptTokens := 0
		for _, m := range req.Messages {
			promptTokens += len(strings.Fields(m.Content))
		}
		completionTokens := len(strings.Fields(content))
		lastUsage = &openai.Usage{
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			TotalTokens:      promptTokens + completionTokens,
		}
	}

	resp := &openai.ChatCompletionResponse{
		ID:      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []openai.Choice{
			{
				Index: 0,
				Message: openai.ChatMessage{
					Role:    "assistant",
					Content: content,
				},
				FinishReason: finishReason,
			},
		},
		Usage: lastUsage,
	}

	return resp, nil
}
