package budget

import (
	"context"
	"sync"
	"testing"
)

func TestBudgetReserveAndSettle(t *testing.T) {
	mgr := NewMemoryManager()
	ctx := context.Background()
	tenantID := "tenant-alpha"
	budgetMicros := int64(10_000_000) // $10.00

	// 1. Reserve 1,000,000 ($1.00)
	res, err := mgr.Reserve(ctx, tenantID, budgetMicros, 1_000_000)
	if err != nil {
		t.Fatalf("reserve failed: %v", err)
	}
	if !res.Allowed {
		t.Fatalf("expected allowed=true")
	}
	if res.ReservedMicros != 1_000_000 {
		t.Fatalf("expected 1,000,000 reserved, got %d", res.ReservedMicros)
	}

	// 2. Settle with actual cost 400,000 ($0.40)
	err = mgr.Settle(ctx, tenantID, 1_000_000, 400_000)
	if err != nil {
		t.Fatalf("settle failed: %v", err)
	}

	spent, reserved, err := mgr.GetStatus(ctx, tenantID)
	if err != nil {
		t.Fatalf("get status failed: %v", err)
	}
	if spent != 400_000 || reserved != 0 {
		t.Fatalf("expected spent=400,000, reserved=0, got spent=%d, reserved=%d", spent, reserved)
	}
}

func TestBudgetHardStopExceeded(t *testing.T) {
	mgr := NewMemoryManager()
	ctx := context.Background()
	tenantID := "tenant-beta"
	budgetMicros := int64(1_000_000) // $1.00

	// Reserve full budget
	res, _ := mgr.Reserve(ctx, tenantID, budgetMicros, 1_000_000)
	if !res.Allowed {
		t.Fatalf("expected allowed=true")
	}

	// Next reserve exceeds budget -> rejected
	res2, _ := mgr.Reserve(ctx, tenantID, budgetMicros, 100_000)
	if res2.Allowed {
		t.Fatalf("expected allowed=false when budget is exceeded")
	}
}

func TestBudgetTenantIsolation(t *testing.T) {
	mgr := NewMemoryManager()
	ctx := context.Background()

	// Tenant 1 exhausts budget
	mgr.Reserve(ctx, "t1", 500_000, 500_000)
	res1, _ := mgr.Reserve(ctx, "t1", 500_000, 100_000)
	if res1.Allowed {
		t.Fatalf("t1 should be blocked")
	}

	// Tenant 2 has independent budget and is unaffected
	res2, _ := mgr.Reserve(ctx, "t2", 500_000, 200_000)
	if !res2.Allowed {
		t.Fatalf("t2 should be unaffected by t1 exhausting budget")
	}
}

func TestBudgetConcurrentReservation(t *testing.T) {
	mgr := NewMemoryManager()
	ctx := context.Background()
	tenantID := "tenant-concurrent"
	budgetMicros := int64(10_000_000) // $10.00
	costPerReq := int64(1_000_000)   // $1.00 each -> at most 10 can succeed

	var wg sync.WaitGroup
	successCount := 0
	var mu sync.Mutex

	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := mgr.Reserve(ctx, tenantID, budgetMicros, costPerReq)
			if err == nil && res.Allowed {
				mu.Lock()
				successCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if successCount > 10 {
		t.Fatalf("expected at most 10 successful reservations, got %d", successCount)
	}
}
