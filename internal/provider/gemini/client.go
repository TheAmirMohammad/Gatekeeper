package gemini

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

// Provider implements provider.Provider for Google Gemini API.
type Provider struct {
	name       string
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// New creates a Gemini provider.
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
		baseURL = "https://generativelanguage.googleapis.com/v1beta"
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

type geminiPart struct {
	Text string `json:"text"`
}

type geminiContent struct {
	Role  string       `json:"role"`
	Parts []geminiPart `json:"parts"`
}

type geminiReq struct {
	Contents          []geminiContent `json:"contents"`
	SystemInstruction *geminiContent  `json:"systemInstruction,omitempty"`
	GenerationConfig  *struct {
		Temperature     *float64 `json:"temperature,omitempty"`
		MaxOutputTokens int      `json:"maxOutputTokens,omitempty"`
	} `json:"generationConfig,omitempty"`
}

func (p *Provider) ChatStream(ctx context.Context, req *openai.ChatCompletionRequest) (provider.Stream, error) {
	var systemInstruction *geminiContent
	var contents []geminiContent

	for _, msg := range req.Messages {
		if strings.EqualFold(msg.Role, "system") {
			systemInstruction = &geminiContent{
				Parts: []geminiPart{{Text: msg.Content}},
			}
		} else {
			role := "user"
			if strings.EqualFold(msg.Role, "assistant") {
				role = "model"
			}
			contents = append(contents, geminiContent{
				Role:  role,
				Parts: []geminiPart{{Text: msg.Content}},
			})
		}
	}

	model := req.Model
	if model == "" || model == "smart" || model == "fast" {
		model = "gemini-1.5-flash"
	}

	gReq := geminiReq{
		Contents:          contents,
		SystemInstruction: systemInstruction,
	}
	maxTokens := 4096
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTokens = *req.MaxTokens
	}
	if req.Temperature != nil || req.MaxTokens != nil {
		gReq.GenerationConfig = &struct {
			Temperature     *float64 `json:"temperature,omitempty"`
			MaxOutputTokens int      `json:"maxOutputTokens,omitempty"`
		}{
			Temperature:     req.Temperature,
			MaxOutputTokens: maxTokens,
		}
	}

	bodyBytes, err := json.Marshal(gReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal gemini request: %w", err)
	}

	url := fmt.Sprintf("%s/models/%s:streamGenerateContent?alt=sse", p.baseURL, model)
	if p.apiKey != "" {
		url += "&key=" + p.apiKey
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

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
		case http.StatusServiceUnavailable, http.StatusBadGateway:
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
			Message:    fmt.Sprintf("gemini returned status %d: %s", resp.StatusCode, msg),
			Kind:       kind,
			Retryable:  retryable,
		}
	}

	return newGeminiStream(resp.Body), nil
}

type geminiStream struct {
	reader io.ReadCloser
	scan   *bufio.Scanner
	done   bool
}

func newGeminiStream(reader io.ReadCloser) *geminiStream {
	return &geminiStream{
		reader: reader,
		scan:   bufio.NewScanner(reader),
	}
}

func (s *geminiStream) Close() error {
	return s.reader.Close()
}

func (s *geminiStream) Next() (provider.Event, error) {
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

		// Check usageMetadata
		if usageMeta, ok := raw["usageMetadata"].(map[string]any); ok {
			pTokens := 0
			cTokens := 0
			if pt, ok := usageMeta["promptTokenCount"].(float64); ok {
				pTokens = int(pt)
			}
			if ct, ok := usageMeta["candidatesTokenCount"].(float64); ok {
				cTokens = int(ct)
			}
			if pTokens > 0 || cTokens > 0 {
				return provider.Event{
					Type: provider.EventUsage,
					Usage: &openai.Usage{
						PromptTokens:     pTokens,
						CompletionTokens: cTokens,
						TotalTokens:      pTokens + cTokens,
					},
				}, nil
			}
		}

		// Check candidates
		if candidates, ok := raw["candidates"].([]any); ok && len(candidates) > 0 {
			if cand, ok := candidates[0].(map[string]any); ok {
				text := ""
				if content, ok := cand["content"].(map[string]any); ok {
					if parts, ok := content["parts"].([]any); ok {
						for _, p := range parts {
							if partMap, ok := p.(map[string]any); ok {
								if t, ok := partMap["text"].(string); ok {
									text += t
								}
							}
						}
					}
				}

				finishReason := ""
				if fr, ok := cand["finishReason"].(string); ok && fr != "" {
					switch fr {
					case "STOP":
						finishReason = "stop"
					case "MAX_TOKENS":
						finishReason = "length"
					case "SAFETY":
						finishReason = "content_filter"
					default:
						finishReason = strings.ToLower(fr)
					}
				}

				if finishReason != "" {
					return provider.Event{
						Type:         provider.EventFinish,
						DeltaContent: text,
						FinishReason: finishReason,
					}, nil
				}

				if text != "" {
					return provider.Event{
						Type:         provider.EventDelta,
						DeltaContent: text,
					}, nil
				}
			}
		}
	}

	if err := s.scan.Err(); err != nil {
		return provider.Event{}, err
	}

	s.done = true
	return provider.Event{}, io.EOF
}
