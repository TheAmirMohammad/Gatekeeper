package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/redis/go-redis/v9"
)

// Entry stores cached response and chunk events for fast streaming replay.
type Entry struct {
	Response     *openai.ChatCompletionResponse `json:"response"`
	Chunks       []string                       `json:"chunks"`
	InputTokens  int                            `json:"input_tokens"`
	OutputTokens int                            `json:"output_tokens"`
	CreatedAt    time.Time                      `json:"created_at"`
}

// Cache manages opt-in exact-match response caching.
type Cache interface {
	Get(ctx context.Context, key string) (*Entry, bool)
	Set(ctx context.Context, key string, entry *Entry, ttl time.Duration) error
}

// ComputeKey computes tenant-isolated SHA-256 cache key when opt-in conditions are met.
// Returns (key, shouldCache).
func ComputeKey(tenantID string, policy auth.Policy, cacheHeader string, target string, req *openai.ChatCompletionRequest) (string, bool) {
	// Rule 1: Tenant policy must allow cache
	if !policy.CacheAllowed {
		return "", false
	}

	// Rule 2: Request header must opt-in
	if !strings.EqualFold(cacheHeader, "on") && !strings.EqualFold(cacheHeader, "true") {
		return "", false
	}

	// Rule 3: Deterministic temperature (must be 0 or nil)
	if req.Temperature != nil && *req.Temperature != 0.0 {
		return "", false
	}

	// Rule 4: No tools with side effects
	if len(req.Tools) > 0 {
		return "", false
	}

	// Canonical payload
	type canonicalReq struct {
		TenantID string               `json:"tenant_id"`
		Target   string               `json:"target"`
		Messages []openai.ChatMessage `json:"messages"`
		Model    string               `json:"model"`
	}

	payload := canonicalReq{
		TenantID: tenantID,
		Target:   target,
		Messages: req.Messages,
		Model:    req.Model,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return "", false
	}

	h := sha256.Sum256(data)
	return fmt.Sprintf("gk:cache:%s:%s", tenantID, hex.EncodeToString(h[:])), true
}

// MemoryCache provides in-memory caching.
type MemoryCache struct {
	mu      sync.RWMutex
	entries map[string]cacheItem
}

type cacheItem struct {
	entry     *Entry
	expiresAt time.Time
}

func NewMemoryCache() *MemoryCache {
	return &MemoryCache{
		entries: make(map[string]cacheItem),
	}
}

func (m *MemoryCache) Get(ctx context.Context, key string) (*Entry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	item, ok := m.entries[key]
	if !ok || time.Now().After(item.expiresAt) {
		return nil, false
	}
	return item.entry, true
}

func (m *MemoryCache) Set(ctx context.Context, key string, entry *Entry, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	m.entries[key] = cacheItem{
		entry:     entry,
		expiresAt: time.Now().Add(ttl),
	}
	return nil
}

// RedisCache provides distributed caching on Redis.
type RedisCache struct {
	client *redis.Client
}

func NewRedisCache(client *redis.Client) *RedisCache {
	return &RedisCache{client: client}
}

func (r *RedisCache) Get(ctx context.Context, key string) (*Entry, bool) {
	data, err := r.client.Get(ctx, key).Bytes()
	if err != nil {
		return nil, false
	}
	var entry Entry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, false
	}
	return &entry, true
}

func (r *RedisCache) Set(ctx context.Context, key string, entry *Entry, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return r.client.Set(ctx, key, data, ttl).Err()
}
