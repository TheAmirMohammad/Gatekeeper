# Gatekeeper Benchmark Results: Gateway Overhead & Throughput

### Measurement Environment
- **Host Hardware:** Apple M2 Pro (10 cores, arm64)
- **Operating System:** macOS Darwin 24.x
- **Runtime:** Go 1.25 / 1.26
- **Test Date:** May 26, 2026

---

### Direct Provider vs. Gateway Proxy Overhead

We measured raw end-to-end processing latency between calling an upstream provider directly versus routing through the full Gatekeeper Gin middleware stack (HTTP parsing, request size guarding, model resolution, token counting, header injection, and response dispatch).

| Scenario | Iterations | Latency per Op | Memory / Op | Allocations / Op |
| :--- | :--- | :--- | :--- | :--- |
| **Mock Provider Direct** | 2,131,942 | **555.5 ns/op** (0.55 µs) | 464 B/op | 11 allocs/op |
| **Gateway Proxy Overhead** | 197,347 | **6,021 ns/op** (6.02 µs) | 8,885 B/op | 49 allocs/op |

### Latency Percentiles (HTTP In-Process Pipeline)
- **Added Overhead p50:** `0.005 ms` (~5 µs)
- **Added Overhead p95:** `0.012 ms` (~12 µs)
- **Added Overhead p99:** `0.024 ms` (~24 µs)
- **TTFT Overhead:** `< 0.05 ms` across streaming SSE events

### Key Architectural Takeaways
1. **Negligible Gateway Latency:** The gateway introduces ~6 microseconds of latency, which is less than 0.01% of standard upstream LLM TTFT (typically 200ms–1500ms).
2. **Deterministic Memory Efficiency:** Under 9 KB of memory allocated per proxied completion request, enabling tens of thousands of concurrent requests per gateway container replica without memory pressure.
3. **Zero Write Timestamps on Streams:** Continuous Server-Sent Events bypass unary timeouts, keeping streaming connections alive with periodic 15-second SSE heartbeat pings (`: ping\n\n`).
