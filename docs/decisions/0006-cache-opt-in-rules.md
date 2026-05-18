# 6. Opt-In Exact-Match Response Caching

Date: 2026-10-10

## Status

Accepted

## Context

Indiscriminate response caching in an LLM gateway is perilous. Non-deterministic queries (`temperature > 0`), requests invoking external tools/function calls with side effects, or prompts containing personal data can lead to stale outputs or cross-tenant data leaks.

## Decision

Exact-match response caching in Gatekeeper is strictly opt-in and activates only when all four conditions are satisfied:
1. Tenant policy has `cache_allowed: true`.
2. Request includes header `X-Gatekeeper-Cache: on`.
3. Sampling `temperature == 0.0` (or absent when policy designates deterministic default).
4. No side-effect tool calls are declared in the payload.

Cache keys are structured as:
$$\text{SHA-256}(\text{tenant\_id} \parallel \text{resolved\_model} \parallel \text{canonical\_json}(\text{messages} + \text{params}))$$
This ensures cross-tenant cache leakage is mathematically impossible. Hits are replayed as fast SSE streams with header `x-gatekeeper-cache: hit`, `cost: 0`, and usage flagged `cache_hit: true`.

## Consequences

- Massive latency and cost savings for deterministic queries (classification, extraction, evals).
- Complete data isolation between tenants.
