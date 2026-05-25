package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/accounting"
	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/breaker"
	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Server handles the administrative REST API.
type Server struct {
	adminToken string
	repo       auth.Repository
	ledger     accounting.Ledger
	breaker    breaker.CircuitBreaker
	providers  map[string]provider.Provider
}

// NewServer initializes the admin API controller.
func NewServer(adminToken string, repo auth.Repository, ledger accounting.Ledger, cb breaker.CircuitBreaker, providers map[string]provider.Provider) *Server {
	return &Server{
		adminToken: adminToken,
		repo:       repo,
		ledger:     ledger,
		breaker:    cb,
		providers:  providers,
	}
}

// RegisterRoutes mounts admin routes on a Gin router group or engine.
func (s *Server) RegisterRoutes(r *gin.RouterGroup) {
	r.Use(s.authMiddleware())
	r.POST("/tenants", s.handleCreateTenant)
	r.PUT("/tenants/:id/policy", s.handleUpdatePolicy)
	r.POST("/tenants/:id/keys", s.handleCreateKey)
	r.DELETE("/keys/:id", s.handleRevokeKey)
	r.GET("/providers", s.handleGetProviders)
	r.GET("/usage", s.handleGetUsage)
	r.GET("/stats", s.handleGetStats)
}

func (s *Server) authMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.adminToken == "" {
			c.Next()
			return
		}
		authHeader := c.GetHeader("Authorization")
		if !strings.HasPrefix(authHeader, "Bearer ") {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "admin authorization required"})
			c.Abort()
			return
		}
		token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		if token != s.adminToken {
			c.JSON(http.StatusForbidden, gin.H{"error": "invalid admin token"})
			c.Abort()
			return
		}
		c.Next()
	}
}

type createTenantReq struct {
	Name   string       `json:"name" binding:"required"`
	Policy *auth.Policy `json:"policy"`
}

func (s *Server) handleCreateTenant(c *gin.Context) {
	var req createTenantReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	policy := auth.DefaultPolicy()
	if req.Policy != nil {
		policy = *req.Policy
	}

	tenant := &auth.Tenant{
		ID:        uuid.New(),
		Name:      req.Name,
		Status:    "active",
		CreatedAt: time.Now(),
		Policy:    policy,
	}

	if err := s.repo.CreateTenant(c.Request.Context(), tenant); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusCreated, tenant)
}

func (s *Server) handleUpdatePolicy(c *gin.Context) {
	idStr := c.Param("id")
	tenantID, err := uuid.Parse(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid tenant id"})
		return
	}

	var policy auth.Policy
	if err := c.ShouldBindJSON(&policy); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := s.repo.UpdatePolicy(c.Request.Context(), tenantID, policy); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "updated", "policy": policy})
}

type createKeyReq struct {
	Prefix string `json:"prefix"`
	Label  string `json:"label"`
}

func (s *Server) handleCreateKey(c *gin.Context) {
	idStr := c.Param("id")
	tenantID, err := uuid.Parse(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid tenant id"})
		return
	}

	var req createKeyReq
	_ = c.ShouldBindJSON(&req)

	fullKey, prefix, hash, err := auth.GenerateAPIKey(req.Prefix)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	label := req.Label
	if label == "" {
		label = "Default Key"
	}

	apiKey := &auth.APIKey{
		ID:        uuid.New(),
		TenantID:  tenantID,
		Prefix:    prefix,
		KeyHash:   hash,
		Label:     label,
		CreatedAt: time.Now(),
	}

	if err := s.repo.CreateAPIKey(c.Request.Context(), apiKey); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":         apiKey.ID,
		"tenant_id":  apiKey.TenantID,
		"prefix":     apiKey.Prefix,
		"label":      apiKey.Label,
		"created_at": apiKey.CreatedAt,
		"api_key":    fullKey, // Only returned once at creation!
	})
}

func (s *Server) handleRevokeKey(c *gin.Context) {
	idStr := c.Param("id")
	keyID, err := uuid.Parse(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid key id"})
		return
	}

	if err := s.repo.RevokeAPIKey(c.Request.Context(), keyID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "revoked"})
}

func (s *Server) handleGetProviders(c *gin.Context) {
	type providerStatus struct {
		Name         string        `json:"name"`
		BreakerState breaker.State `json:"breaker_state"`
		Healthy      bool          `json:"healthy"`
	}

	var statuses []providerStatus
	for name := range s.providers {
		st := breaker.StateClosed
		if s.breaker != nil {
			st = s.breaker.GetState(c.Request.Context(), name, "default")
		}
		statuses = append(statuses, providerStatus{
			Name:         name,
			BreakerState: st,
			Healthy:      st != breaker.StateOpen,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"providers": statuses,
	})
}

func (s *Server) handleGetUsage(c *gin.Context) {
	tenantIDStr := c.Query("tenant_id")
	var tenantID uuid.UUID
	if tenantIDStr != "" {
		tenantID, _ = uuid.Parse(tenantIDStr)
	}

	events := s.ledger.GetEvents(tenantID)
	totalReqs := len(events)
	totalTokens := 0
	var totalCostMicros int64

	for _, ev := range events {
		totalTokens += ev.InputTokens + ev.OutputTokens
		totalCostMicros += ev.CostMicros
	}

	c.JSON(http.StatusOK, gin.H{
		"total_requests":    totalReqs,
		"total_tokens":      totalTokens,
		"total_cost_micros": totalCostMicros,
		"total_cost_usd":    float64(totalCostMicros) / 1_000_000.0,
		"events":            events,
	})
}

func (s *Server) handleGetStats(c *gin.Context) {
	events := s.ledger.GetEvents(uuid.Nil)
	totalReqs := len(events)
	cacheHits := 0
	totalTokens := 0
	var totalCostMicros int64

	for _, ev := range events {
		if ev.CacheHit {
			cacheHits++
		}
		totalTokens += ev.InputTokens + ev.OutputTokens
		totalCostMicros += ev.CostMicros
	}

	hitRate := 0.0
	if totalReqs > 0 {
		hitRate = float64(cacheHits) / float64(totalReqs) * 100.0
	}

	c.JSON(http.StatusOK, gin.H{
		"total_requests":    totalReqs,
		"total_tokens":      totalTokens,
		"total_cost_micros": totalCostMicros,
		"total_cost_usd":    float64(totalCostMicros) / 1_000_000.0,
		"cache_hits":        cacheHits,
		"cache_hit_rate":    hitRate,
		"active_providers":  len(s.providers),
	})
}
