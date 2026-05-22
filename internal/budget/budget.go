package budget

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// Result reports budget check decision.
type Result struct {
	Allowed        bool
	RemainingMicros int64
	CurrentSpent   int64
	ReservedMicros int64
}

// Manager defines the monthly budget interface.
type Manager interface {
	Reserve(ctx context.Context, tenantID string, budgetMicros, worstCaseCostMicros int64) (*Result, error)
	Settle(ctx context.Context, tenantID string, worstCaseCostMicros, actualCostMicros int64) error
	GetStatus(ctx context.Context, tenantID string) (spent int64, reserved int64, err error)
}

// RedisManager manages distributed monthly budgets in Redis with atomic Lua scripts.
type RedisManager struct {
	client *redis.Client
}

func NewRedisManager(client *redis.Client) *RedisManager {
	return &RedisManager{client: client}
}

// Lua script to atomically reserve budget.
const reserveBudgetScript = `
local key = KEYS[1]
local budget = tonumber(ARGV[1])
local worst_case = tonumber(ARGV[2])

local spent = tonumber(redis.call('HGET', key, 'spent') or 0)
local reserved = tonumber(redis.call('HGET', key, 'reserved') or 0)

if (spent + reserved + worst_case) <= budget then
    reserved = reserved + worst_case
    redis.call('HSET', key, 'reserved', reserved)
    redis.call('EXPIRE', key, 86400 * 35) -- Keep for ~month
    local remaining = budget - (spent + reserved)
    return {1, remaining, spent, reserved}
else
    local remaining = math.max(0, budget - (spent + reserved))
    return {0, remaining, spent, reserved}
end
`

// Lua script to settle actual cost and release reservation.
const settleBudgetScript = `
local key = KEYS[1]
local worst_case = tonumber(ARGV[1])
local actual_cost = tonumber(ARGV[2])

local spent = tonumber(redis.call('HGET', key, 'spent') or 0)
local reserved = tonumber(redis.call('HGET', key, 'reserved') or 0)

reserved = math.max(0, reserved - worst_case)
spent = spent + actual_cost

redis.call('HMSET', key, 'spent', spent, 'reserved', reserved)
return 1
`

func currentMonthKey(tenantID string) string {
	now := time.Now().UTC()
	return fmt.Sprintf("gk:budget:%s:%s", tenantID, now.Format("2006-01"))
}

func (m *RedisManager) Reserve(ctx context.Context, tenantID string, budgetMicros, worstCaseCostMicros int64) (*Result, error) {
	key := currentMonthKey(tenantID)
	res, err := m.client.Eval(ctx, reserveBudgetScript, []string{key}, budgetMicros, worstCaseCostMicros).Slice()
	if err != nil {
		return nil, fmt.Errorf("redis budget reserve failed: %w", err)
	}

	allowed := res[0].(int64) == 1
	remaining := res[1].(int64)
	spent := res[2].(int64)
	reserved := res[3].(int64)

	return &Result{
		Allowed:         allowed,
		RemainingMicros: remaining,
		CurrentSpent:    spent,
		ReservedMicros:  reserved,
	}, nil
}

func (m *RedisManager) Settle(ctx context.Context, tenantID string, worstCaseCostMicros, actualCostMicros int64) error {
	key := currentMonthKey(tenantID)
	return m.client.Eval(ctx, settleBudgetScript, []string{key}, worstCaseCostMicros, actualCostMicros).Err()
}

func (m *RedisManager) GetStatus(ctx context.Context, tenantID string) (int64, int64, error) {
	key := currentMonthKey(tenantID)
	vals, err := m.client.HMGet(ctx, key, "spent", "reserved").Result()
	if err != nil {
		return 0, 0, err
	}
	var spent, reserved int64
	if vals[0] != nil {
		fmt.Sscanf(vals[0].(string), "%d", &spent)
	}
	if vals[1] != nil {
		fmt.Sscanf(vals[1].(string), "%d", &reserved)
	}
	return spent, reserved, nil
}

// MemoryManager provides in-memory budget management for unit tests.
type MemoryManager struct {
	mu       sync.Mutex
	spent    map[string]int64
	reserved map[string]int64
}

func NewMemoryManager() *MemoryManager {
	return &MemoryManager{
		spent:    make(map[string]int64),
		reserved: make(map[string]int64),
	}
}

func (m *MemoryManager) Reserve(ctx context.Context, tenantID string, budgetMicros, worstCaseCostMicros int64) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	month := time.Now().UTC().Format("2006-01")
	key := tenantID + ":" + month

	spent := m.spent[key]
	reserved := m.reserved[key]

	if spent+reserved+worstCaseCostMicros <= budgetMicros {
		m.reserved[key] = reserved + worstCaseCostMicros
		remaining := budgetMicros - (spent + m.reserved[key])
		return &Result{
			Allowed:         true,
			RemainingMicros: remaining,
			CurrentSpent:    spent,
			ReservedMicros:  m.reserved[key],
		}, nil
	}

	remaining := budgetMicros - (spent + reserved)
	if remaining < 0 {
		remaining = 0
	}
	return &Result{
		Allowed:         false,
		RemainingMicros: remaining,
		CurrentSpent:    spent,
		ReservedMicros:  reserved,
	}, nil
}

func (m *MemoryManager) Settle(ctx context.Context, tenantID string, worstCaseCostMicros, actualCostMicros int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	month := time.Now().UTC().Format("2006-01")
	key := tenantID + ":" + month

	res := m.reserved[key] - worstCaseCostMicros
	if res < 0 {
		res = 0
	}
	m.reserved[key] = res
	m.spent[key] += actualCostMicros
	return nil
}

func (m *MemoryManager) GetStatus(ctx context.Context, tenantID string) (int64, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	month := time.Now().UTC().Format("2006-01")
	key := tenantID + ":" + month
	return m.spent[key], m.reserved[key], nil
}

// ReconcileMonthlyBudget compares Redis counter with Postgres usage_events ledger.
func ReconcileMonthlyBudget(ctx context.Context, pool *pgxpool.Pool, rdb *redis.Client, tenantID string) (int64, int64, int64, error) {
	now := time.Now().UTC()
	startOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	var pgSpent int64
	query := `SELECT COALESCE(SUM(cost_micros), 0) FROM usage_events WHERE tenant_id = $1 AND ts >= $2`
	err := pool.QueryRow(ctx, query, tenantID, startOfMonth).Scan(&pgSpent)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("postgres query failed: %w", err)
	}

	key := fmt.Sprintf("gk:budget:%s:%s", tenantID, now.Format("2006-01"))
	val, err := rdb.HGet(ctx, key, "spent").Int64()
	if err != nil && err != redis.Nil {
		return 0, 0, 0, fmt.Errorf("redis query failed: %w", err)
	}

	drift := val - pgSpent
	return val, pgSpent, drift, nil
}
