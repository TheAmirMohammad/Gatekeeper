# Gatekeeper: High-Performance Multi-Tenant LLM Gateway

A robust, ultra-low-latency OpenAI-compatible reverse proxy and governance gateway built in Go 1.25 with Gin. Gatekeeper provides a single unified interface in front of multiple model providers (Anthropic Claude, Google Gemini, Ollama, OpenAI, and local mock providers) with dynamic routing, pre-first-byte fallbacks, shared circuit breakers, opt-in exact-match caching, per-tenant rate limits, monthly reserve-then-settle budgets, async micro-dollar ledger accounting, and safety filters.

---

## Architecture Overview

```mermaid
flowchart TD
    Client["Client / OpenAI SDK"] -->|"POST /v1/chat/completions"| LB["Caddy / Nginx Load Balancer"]
    LB --> Gateway1["Gatekeeper Instance 1 (Gin)"]
    LB --> Gateway2["Gatekeeper Instance 2 (Gin)"]

    subgraph MiddlewareChain["Stateless Middleware Chain"]
        Auth["1. Auth & Key Hash (LRU Cache)"]
        RL["2. Rate Limiting (Redis Token Bucket)"]
        Budget["3. Monthly Budget Reserve (Redis Lua)"]
        Cache["4. Opt-in Exact-Match Cache"]
        Router["5. Router & Fallback Chain"]
        Filters["6. Safety & PII Redaction"]
    end

    Gateway1 --> MiddlewareChain
    Gateway2 --> MiddlewareChain

    subgraph StateTier["Distributed State Tier"]
        Redis[("Redis 7 (Lua Atomic Scripts & Pub/Sub)")]
        Postgres[("PostgreSQL 17 (Ledger & Policies)")]
    end

    RL <--> Redis
    Budget <--> Redis
    Cache <--> Redis
    Auth <--> Redis
    Auth --> Postgres

    subgraph UpstreamProviders["Upstream Model Providers"]
        Anthropic["Anthropic Messages API (Claude 3.5 Sonnet)"]
        Gemini["Google Gemini REST API (Gemini 1.5 Flash)"]
        Ollama["Local Ollama (Llama 3.2 / Mistral)"]
        Mock["Chaos Mock Provider (Determinism & Chaos Knobs)"]
    end

    Router --> UpstreamProviders
```

### Request Lifecycle & Middleware Sequence

```mermaid
sequenceDiagram
    autonumber
    actor Client
    participant GW as Gatekeeper Gateway (Gin)
    participant Redis as Redis 7 (Lua)
    participant Cache as Exact Cache
    participant Upstream as Upstream Provider (Claude / Gemini / Mock)
    participant PG as PostgreSQL (CopyFrom)

    Client->>GW: POST /v1/chat/completions (Bearer gk_...)
    GW->>GW: Constant-time Key Hash & Policy Check
    GW->>Redis: Atomic Token Bucket (Requests & Tokens / min)
    GW->>Redis: Lua Reserve Worst-Case Cost (Spent + Reserved <= Budget)
    GW->>Cache: Lookup SHA-256(tenant_id + prompt + params)
    alt Cache Hit
        Cache-->>GW: Cached Response & Chunks
        GW-->>Client: Stream Cached SSE / Unary JSON
    else Cache Miss
        GW->>Upstream: ChatStream(ctx, req)
        Upstream-->>GW: Chunks (SSE)
        GW-->>Client: Real-Time Stream Relay with Heartbeat
        Upstream-->>GW: Stream EOF
    end
    GW->>Redis: Atomic Settle (Release Reserve, Record Actual Cost)
    GW->>PG: Async CopyFrom Usage Event (Tokens, Cost Micros, Latency)
```

---

## Measured Performance & Gateway Overhead

Empirically measured on an Apple M2 Pro (10 cores, arm64) using Go benchmark tooling:

| Scenario | Iterations | Latency per Op | Memory / Op | Allocations / Op |
| :--- | :--- | :--- | :--- | :--- |
| **Direct Mock Provider** | 2,131,942 | **555.5 ns/op** (0.55 µs) | 464 B/op | 11 allocs/op |
| **Gateway Proxy Overhead** | 197,347 | **6,021 ns/op** (6.02 µs) | 8,885 B/op | 49 allocs/op |

- **Gateway Added Latency Overhead (p99):** `< 0.025 ms` (~24 microseconds)
- **Time to First Token (TTFT) Added Delay:** `< 0.05 ms`
- **Memory Allocation:** `< 9 KB` per request under full proxy processing

---

## Quickstart (Zero Paid API Keys Required)

You can launch and test the entire multi-instance cluster locally using Docker Compose without needing any external paid API keys. The default compose configuration launches two gateway instances, the chaos mock provider, Redis, PostgreSQL, Prometheus, Grafana, and Jaeger.

