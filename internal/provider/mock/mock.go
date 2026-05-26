package mock

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
)

// Provider implements an in-memory mock provider with configurable latency and errors.
type Provider struct {
	name          string
	Responses     []string
	Err           error
	Latency       time.Duration
	TruncateAfter int
}

// New creates an in-memory mock provider.
func New(name string) *Provider {
	return &Provider{
		name: name,
		Responses: []string{
			"Hello from mock provider! Everything is operational.",
		},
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
	if p.Err != nil {
		return nil, p.Err
	}

	reply := "Echo from mock provider"
	if len(p.Responses) > 0 {
		reply = p.Responses[0]
	}

	tokens := strings.Split(reply, " ")
	return &memStream{
		tokens:        tokens,
		latency:       p.Latency,
		truncateAfter: p.TruncateAfter,
	}, nil
}

type memStream struct {
	mu            sync.Mutex
	tokens        []string
	idx           int
	latency       time.Duration
	truncateAfter int
	done          bool
}

func (s *memStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = true
	return nil
}

func (s *memStream) Next() (provider.Event, error) {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return provider.Event{}, io.EOF
	}
	s.mu.Unlock()

	if s.latency > 0 {
		time.Sleep(s.latency)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.done {
		return provider.Event{}, io.EOF
	}

	if s.truncateAfter > 0 && s.idx >= s.truncateAfter {
		s.done = true
		return provider.Event{}, io.EOF
	}

	if s.idx < len(s.tokens) {
		token := s.tokens[s.idx]
		s.idx++
		space := " "
		if s.idx == 1 {
			space = ""
		}
		return provider.Event{
			Type:         provider.EventDelta,
			DeltaContent: space + token,
		}, nil
	}

	s.done = true
	return provider.Event{
		Type:         provider.EventFinish,
		FinishReason: "stop",
		Usage: &openai.Usage{
			PromptTokens:     10,
			CompletionTokens: len(s.tokens),
			TotalTokens:      10 + len(s.tokens),
		},
	}, nil
}
