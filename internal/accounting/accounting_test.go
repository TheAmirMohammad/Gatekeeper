package accounting

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPricingCalculations(t *testing.T) {
	pt := NewPricingTable()

	// 1. Mock provider is free
	mockCost := pt.CalculateCost("mock", "mock-echo", 500, 100)
	if mockCost != 0 {
		t.Fatalf("expected mock cost to be 0, got %d", mockCost)
	}

	// 2. Claude 3.5 Sonnet: $3 / MTok in, $15 / MTok out
	// 1000 input tokens = (1000 * 3,000,000 + 999,999) / 1,000,000 = 3000 micros = $0.003
	// 2000 output tokens = (2000 * 15,000,000 + 999,999) / 1,000,000 = 30000 micros = $0.03
	// Total: 33,000 micros = $0.033
	claudeCost := pt.CalculateCost("anthropic", "claude-3-5-sonnet-20241022", 1000, 2000)
	if claudeCost != 33000 {
		t.Fatalf("expected claude cost 33,000 micros, got %d", claudeCost)
	}
}

func TestAsyncLedgerDrain(t *testing.T) {
	ledger := NewAsyncLedger(nil, nil, 100, 10, 50*time.Millisecond)
	tenantID := uuid.New()

	for i := 0; i < 25; i++ {
		ledger.Record(context.Background(), UsageEvent{
			TenantID:     tenantID,
			Provider:     "mock",
			Model:        "mock-echo",
			InputTokens:  10,
			OutputTokens: 20,
			CostMicros:   0,
		})
	}

	time.Sleep(100 * time.Millisecond)
	err := ledger.Close()
	if err != nil {
		t.Fatalf("close failed: %v", err)
	}

	events := ledger.GetEvents(tenantID)
	if len(events) != 25 {
		t.Fatalf("expected 25 events, got %d", len(events))
	}
}