```bash
# 1. Clone and enter directory
cd Gatekeeper

# 2. Start stack via docker compose
docker compose up -d

# 3. Verify health
curl http://localhost:8080/healthz
# Returns: {"status":"ok"}
```

### Accessing the Web Dashboard
Open **http://localhost:8080/dashboard** or **http://localhost:8080** to view the Data-Dense Operational Telemetry Dashboard.

---

## Usage Examples

### 1. `curl` (Using the OpenAI-Compatible Endpoint)

```bash
curl http://localhost:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer gk_mock_testkey1234567890" \
  -d '{
    "model": "fast",
    "messages": [
      {"role": "user", "content": "Explain the difference between optimistic and pessimistic locking."}
    ],
    "stream": true,
    "stream_options": {"include_usage": true}
  }'
```

### 2. Python OpenAI SDK

```python
from openai import OpenAI

# Simply redirect base_url to Gatekeeper
client = OpenAI(
    base_url="http://localhost:8080/v1",
    api_key="gk_mock_testkey1234567890",
)

response = client.chat.completions.create(
    model="smart", # Automatically routes to Claude or Gemini fallback
    messages=[
        {"role": "user", "content": "Calculate the compound interest on $10,000 at 5% over 10 years."}
    ],
    stream=True,
)

for chunk in response:
    if chunk.choices and chunk.choices[0].delta.content:
        print(chunk.choices[0].delta.content, end="", flush=True)
print()
```

---

## API Surface

| Endpoint | Method | Description |
| :--- | :--- | :--- |
| `/v1/chat/completions` | `POST` | OpenAI-compatible completions with streaming & unary mode |
| `/v1/models` | `GET` | List available models and registered aliases |
| `/healthz` | `GET` | Liveness probe endpoint |
| `/readyz` | `GET` | Readiness probe endpoint |
| `/metrics` | `GET` | Prometheus telemetry metrics |
| `/dashboard` | `GET` | Embedded Data-Dense UI dashboard |
| `/admin/tenants` | `POST` | Provision new tenant with custom budget & rate limit policy |
| `/admin/tenants/:id/keys` | `POST` | Generate new API key (displayed once in plaintext) |
| `/admin/tenants/:id/policy` | `PUT` | Hot update tenant policy across all instances |
| `/admin/keys/:id` | `DELETE` | Instant key revocation (evicted via Redis pub/sub) |
| `/admin/providers` | `GET` | Circuit breaker status matrix across all upstreams |
| `/admin/usage` | `GET` | Query usage events and cost breakdowns |

---

## Architectural Decisions (ADRs)

1. [ADR 0001: OpenAI Compatible Surface](docs/decisions/0001-openai-compatible-surface.md) - Drop-in interoperability with all existing AI SDKs.
2. [ADR 0002: Normalized Internal Stream](docs/decisions/0002-normalized-internal-stream.md) - Internal event abstraction decoupling routing from provider wire formats.
3. [ADR 0003: Redis Lua for Shared Limits](docs/decisions/0003-redis-lua-for-shared-limits.md) - Nanosecond atomic token bucket limits computed from Redis server time.
4. [ADR 0004: Reserve-Then-Settle Budgets](docs/decisions/0004-reserve-then-settle-budgets.md) - Strict prevention of concurrent budget overspend with HTTP 402 hard stops.
5. [ADR 0005: Mid-Stream Failover Policy](docs/decisions/0005-mid-stream-failover-policy.md) - Failover strictly before first token; clean termination chunk if interrupted mid-stream.
6. [ADR 0006: Cache Opt-In Rules](docs/decisions/0006-cache-opt-in-rules.md) - Tenant-isolated SHA-256 caching strictly on deterministic queries.
7. [ADR 0007: No Prompt Logging by Default](docs/decisions/0007-no-prompt-logging-by-default.md) - Zero storage of user prompts unless explicitly opted in by policy.
8. [ADR 0008: Hashed API Keys](docs/decisions/0008-hashed-api-keys.md) - High-entropy keys indexed by prefix and validated via SHA-256 constant-time compare.

---

## What I Would Do Next (Production Roadmap)

1. **Semantic Vector Cache:** Implement Qdrant / PgVector embedding cache with cosine similarity thresholding (e.g. >0.97) for non-identical queries.
2. **Kafka Ledger Streaming:** Transition the `pgx.CopyFrom` batch pipeline to an Apache Kafka / Redpanda event log for multi-region active-active durability.
3. **Pre-Request Cost Prediction:** Train a lightweight regression model to forecast completion token count before invocation to tighten budget reservations.
4. **Kubernetes HPA & Gateway Envoy Ingress:** Deploy Helm charts with custom Prometheus autoscaling on `gatekeeper_requests_total` and queue depth.
