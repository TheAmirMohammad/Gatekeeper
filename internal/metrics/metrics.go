package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	RequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatekeeper_requests_total",
		Help: "Total HTTP requests handled by Gatekeeper",
	}, []string{"tenant", "status"})

	RequestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gatekeeper_request_duration_seconds",
		Help:    "Overall request duration from client request to response finish",
		Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
	}, []string{"tenant", "provider", "model"})

	TTFTDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gatekeeper_ttft_seconds",
		Help:    "Time to first token latency for streaming responses",
		Buckets: []float64{0.05, 0.1, 0.2, 0.5, 1, 2, 5},
	}, []string{"provider", "model"})

	GatewayOverhead = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gatekeeper_overhead_seconds",
		Help:    "Latency overhead introduced specifically by Gatekeeper middleware chain",
		Buckets: []float64{0.0005, 0.001, 0.002, 0.005, 0.01, 0.02, 0.05},
	}, []string{"provider"})

	TokensTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatekeeper_tokens_total",
		Help: "Total tokens processed",
	}, []string{"tenant", "type"})

	CostMicrosTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatekeeper_cost_micros_total",
		Help: "Total cost accumulated in micro-dollars",
	}, []string{"tenant"})

	CacheHitsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatekeeper_cache_hits_total",
		Help: "Total exact-match cache hits",
	}, []string{"tenant"})

	RateLimitRejectsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatekeeper_ratelimit_rejects_total",
		Help: "Total requests rejected due to rate limits",
	}, []string{"tenant"})

	BudgetRejectsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatekeeper_budget_rejects_total",
		Help: "Total requests rejected due to monthly budget depletion",
	}, []string{"tenant"})

	BreakerState = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gatekeeper_circuit_breaker_state",
		Help: "Current circuit breaker state (0=closed, 1=half_open, 2=open)",
	}, []string{"provider", "model"})

	FallbackAttemptsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatekeeper_fallback_attempts_total",
		Help: "Total provider fallback failover attempts",
	}, []string{"from_provider", "to_provider"})
)
