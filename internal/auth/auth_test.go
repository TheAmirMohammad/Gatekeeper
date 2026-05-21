package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func setupTestAuth(t *testing.T) (*MemoryRepository, *Cache, *Tenant, string, *APIKey) {
	repo := NewMemoryRepository()
	cache := NewCache(10 * time.Second)

	tenantID := uuid.New()
	tenant := &Tenant{
		ID:        tenantID,
		Name:      "Acme Corp",
		Status:    "active",
		CreatedAt: time.Now(),
		Policy:    DefaultPolicy(),
	}
	if err := repo.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatalf("failed to create tenant: %v", err)
	}

	rawKey, prefix, hash, err := GenerateAPIKey("prod")
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}

	apiKey := &APIKey{
		ID:        uuid.New(),
		TenantID:  tenantID,
		Prefix:    prefix,
		KeyHash:   hash,
		Label:     "production-key",
		CreatedAt: time.Now(),
	}
	if err := repo.CreateAPIKey(context.Background(), apiKey); err != nil {
		t.Fatalf("failed to create api key: %v", err)
	}

	return repo, cache, tenant, rawKey, apiKey
}

func TestAuthMiddlewareValidKey(t *testing.T) {
	repo, cache, tenant, rawKey, _ := setupTestAuth(t)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Middleware(repo, cache))
	r.GET("/protected", func(c *gin.Context) {
		ctxTenant := c.MustGet("tenant").(*Tenant)
		c.JSON(http.StatusOK, gin.H{"tenant_id": ctxTenant.ID.String()})
	})

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+rawKey)
	w := httptest.NewRecorder()

	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Gatekeeper-Tenant") != tenant.Name {
		t.Fatalf("expected X-Gatekeeper-Tenant %q, got %q", tenant.Name, w.Header().Get("X-Gatekeeper-Tenant"))
	}
}

func TestAuthMiddlewareInvalidKey(t *testing.T) {
	repo, cache, _, _, _ := setupTestAuth(t)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Middleware(repo, cache))
	r.GET("/protected", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	// Invalid format
	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer invalid-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", w.Code)
	}

	// Unknown key
	req2 := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req2.Header.Set("Authorization", "Bearer gk_prod_randomnonexistentkey123456789")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", w2.Code)
	}
}

func TestAuthMiddlewareRevokedKey(t *testing.T) {
	repo, cache, _, rawKey, apiKey := setupTestAuth(t)

	// Revoke key
	if err := repo.RevokeAPIKey(context.Background(), apiKey.ID); err != nil {
		t.Fatalf("failed to revoke key: %v", err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Middleware(repo, cache))
	r.GET("/protected", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+rawKey)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", w.Code)
	}
}

func TestAuthCacheAndInvalidation(t *testing.T) {
	repo, cache, tenant, rawKey, _ := setupTestAuth(t)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Middleware(repo, cache))
	r.GET("/protected", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	// First request populates cache
	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+rawKey)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	// Verify cached
	if _, hit := cache.Get(rawKey); !hit {
		t.Fatalf("expected key to be in cache")
	}

	// Invalidate tenant
	cache.InvalidateTenant(tenant.ID)
	if _, hit := cache.Get(rawKey); hit {
		t.Fatalf("expected key to be evicted from cache after tenant invalidation")
	}
}
