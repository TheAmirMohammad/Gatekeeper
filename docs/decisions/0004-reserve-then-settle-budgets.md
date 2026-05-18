# 4. Reserve-Then-Settle Budget Policy

Date: 2026-10-10

## Status

Accepted

## Context

Tenant monthly spend quotas in LLM applications are difficult to enforce under high concurrency. Because LLM generation requests can run for tens of seconds and cost non-trivial amounts, checking the budget only at request entry allows 10 concurrent requests to all pass when only 1 unit of budget remains, causing massive overspend. Conversely, charging the maximum possible tokens up front can permanently block valid requests if actual output is short.

## Decision

Gatekeeper implements a two-phase **Reserve-Then-Settle** budget protocol:
1. **Reserve Phase (Pre-Request)**:
   - An atomic Redis Lua script checks `spent + reserved + worst_case_cost <= budget`.
   - If exceeded, the request is immediately rejected with HTTP `402 Payment Required` and code `budget_exceeded`.
   - If within budget, `worst_case_cost` is temporarily added to the tenant's `reserved` counter with an automatic TTL (preventing leaks if an instance crashes).
2. **Settle Phase (Post-Request)**:
   - The actual cost (tokens consumed $\times$ model price) is added to `spent`.
   - The original reservation is cleared.

## Consequences

- Prevents concurrency-driven budget overspending.
- Guarantees tenant isolation: one tenant exhausting their budget never impacts others.
