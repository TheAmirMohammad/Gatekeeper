package breaker

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// State represents circuit breaker state.
type State string

const (
	StateClosed   State = "closed"
	StateOpen     State = "open"
	StateHalfOpen State = "half_open"
)

// CircuitBreaker manages fault tolerance per provider and model.
type CircuitBreaker interface {
	Allow(ctx context.Context, provider, model string) bool
	RecordSuccess(ctx context.Context, provider, model string)
	RecordFailure(ctx context.Context, provider, model string)
	GetState(ctx context.Context, provider, model string) State
}

// MemoryBreaker provides in-memory circuit breaker implementation.
type MemoryBreaker struct {
	mu            sync.RWMutex
	failures      map[string]int
	successes     map[string]int
	states        map[string]State
	lastFailed    map[string]time.Time
	threshold     int
	cooldown      time.Duration
}

func NewMemoryBreaker(threshold int, cooldown time.Duration) *MemoryBreaker {
	if threshold <= 0 {
		threshold = 3
	}
	if cooldown <= 0 {
		cooldown = 15 * time.Second
	}
	return &MemoryBreaker{
		failures:   make(map[string]int),
		successes:  make(map[string]int),
		states:     make(map[string]State),
		lastFailed: make(map[string]time.Time),
		threshold:  threshold,
		cooldown:   cooldown,
	}
}

func targetKey(provider, model string) string {
	return provider + ":" + model
}

func (m *MemoryBreaker) Allow(ctx context.Context, provider, model string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	k := targetKey(provider, model)
	st, ok := m.states[k]
	if !ok || st == StateClosed {
		return true
	}

	if st == StateOpen {
		// Check if cooldown elapsed -> transition to half_open
		if time.Since(m.lastFailed[k]) > m.cooldown {
			m.states[k] = StateHalfOpen
			return true // single probe allowed
		}
		return false
	}

	// In half_open, allow probe
	return true
}

func (m *MemoryBreaker) RecordSuccess(ctx context.Context, provider, model string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	k := targetKey(provider, model)
	m.failures[k] = 0
	m.states[k] = StateClosed
}

func (m *MemoryBreaker) RecordFailure(ctx context.Context, provider, model string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	k := targetKey(provider, model)
	m.failures[k]++
	m.lastFailed[k] = time.Now()

	if m.states[k] == StateHalfOpen || m.failures[k] >= m.threshold {
		m.states[k] = StateOpen
	}
}

func (m *MemoryBreaker) GetState(ctx context.Context, provider, model string) State {
	m.mu.RLock()
	defer m.mu.RUnlock()

	k := targetKey(provider, model)
	st, ok := m.states[k]
	if !ok {
		return StateClosed
	}
	if st == StateOpen && time.Since(m.lastFailed[k]) > m.cooldown {
		return StateHalfOpen
	}
	return st
}

// RedisBreaker implements distributed circuit breaker across instances using Redis.
type RedisBreaker struct {
	client    *redis.Client
	threshold int
	cooldown  time.Duration
}

func NewRedisBreaker(client *redis.Client, threshold int, cooldown time.Duration) *RedisBreaker {
	if threshold <= 0 {
		threshold = 3
	}
	if cooldown <= 0 {
		cooldown = 15 * time.Second
	}
	return &RedisBreaker{
		client:    client,
		threshold: threshold,
		cooldown:  cooldown,
	}
}

func (r *RedisBreaker) Allow(ctx context.Context, provider, model string) bool {
	st := r.GetState(ctx, provider, model)
	if st == StateClosed {
		return true
	}
	if st == StateHalfOpen {
		// Try to acquire single probe lock via SET NX PX
		probeKey := fmt.Sprintf("gk:breaker:probe:%s:%s", provider, model)
		acquired, _ := r.client.SetNX(ctx, probeKey, "1", 5*time.Second).Result()
		return acquired
	}
	return false
}

func (r *RedisBreaker) RecordSuccess(ctx context.Context, provider, model string) {
	stateKey := fmt.Sprintf("gk:breaker:%s:%s", provider, model)
	failKey := fmt.Sprintf("gk:breaker:fail:%s:%s", provider, model)
	pipe := r.client.Pipeline()
	pipe.Set(ctx, stateKey, string(StateClosed), 0)
	pipe.Del(ctx, failKey)
	_, _ = pipe.Exec(ctx)
}

func (r *RedisBreaker) RecordFailure(ctx context.Context, provider, model string) {
	stateKey := fmt.Sprintf("gk:breaker:%s:%s", provider, model)
	failKey := fmt.Sprintf("gk:breaker:fail:%s:%s", provider, model)

	fails, _ := r.client.Incr(ctx, failKey).Result()
	if int(fails) >= r.threshold {
		r.client.Set(ctx, stateKey, string(StateOpen), r.cooldown)
	}
}

func (r *RedisBreaker) GetState(ctx context.Context, provider, model string) State {
	stateKey := fmt.Sprintf("gk:breaker:%s:%s", provider, model)
	val, err := r.client.Get(ctx, stateKey).Result()
	if err == redis.Nil {
		return StateClosed
	}
	if val == string(StateOpen) {
		ttl, _ := r.client.TTL(ctx, stateKey).Result()
		if ttl <= 0 {
			return StateHalfOpen
		}
		return StateOpen
	}
	return State(val)
}
