package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/cache"
	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gatekeeper/gatekeeper/internal/tokens"
	"github.com/gin-gonic/gin"
)

// StreamRelayResult captures the complete outcome of relaying an SSE stream.
type StreamRelayResult struct {
	PromptTokens     int
	CompletionTokens int
	Estimated        bool
	Truncated        bool
	CollectedTokens  []string
	FullContent      string
	Err              error
}

// RelayStream streams normalized events to a Gin client via SSE.
func RelayStream(c *gin.Context, stream provider.Stream, req *openai.ChatCompletionRequest, providerName string) StreamRelayResult {
	defer stream.Close()

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Transfer-Encoding", "chunked")
	c.Header("X-Gatekeeper-Provider", providerName)
	c.Status(http.StatusOK)
	c.Writer.Flush()

	respID := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	now := time.Now().Unix()

	var collectedTokens []string
	var lastUsage *openai.Usage
	estimated := false
	truncated := false

	type streamResult struct {
		event provider.Event
		err   error
	}

	resultCh := make(chan streamResult)

	go func() {
		defer close(resultCh)
		for {
			ev, err := stream.Next()
			if err != nil {
				resultCh <- streamResult{err: err}
				return
			}
			resultCh <- streamResult{event: ev}
		}
	}()

	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	for {
		select {
		case <-c.Request.Context().Done():
			truncated = true
			pTokens, _ := tokens.CountMessagesTokens(req.Model, req.Messages)
			cTokens, _ := tokens.CountTextTokens(req.Model, strings.Join(collectedTokens, ""))
			return StreamRelayResult{
				PromptTokens:     pTokens,
				CompletionTokens: cTokens,
				Estimated:        true,
				Truncated:        true,
				CollectedTokens:  collectedTokens,
				FullContent:      strings.Join(collectedTokens, ""),
				Err:              c.Request.Context().Err(),
			}

		case <-heartbeatTicker.C:
			_, _ = fmt.Fprint(c.Writer, ": ping\n\n")
			c.Writer.Flush()

		case res, ok := <-resultCh:
			if !ok {
				goto FinishStream
			}
			if res.err != nil {
				if res.err == io.EOF {
					goto FinishStream
				}
				truncated = true
				emitMidstreamError(c.Writer, respID, now, req.Model, res.err)
				c.Writer.Flush()
				pTokens, _ := tokens.CountMessagesTokens(req.Model, req.Messages)
				cTokens, _ := tokens.CountTextTokens(req.Model, strings.Join(collectedTokens, ""))
				return StreamRelayResult{
					PromptTokens:     pTokens,
					CompletionTokens: cTokens,
					Estimated:        true,
					Truncated:        true,
					CollectedTokens:  collectedTokens,
					FullContent:      strings.Join(collectedTokens, ""),
					Err:              res.err,
				}
			}

			ev := res.event
			switch ev.Type {
			case provider.EventDelta:
				if ev.DeltaContent != "" {
					collectedTokens = append(collectedTokens, ev.DeltaContent)
					chunk := openai.ChatCompletionChunk{
						ID:      respID,
						Object:  "chat.completion.chunk",
						Created: now,
						Model:   req.Model,
						Choices: []openai.ChunkChoice{
							{
								Index: 0,
								Delta: openai.ChunkDelta{
									Content: ev.DeltaContent,
								},
							},
						},
					}
					emitJSONChunk(c.Writer, chunk)
					c.Writer.Flush()
				}

			case provider.EventUsage:
				if ev.Usage != nil {
					lastUsage = ev.Usage
				}

			case provider.EventFinish:
				finishReason := ev.FinishReason
				if finishReason == "" {
					finishReason = "stop"
				}
				chunk := openai.ChatCompletionChunk{
					ID:      respID,
					Object:  "chat.completion.chunk",
					Created: now,
					Model:   req.Model,
					Choices: []openai.ChunkChoice{
						{
							Index:        0,
							FinishReason: &finishReason,
						},
					},
				}
				emitJSONChunk(c.Writer, chunk)
				c.Writer.Flush()

			case provider.EventError:
				truncated = true
				emitMidstreamError(c.Writer, respID, now, req.Model, ev.Error)
				c.Writer.Flush()
				pTokens, _ := tokens.CountMessagesTokens(req.Model, req.Messages)
				cTokens, _ := tokens.CountTextTokens(req.Model, strings.Join(collectedTokens, ""))
				return StreamRelayResult{
					PromptTokens:     pTokens,
					CompletionTokens: cTokens,
					Estimated:        true,
					Truncated:        true,
					CollectedTokens:  collectedTokens,
					FullContent:      strings.Join(collectedTokens, ""),
					Err:              ev.Error,
				}
			}
		}
	}

FinishStream:
	promptTokens := 0
	completionTokens := 0
	if lastUsage != nil {
		promptTokens = lastUsage.PromptTokens
		completionTokens = lastUsage.CompletionTokens
		estimated = false
	} else {
		promptTokens, _ = tokens.CountMessagesTokens(req.Model, req.Messages)
		completionTokens, _ = tokens.CountTextTokens(req.Model, strings.Join(collectedTokens, ""))
		estimated = true
	}

	if req.StreamOptions != nil && req.StreamOptions.IncludeUsage {
		usageChunk := openai.ChatCompletionChunk{
			ID:      respID,
			Object:  "chat.completion.chunk",
			Created: now,
			Model:   req.Model,
			Choices: []openai.ChunkChoice{},
			Usage: &openai.Usage{
				PromptTokens:     promptTokens,
				CompletionTokens: completionTokens,
				TotalTokens:      promptTokens + completionTokens,
			},
		}
		emitJSONChunk(c.Writer, usageChunk)
	}

	_, _ = fmt.Fprint(c.Writer, "data: [DONE]\n\n")
	c.Writer.Flush()

	return StreamRelayResult{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		Estimated:        estimated,
		Truncated:        truncated,
		CollectedTokens:  collectedTokens,
		FullContent:      strings.Join(collectedTokens, ""),
		Err:              nil,
	}
}

