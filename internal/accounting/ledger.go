package accounting

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// UsageEvent represents a completed request usage record.
type UsageEvent struct {
	ID           uuid.UUID `json:"id"`
	TS           time.Time `json:"ts"`
	TenantID     uuid.UUID `json:"tenant_id"`
	KeyID        uuid.UUID `json:"key_id"`
	RequestID    string    `json:"request_id"`
	Alias        string    `json:"alias"`
	Provider     string    `json:"provider"`
	Model        string    `json:"model"`
	Attempt      int       `json:"attempt"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	Estimated    bool      `json:"estimated"`
	CostMicros   int64     `json:"cost_micros"`
	Status       int       `json:"status"`
	CacheHit     bool      `json:"cache_hit"`
	Truncated    bool      `json:"truncated"`
	LatencyMs    int       `json:"latency_ms"`
	TTFTMs       int       `json:"ttft_ms"`
}

// Ledger records and queries usage events.
type Ledger interface {
	Record(ctx context.Context, ev UsageEvent)
	Close() error
	GetEvents(tenantID uuid.UUID) []UsageEvent
}

// AsyncLedger implements buffered batch writing to Postgres and spills to Redis on overflow.
type AsyncLedger struct {
	pool        *pgxpool.Pool
	rdb         *redis.Client
	eventCh     chan UsageEvent
	closeCh     chan struct{}
	wg          sync.WaitGroup
	spillCount  int64
	mu          sync.RWMutex
	memEvents   []UsageEvent
	batchSize   int
	flushPeriod time.Duration
}

// NewAsyncLedger initializes the async accounting pipeline.
func NewAsyncLedger(pool *pgxpool.Pool, rdb *redis.Client, bufferSize, batchSize int, flushPeriod time.Duration) *AsyncLedger {
	if bufferSize <= 0 {
		bufferSize = 2000
	}
	if batchSize <= 0 {
		batchSize = 100
	}
	if flushPeriod <= 0 {
		flushPeriod = 200 * time.Millisecond
	}

	l := &AsyncLedger{
		pool:        pool,
		rdb:         rdb,
		eventCh:     make(chan UsageEvent, bufferSize),
		closeCh:     make(chan struct{}),
		batchSize:   batchSize,
		flushPeriod: flushPeriod,
	}

	l.wg.Add(1)
	go l.worker()

	return l
}

func (l *AsyncLedger) Record(ctx context.Context, ev UsageEvent) {
	if ev.ID == uuid.Nil {
		ev.ID = uuid.New()
	}
	if ev.TS.IsZero() {
		ev.TS = time.Now()
	}

	// Always retain in memory copy for quick inspection/tests
	l.mu.Lock()
	l.memEvents = append(l.memEvents, ev)
	l.mu.Unlock()

	select {
	case l.eventCh <- ev:
		// Enqueued successfully
	default:
		// Buffer is full! Spill to Redis Stream to prevent dropping usage data or stalling proxy
		l.mu.Lock()
		l.spillCount++
		l.mu.Unlock()

		if l.rdb != nil {
			data, err := json.Marshal(ev)
			if err == nil {
				_ = l.rdb.XAdd(ctx, &redis.XAddArgs{
					Stream: "gk:usage:spill",
					Values: map[string]interface{}{"data": string(data)},
				}).Err()
			}
		}
	}
}

func (l *AsyncLedger) GetEvents(tenantID uuid.UUID) []UsageEvent {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var res []UsageEvent
	for _, ev := range l.memEvents {
		if tenantID == uuid.Nil || ev.TenantID == tenantID {
			res = append(res, ev)
		}
	}
	return res
}

func (l *AsyncLedger) worker() {
	defer l.wg.Done()
	ticker := time.NewTicker(l.flushPeriod)
	defer ticker.Stop()

	var batch []UsageEvent

	flush := func() {
		if len(batch) == 0 {
			return
		}
		if l.pool != nil {
			_ = l.flushToPostgres(batch)
		}
		batch = batch[:0]
	}

	for {
		select {
		case ev, ok := <-l.eventCh:
			if !ok {
				flush()
				return
			}
			batch = append(batch, ev)
			if len(batch) >= l.batchSize {
				flush()
			}

		case <-ticker.C:
			flush()

		case <-l.closeCh:
			// Drain remaining events in channel
			for {
				select {
				case ev := <-l.eventCh:
					batch = append(batch, ev)
				default:
					flush()
					return
				}
			}
		}
	}
}

func (l *AsyncLedger) flushToPostgres(batch []UsageEvent) error {
	rows := make([][]interface{}, len(batch))
	for i, ev := range batch {
		rows[i] = []interface{}{
			ev.ID, ev.TS, ev.TenantID, ev.KeyID, ev.RequestID, ev.Alias, ev.Provider,
			ev.Model, ev.Attempt, ev.InputTokens, ev.OutputTokens, ev.Estimated,
			ev.CostMicros, ev.Status, ev.CacheHit, ev.Truncated, ev.LatencyMs, ev.TTFTMs,
		}
	}

	_, err := l.pool.CopyFrom(
		context.Background(),
		pgx.Identifier{"usage_events"},
		[]string{
			"id", "ts", "tenant_id", "key_id", "request_id", "alias", "provider",
			"model", "attempt", "input_tokens", "output_tokens", "estimated",
			"cost_micros", "status", "cache_hit", "truncated", "latency_ms", "ttft_ms",
		},
		pgx.CopyFromRows(rows),
	)
	return err
}

func (l *AsyncLedger) Close() error {
	close(l.closeCh)
	l.wg.Wait()
	return nil
}

// UsageSummary aggregates usage metrics for the admin API.
type UsageSummary struct {
	TenantID     string `json:"tenant_id"`
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
	Date         string `json:"date,omitempty"`
	TotalRequests int    `json:"total_requests"`
	TotalTokens  int    `json:"total_tokens"`
	CostMicros   int64  `json:"cost_micros"`
	CostDollars  float64 `json:"cost_dollars"`
}
