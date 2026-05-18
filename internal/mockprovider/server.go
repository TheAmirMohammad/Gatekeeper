package mockprovider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gin-gonic/gin"
)

// ChaosConfig sets global chaos behavior for testing.
type ChaosConfig struct {
	LatencyMs      int
	TTFTMs         int
	ErrorCode      int
	TruncateAfter  int
	StallMs        int
	MalformedChunk bool
}

// Server provides an OpenAI-compatible mock provider with configurable chaos knobs using Gin.
type Server struct {
	DefaultChaos ChaosConfig
	engine       *gin.Engine
}

// NewServer creates a new mock provider server powered by Gin.
func NewServer(chaos ChaosConfig) *Server {
	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	engine.Use(gin.Recovery())

	s := &Server{
		DefaultChaos: chaos,
		engine:       engine,
	}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.engine.POST("/v1/chat/completions", s.handleChatCompletions)
	s.engine.GET("/v1/models", s.handleModels)
	s.engine.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.engine.ServeHTTP(w, r)
}

func (s *Server) resolveChaos(c *gin.Context) ChaosConfig {
	ch := s.DefaultChaos
	if v := c.GetHeader("X-Chaos-Latency-Ms"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			ch.LatencyMs = n
		}
	}
	if v := c.GetHeader("X-Chaos-TTFT-Ms"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			ch.TTFTMs = n
		}
	}
	if v := c.GetHeader("X-Chaos-Error-Code"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			ch.ErrorCode = n
		}
	}
	if v := c.GetHeader("X-Chaos-Truncate-After"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			ch.TruncateAfter = n
		}
	}
	if v := c.GetHeader("X-Chaos-Stall-Ms"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			ch.StallMs = n
		}
	}
	if c.GetHeader("X-Chaos-Malformed-Chunk") == "true" {
		ch.MalformedChunk = true
	}
	return ch
}

func (s *Server) handleChatCompletions(c *gin.Context) {
	chaos := s.resolveChaos(c)

	if chaos.ErrorCode > 0 {
		if chaos.ErrorCode == 429 {
			c.Header("Retry-After", "2")
		}
		c.JSON(chaos.ErrorCode, openai.ErrorResponse{
			Error: openai.APIError{
				Message: fmt.Sprintf("Chaos injected error status %d", chaos.ErrorCode),
				Type:    "chaos_error",
			},
		})
		return
	}

	req, err := openai.DecodeRequest(c.Request, 0)
	if err != nil {
		c.JSON(http.StatusBadRequest, openai.ErrorResponse{
			Error: openai.APIError{
				Message: err.Error(),
				Type:    "invalid_request_error",
			},
		})
		return
	}

	if chaos.LatencyMs > 0 {
		time.Sleep(time.Duration(chaos.LatencyMs) * time.Millisecond)
	}

	lastPrompt := "Hello"
	if len(req.Messages) > 0 {
		lastPrompt = req.Messages[len(req.Messages)-1].Content
	}
	echoReply := fmt.Sprintf("Mock response to: %s", lastPrompt)
	tokens := strings.Split(echoReply, " ")

	now := time.Now().Unix()
	respID := fmt.Sprintf("chatcmpl-mock-%d", now)

	if !req.Stream {
		resp := openai.ChatCompletionResponse{
			ID:      respID,
			Object:  "chat.completion",
			Created: now,
			Model:   req.Model,
			Choices: []openai.Choice{
				{
					Index: 0,
					Message: openai.ChatMessage{
						Role:    "assistant",
						Content: echoReply,
					},
					FinishReason: "stop",
				},
			},
			Usage: &openai.Usage{
				PromptTokens:     len(strings.Split(lastPrompt, " ")),
				CompletionTokens: len(tokens),
				TotalTokens:      len(strings.Split(lastPrompt, " ")) + len(tokens),
			},
		}
		c.JSON(http.StatusOK, resp)
		return
	}

	// SSE Streaming via Gin response writer
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Transfer-Encoding", "chunked")
	c.Status(http.StatusOK)
	c.Writer.Flush()

	if chaos.TTFTMs > 0 {
		time.Sleep(time.Duration(chaos.TTFTMs) * time.Millisecond)
	}

	chunkCount := 0
	for i, token := range tokens {
		select {
		case <-c.Request.Context().Done():
			return
		default:
		}

		chunkCount++
		if chaos.TruncateAfter > 0 && chunkCount > chaos.TruncateAfter {
			return
		}
		if chaos.StallMs > 0 && i == len(tokens)/2 {
			time.Sleep(time.Duration(chaos.StallMs) * time.Millisecond)
		}
		if chaos.MalformedChunk && i == len(tokens)-1 {
			_, _ = fmt.Fprint(c.Writer, "data: {malformed json chunk...\n\n")
			c.Writer.Flush()
			return
		}

		space := " "
		if i == 0 {
			space = ""
		}
		chunk := openai.ChatCompletionChunk{
			ID:      respID,
			Object:  "chat.completion.chunk",
			Created: now,
			Model:   req.Model,
			Choices: []openai.ChunkChoice{
				{
					Index: 0,
					Delta: openai.ChunkDelta{
						Content: space + token,
					},
				},
			},
		}
		data, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(c.Writer, "data: %s\n\n", data)
		c.Writer.Flush()
	}

	// Final stop chunk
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
			PromptTokens:     len(strings.Split(lastPrompt, " ")),
			CompletionTokens: len(tokens),
			TotalTokens:      len(strings.Split(lastPrompt, " ")) + len(tokens),
		}
	}
	data, _ := json.Marshal(finalChunk)
	_, _ = fmt.Fprintf(c.Writer, "data: %s\n\n", data)
	_, _ = fmt.Fprint(c.Writer, "data: [DONE]\n\n")
	c.Writer.Flush()
}

func (s *Server) handleModels(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"object": "list",
		"data": []gin.H{
			{"id": "mock-echo", "object": "model", "owned_by": "mockprovider"},
			{"id": "fast", "object": "model", "owned_by": "gatekeeper"},
			{"id": "smart", "object": "model", "owned_by": "gatekeeper"},
		},
	})
}
