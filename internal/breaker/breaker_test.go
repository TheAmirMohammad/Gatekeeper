package breaker

import (
	"context"
	"testing"
	"time"
)

func TestCircuitBreakerLifecycle(t *testing.T) {
	cb := NewMemoryBreaker(3, 50*time.Millisecond)
	ctx := context.Background()
	provider, model := "mock-test", "mock-echo"

	// 1. Initial closed state
	if !cb.Allow(ctx, provider, model) {
		t.Fatalf("expected initial state to allow requests")
	}
	if cb.GetState(ctx, provider, model) != StateClosed {
		t.Fatalf("expected closed state")
	}

	// 2. Record 2 failures -> still closed
	cb.RecordFailure(ctx, provider, model)
	cb.RecordFailure(ctx, provider, model)
	if !cb.Allow(ctx, provider, model) {
		t.Fatalf("expected still allowed before threshold")
	}

	// 3. 3rd failure -> trips open
	cb.RecordFailure(ctx, provider, model)
	if cb.GetState(ctx, provider, model) != StateOpen {
		t.Fatalf("expected open state after 3 failures")
	}
	if cb.Allow(ctx, provider, model) {
		t.Fatalf("expected blocked when open")
	}

	// 4. Wait for cooldown -> transitions to half_open
	time.Sleep(60 * time.Millisecond)
	if !cb.Allow(ctx, provider, model) {
		t.Fatalf("expected probe allowed in half_open")
	}

	// 5. Successful probe closes circuit
	cb.RecordSuccess(ctx, provider, model)
	if cb.GetState(ctx, provider, model) != StateClosed {
		t.Fatalf("expected closed state after success in half_open")
	}
}
