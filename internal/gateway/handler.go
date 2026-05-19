package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gin-gonic/gin"
)

// Config configures the gateway server.
type Config struct {
	MaxBodyBytes int64
}

// Server is the core HTTP gateway server powered by Gin.
type Server struct {
	cfg       Config
	engine    *gin.Engine
	providers map[string]provider.Provider
	defaultP  provider.Provider
}

// NewServer initializes the Gin gateway server.
func NewServer(cfg Config, providers map[string]provider.Provider, defaultProvider provider.Provider) *Server {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 2 << 20 // 2MB
	}

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	engine.Use(gin.Recovery())

	s := &Server{
		cfg:       cfg,
		engine:    engine,
		providers: providers,
		defaultP:  defaultProvider,
	}

	s.setupRoutes()
	return s
}

// Handler returns the underlying http.Handler (for tests or standard http.Server).
func (s *Server) Handler() http.Handler {
	return s.engine
}

// Engine returns the Gin engine for middleware attachment.
func (s *Server) Engine() *gin.Engine {
	return s.engine
}

func (s *Server) setupRoutes() {
	s.engine.GET("/healthz", s.handleHealthz)
	s.engine.GET("/readyz", s.handleReadyz)
	s.engine.GET("/v1/models", s.handleModels)
	s.engine.POST("/v1/chat/completions", s.handleChatCompletions)
}

func (s *Server) handleHealthz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (s *Server) handleReadyz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ready"})
}

func (s *Server) handleModels(c *gin.Context) {
	data := []gin.H{
		{"id": "fast", "object": "model", "owned_by": "gatekeeper"},
		{"id": "smart", "object": "model", "owned_by": "gatekeeper"},
		{"id": "local", "object": "model", "owned_by": "gatekeeper"},
		{"id": "mock-echo", "object": "model", "owned_by": "mockprovider"},
	}
	c.JSON(http.StatusOK, gin.H{
		"object": "list",
		"data":   data,
	})
}

func (s *Server) handleChatCompletions(c *gin.Context) {
	// Strict request body size limit
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.cfg.MaxBodyBytes)

	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			s.renderError(c, http.StatusRequestEntityTooLarge, "request body exceeds maximum allowed size", "request_too_large")
			return
		}
		s.renderError(c, http.StatusBadRequest, "failed to read request body: "+err.Error(), "invalid_request")
		return
	}

	var req openai.ChatCompletionRequest
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		s.renderError(c, http.StatusBadRequest, "invalid json body: "+err.Error(), "invalid_request")
		return
	}

	if len(req.Messages) == 0 {
		s.renderError(c, http.StatusBadRequest, "messages array must not be empty", "invalid_request")
		return
	}

	// Resolve provider
	p := s.defaultP
	if target, ok := s.providers[req.Model]; ok {
		p = target
	}
	if p == nil {
		s.renderError(c, http.StatusBadGateway, "no provider configured for model "+req.Model, "provider_not_found")
		return
	}

	if req.Stream {
		stream, err := p.ChatStream(c.Request.Context(), &req)
		if err != nil {
			s.handleProviderError(c, err)
			return
		}
		_, _, _, _, _ = RelayStream(c, stream, &req, p.Name())
		return
	}

	// Non-streaming pass-through
	resp, err := p.Chat(c.Request.Context(), &req)
	if err != nil {
		s.handleProviderError(c, err)
		return
	}

	c.Header("X-Gatekeeper-Provider", p.Name())
	c.JSON(http.StatusOK, resp)
}

func (s *Server) handleProviderError(c *gin.Context, err error) {
	var normErr *provider.NormalizedError
	if errors.As(err, &normErr) {
		status := normErr.StatusCode
		if status == 0 {
			status = http.StatusBadGateway
		}
		s.renderError(c, status, normErr.Message, string(normErr.Kind))
		return
	}
	s.renderError(c, http.StatusBadGateway, err.Error(), "upstream_error")
}

func (s *Server) renderError(c *gin.Context, status int, msg, code string) {
	c.JSON(status, gin.H{
		"error": gin.H{
			"message": msg,
			"type":    "gatekeeper_error",
			"code":    code,
		},
	})
}