// ReplayCachedStream replays pre-cached SSE chunks directly to the client.
func ReplayCachedStream(c *gin.Context, entry *cache.Entry, req *openai.ChatCompletionRequest) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Transfer-Encoding", "chunked")
	c.Header("X-Gatekeeper-Provider", "cache")
	c.Header("X-Gatekeeper-Cache", "hit")
	c.Status(http.StatusOK)
	c.Writer.Flush()

	respID := fmt.Sprintf("chatcmpl-cached-%d", time.Now().UnixNano())
	now := time.Now().Unix()

	for _, chunkText := range entry.Chunks {
		chunk := openai.ChatCompletionChunk{
			ID:      respID,
			Object:  "chat.completion.chunk",
			Created: now,
			Model:   req.Model,
			Choices: []openai.ChunkChoice{
				{
					Index: 0,
					Delta: openai.ChunkDelta{
						Content: chunkText,
					},
				},
			},
		}
		emitJSONChunk(c.Writer, chunk)
		c.Writer.Flush()
	}

	stopReason := "stop"
	finalChunk := openai.ChatCompletionChunk{
		ID:      respID,
		Object:  "chat.completion.chunk",
		Created: now,
		Model:   req.Model,
		Choices: []openai.ChunkChoice{
			{
				Index:        0,
				FinishReason: &stopReason,
			},
		},
	}
	if req.StreamOptions != nil && req.StreamOptions.IncludeUsage {
		finalChunk.Usage = &openai.Usage{
			PromptTokens:     entry.InputTokens,
			CompletionTokens: entry.OutputTokens,
			TotalTokens:      entry.InputTokens + entry.OutputTokens,
		}
	}
	emitJSONChunk(c.Writer, finalChunk)
	_, _ = fmt.Fprint(c.Writer, "data: [DONE]\n\n")
	c.Writer.Flush()
}

func emitJSONChunk(w io.Writer, val any) {
	data, err := json.Marshal(val)
	if err == nil {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	}
}

func emitMidstreamError(w io.Writer, id string, created int64, model string, err error) {
	errReason := "error"
	chunk := openai.ChatCompletionChunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: []openai.ChunkChoice{
			{
				Index:        0,
				FinishReason: &errReason,
			},
		},
	}
	emitJSONChunk(w, chunk)
	_, _ = fmt.Fprintf(w, "data: {\"error\":{\"message\":%q,\"type\":\"midstream_error\"}}\n\n", err.Error())
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}
