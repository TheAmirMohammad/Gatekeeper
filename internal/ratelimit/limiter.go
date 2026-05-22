package ratelimit

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/tokens"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// Result reports the rate limit decision.
type Result struct {
	Allowed            bool
	RemainingRequests  int
	RemainingTokens    int
	RetryAfterSeconds  int
	WorstCaseAllocated int
}

// Limiter manages rate limits.
type Limiter interface {
	Reserve(ctx context.Context, tenantID, keyID string, policy auth.Policy, req *openai.ChatCompletionRequest) (*Result, error)
	Settle(ctx context.Context, tenantID string, worstCaseTokens, actualTokens int) error
}

// RedisLimiter implements distributed token bucket rate limiting using Redis Lua.
type RedisLimiter struct {
	client *redis.Client
}

// NewRedisLimiter creates a Redis-backed rate limiter.
func NewRedisLimiter(client *redis.Client) *RedisLimiter {
	return &RedisLimiter{client: client}
}

// Lua script for request token bucket using Redis server time.
const tokenBucketScript = `
local key = KEYS[1]
local capacity = tonumber(ARGV[1])
local refill_rate = tonumber(ARGV[2]) -- tokens per second
local requested = tonumber(ARGV[3])

local time_res = redis.call('TIME')
local now = tonumber(time_res[1]) + (tonumber(time_res[2]) / 1000000)

local state = redis.call('HMGET', key, 'tokens', 'last_updated')
local tokens = tonumber(state[1])
local last_updated = tonumber(state[2])

if not tokens then
    tokens = capacity
    last_updated = now
else
    local elapsed = now - last_updated
    tokens = math.min(capacity, tokens + (elapsed * refill_rate))
    last_updated = now
end

if tokens >= requested then
    tokens = tokens - requested
    redis.call('HMSET', key, 'tokens', tokens, 'last_updated', last_updated)
    redis.call('EXPIRE', key, 120)
    return {1, math.floor(tokens), 0}
else
    local missing = requested - tokens
    local retry_after = math.ceil(missing / refill_rate)
    return {0, math.floor(tokens), retry_after}
end
`

// Lua script to settle/refund tokens after streaming finishes.
const refundTokensScript = `
local key = KEYS[1]
local refund = tonumber(ARGV[1])
local capacity = tonumber(ARGV[2])

local state = redis.call('HMGET', key, 'tokens', 'last_updated')
local tokens = tonumber(state[1])
if tokens then
    tokens = math.min(capacity, tokens + refund)
    redis.call('HSET', key, 'tokens', tokens)
end
return 1
`

func (r *RedisLimiter) Reserve(ctx context.Context, tenantID, keyID string, policy auth.Policy, req *openai.ChatCompletionRequest) (*Result, error) {
	reqKey := fmt.Sprintf("gk:rl:req:%s", tenantID)
	reqCapacity := policy.RequestsPerMin
	if reqCapacity <= 0 {
		reqCapacity = 120
	}
	reqRefill := float64(reqCapacity) / 60.0

	// 1. Check request rate limit
	res, err := r.client.Eval(ctx, tokenBucketScript, []string{reqKey}, reqCapacity, reqRefill, 1).Slice()
	if err != nil {
		return nil, fmt.Errorf("redis eval error on requests limit: %w", err)
	}

	allowedReq := res[0].(int64) == 1
	remainingReq := int(res[1].(int64))
	retryAfter := int(res[2].(int64))

	if !allowedReq {
		return &Result{
			Allowed:           false,
			RemainingRequests: remainingReq,
			RetryAfterSeconds: retryAfter,
		}, nil
	}

	// 2. Check token rate limit with worst-case reservation
	tokCapacity := policy.TokensPerMin
	if tokCapacity <= 0 {
		tokCapacity = 100000
	}
	tokRefill := float64(tokCapacity) / 60.0

	maxTokens := 4096
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTokens = *req.MaxTokens
	}
	worstCase := tokens.EstimateWorstCaseTokens(req.Model, req.Messages, maxTokens)

	tokKey := fmt.Sprintf("gk:rl:tok:%s", tenantID)
	tokRes, err := r.client.Eval(ctx, tokenBucketScript, []string{tokKey}, tokCapacity, tokRefill, worstCase).Slice()
	if err != nil {
		return nil, fmt.Errorf("redis eval error on token limit: %w", err)
	}

	allowedTok := tokRes[0].(int64) == 1
	remainingTok := int(tokRes[1].(int64))
	tokRetryAfter := int(tokRes[2].(int64))

	if !allowedTok {
		// Refund request token since token limit failed
		r.client.Eval(ctx, refundTokensScript, []string{reqKey}, 1, reqCapacity)
		return &Result{
			Allowed:            false,
			RemainingRequests:  remainingReq,
			RemainingTokens:    remainingTok,
			RetryAfterSeconds:  tokRetryAfter,
			WorstCaseAllocated: 0,
		}, nil
	}

	return &Result{
		Allowed:            true,
		RemainingRequests:  remainingReq,
		RemainingTokens:    remainingTok,
		RetryAfterSeconds:  0,
		WorstCaseAllocated: worstCase,
	}, nil
}

