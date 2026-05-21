package auth

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// AuthContext holds resolved authentication information.
type AuthContext struct {
	Tenant    *Tenant
	Key       *APIKey
	ExpiresAt time.Time
}

// Cache provides thread-safe in-process caching of resolved API keys with TTL.
type Cache struct {
	mu    sync.RWMutex
	items map[string]*AuthContext
	ttl   time.Duration
}

// NewCache creates an auth cache with the specified TTL.
func NewCache(ttl time.Duration) *Cache {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	c := &Cache{
		items: make(map[string]*AuthContext),
		ttl:   ttl,
	}
	// Background cleanup of expired entries
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		for range ticker.C {
			c.cleanup()
		}
	}()
	return c
}

func (c *Cache) Get(rawKey string) (*AuthContext, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.items[rawKey]
	if !ok || time.Now().After(entry.ExpiresAt) {
		return nil, false
	}
	return entry, true
}

func (c *Cache) Set(rawKey string, ctx *AuthContext) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx.ExpiresAt = time.Now().Add(c.ttl)
	c.items[rawKey] = ctx
}

func (c *Cache) InvalidateKey(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.items {
		if v.Key != nil && v.Key.Prefix == prefix {
			delete(c.items, k)
		}
	}
}

func (c *Cache) InvalidateTenant(tenantID uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.items {
		if v.Tenant != nil && v.Tenant.ID == tenantID {
			delete(c.items, k)
		}
	}
}

func (c *Cache) InvalidateAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = make(map[string]*AuthContext)
}

func (c *Cache) cleanup() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, v := range c.items {
		if now.After(v.ExpiresAt) {
			delete(c.items, k)
		}
	}
}

// Middleware creates Gin authentication middleware.
func Middleware(repo Repository, cache *Cache) gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
			renderAuthError(c, http.StatusUnauthorized, "missing or malformed Authorization header", "missing_auth")
			c.Abort()
			return
		}

		rawKey := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		if rawKey == "" {
			renderAuthError(c, http.StatusUnauthorized, "empty API key", "invalid_api_key")
			c.Abort()
			return
		}

		// Check cache
		if cache != nil {
			if authCtx, hit := cache.Get(rawKey); hit {
				attachContext(c, authCtx)
				c.Next()
				return
			}
		}

		// Parse key prefix
		// Format: gk_<prefix>_<random>
		parts := strings.Split(rawKey, "_")
		if len(parts) < 3 || parts[0] != "gk" {
			renderAuthError(c, http.StatusUnauthorized, "invalid api key format", "invalid_api_key")
			c.Abort()
			return
		}

		prefix := parts[1]
		keys, err := repo.FindKeysByPrefix(c.Request.Context(), prefix)
		if err != nil {
			renderAuthError(c, http.StatusInternalServerError, "failed to query api keys", "internal_error")
			c.Abort()
			return
		}

		var matchedKey *APIKey
		for _, k := range keys {
			if VerifyKey(rawKey, k.KeyHash) {
				matchedKey = k
				break
			}
		}

		if matchedKey == nil {
			renderAuthError(c, http.StatusUnauthorized, "invalid api key", "invalid_api_key")
			c.Abort()
			return
		}

		if matchedKey.RevokedAt != nil {
			renderAuthError(c, http.StatusUnauthorized, "api key has been revoked", "key_revoked")
			c.Abort()
			return
		}

		tenant, err := repo.GetTenant(c.Request.Context(), matchedKey.TenantID)
		if err != nil {
			renderAuthError(c, http.StatusUnauthorized, "tenant not found or disabled", "tenant_disabled")
			c.Abort()
			return
		}

		if tenant.Status != "active" {
			renderAuthError(c, http.StatusForbidden, "tenant account is suspended", "tenant_suspended")
			c.Abort()
			return
		}

		authCtx := &AuthContext{
			Tenant: tenant,
			Key:    matchedKey,
		}

		if cache != nil {
			cache.Set(rawKey, authCtx)
		}

		attachContext(c, authCtx)
		c.Next()
	}
}

func attachContext(c *gin.Context, authCtx *AuthContext) {
	c.Set("tenant", authCtx.Tenant)
	c.Set("tenant_id", authCtx.Tenant.ID)
	c.Set("api_key", authCtx.Key)
	c.Set("policy", authCtx.Tenant.Policy)
	c.Header("X-Gatekeeper-Tenant", authCtx.Tenant.Name)
}

func renderAuthError(c *gin.Context, status int, msg, code string) {
	c.JSON(status, gin.H{
		"error": gin.H{
			"message": msg,
			"type":    "authentication_error",
			"code":    code,
		},
	})
}
