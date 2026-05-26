package isolation

import (
	"context"
	"sync"
	"testing"

	"github.com/gatekeeper/gatekeeper/internal/budget"
)

func TestMultiTenantBudgetIsolationUnderLoad(t *testing.T) {
	mgr := budget.NewMemoryManager()
	ctx := context.Background()

	// Tenant A: Tiny budget ($0.50 = 500,000 micros)
	// Tenant B: Generous budget ($100.00 = 100,000,000 micros)
	costPerCall := int64(100_000) // $0.10 per call

	tenantASuccess := 0
	tenantBSuccess := 0
	var mu sync.Mutex
	var wg sync.WaitGroup

	// Launch concurrent requests across both tenants simultaneously
	for i := 0; i < 20; i++ {
		wg.Add(2)

		// Tenant A call
		go func() {
			defer wg.Done()
			res, err := mgr.Reserve(ctx, "tenant-a", 500_000, costPerCall)
			if err == nil && res.Allowed {
				_ = mgr.Settle(ctx, "tenant-a", costPerCall, costPerCall)
				mu.Lock()
				tenantASuccess++
				mu.Unlock()
			}
		}()

		// Tenant B call
		go func() {
			defer wg.Done()
			res, err := mgr.Reserve(ctx, "tenant-b", 100_000_000, costPerCall)
			if err == nil && res.Allowed {
				_ = mgr.Settle(ctx, "tenant-b", costPerCall, costPerCall)
				mu.Lock()
				tenantBSuccess++
				mu.Unlock()
			}
		}()
	}

	wg.Wait()

	// Tenant A must be strictly capped at 5 calls ($0.50 budget)
	if tenantASuccess > 5 {
		t.Fatalf("Tenant A breached budget: succeeded %d times (max allowed 5)", tenantASuccess)
	}

	// Tenant B has ample budget: all 20 calls must succeed without any impact from Tenant A
	if tenantBSuccess != 20 {
		t.Fatalf("Tenant B suffered interference: expected 20 successes, got %d", tenantBSuccess)
	}
}