func (r *RedisLimiter) Settle(ctx context.Context, tenantID string, worstCaseTokens, actualTokens int) error {
	refund := worstCaseTokens - actualTokens
	if refund <= 0 {
		return nil
	}
	tokKey := fmt.Sprintf("gk:rl:tok:%s", tenantID)
	return r.client.Eval(ctx, refundTokensScript, []string{tokKey}, refund, 100000).Err()
}

// MemoryLimiter provides an in-memory token bucket implementation for unit tests and local dev.
type MemoryLimiter struct {
	mu           sync.Mutex
	reqTokens    map[string]float64
	tokTokens    map[string]float64
	lastUpdated  map[string]time.Time
}

func NewMemoryLimiter() *MemoryLimiter {
	return &MemoryLimiter{
		reqTokens:   make(map[string]float64),
		tokTokens:   make(map[string]float64),
		lastUpdated: make(map[string]time.Time),
	}
}

func (m *MemoryLimiter) Reserve(ctx context.Context, tenantID, keyID string, policy auth.Policy, req *openai.ChatCompletionRequest) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	reqCap := float64(policy.RequestsPerMin)
	if reqCap <= 0 {
		reqCap = 120
	}
	tokCap := float64(policy.TokensPerMin)
	if tokCap <= 0 {
		tokCap = 100000
	}

	// Refill requests
	lastReq, ok := m.lastUpdated[tenantID+"_req"]
	if !ok {
		m.reqTokens[tenantID] = reqCap
	} else {
		elapsed := now.Sub(lastReq).Seconds()
		m.reqTokens[tenantID] = min(reqCap, m.reqTokens[tenantID]+(elapsed*(reqCap/60.0)))
	}
	m.lastUpdated[tenantID+"_req"] = now

	if m.reqTokens[tenantID] < 1 {
		missing := 1 - m.reqTokens[tenantID]
		retryAfter := int((missing / (reqCap / 60.0)) + 1)
		return &Result{
			Allowed:           false,
			RemainingRequests: int(m.reqTokens[tenantID]),
			RetryAfterSeconds: retryAfter,
		}, nil
	}

	maxTokens := 4096
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTokens = *req.MaxTokens
	}
	worstCase := tokens.EstimateWorstCaseTokens(req.Model, req.Messages, maxTokens)

	// Refill tokens
	lastTok, ok := m.lastUpdated[tenantID+"_tok"]
	if !ok {
		m.tokTokens[tenantID] = tokCap
	} else {
		elapsed := now.Sub(lastTok).Seconds()
		m.tokTokens[tenantID] = min(tokCap, m.tokTokens[tenantID]+(elapsed*(tokCap/60.0)))
	}
	m.lastUpdated[tenantID+"_tok"] = now

	if m.tokTokens[tenantID] < float64(worstCase) {
		missing := float64(worstCase) - m.tokTokens[tenantID]
		retryAfter := int((missing / (tokCap / 60.0)) + 1)
		return &Result{
			Allowed:           false,
			RemainingRequests: int(m.reqTokens[tenantID]),
			RemainingTokens:   int(m.tokTokens[tenantID]),
			RetryAfterSeconds: retryAfter,
		}, nil
	}

	m.reqTokens[tenantID] -= 1
	m.tokTokens[tenantID] -= float64(worstCase)

	return &Result{
		Allowed:            true,
		RemainingRequests:  int(m.reqTokens[tenantID]),
		RemainingTokens:    int(m.tokTokens[tenantID]),
		RetryAfterSeconds:  0,
		WorstCaseAllocated: worstCase,
	}, nil
}

func (m *MemoryLimiter) Settle(ctx context.Context, tenantID string, worstCaseTokens, actualTokens int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	refund := worstCaseTokens - actualTokens
	if refund > 0 {
		m.tokTokens[tenantID] += float64(refund)
	}
	return nil
}

func min(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// Middleware creates the rate limiting Gin middleware.
func Middleware(limiter Limiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set("ratelimiter", limiter)
		c.Next()
	}
}

// AttachRateLimitHeaders sets standard rate limit headers on response.
func AttachRateLimitHeaders(c *gin.Context, policy auth.Policy, res *Result) {
	c.Header("X-RateLimit-Limit-Requests", strconv.Itoa(policy.RequestsPerMin))
	c.Header("X-RateLimit-Remaining-Requests", strconv.Itoa(res.RemainingRequests))
	c.Header("X-RateLimit-Limit-Tokens", strconv.Itoa(policy.TokensPerMin))
	c.Header("X-RateLimit-Remaining-Tokens", strconv.Itoa(res.RemainingTokens))
	if !res.Allowed && res.RetryAfterSeconds > 0 {
		c.Header("Retry-After", strconv.Itoa(res.RetryAfterSeconds))
	}
}
