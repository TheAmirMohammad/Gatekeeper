# 5. Mid-Stream Failure Policy

Date: 2026-10-10

## Status

Accepted

## Context

When streaming LLM responses via Server-Sent Events, an upstream provider can fail or drop connections mid-stream after several tokens have already been delivered to the client. Silently restarting the request against a secondary provider and continuing the stream creates Frankenstein outputs with incoherent syntax, duplicate beginnings, or conflicting answers.

## Decision

1. **Pre-First-Byte Failover**: Fallback chains and retries are permitted *only* before the very first token byte has been emitted to the client.
2. **Mid-Stream Failure Handling**: Once the first token is sent, Gatekeeper will never silently switch providers. If an upstream failure occurs mid-stream:
   - Emit an SSE chunk with `finish_reason: "error"` and a descriptive `gatekeeper` error event.
   - Send `data: [DONE]`.
   - Record the usage event in the ledger marked `truncated: true`.
   - Bill the tenant only for the tokens actually delivered to that point.
   - Record the failure in the provider's shared circuit breaker.

## Consequences

- Clients receive clean, deterministic termination instead of corrupted responses.
- Costs accurately reflect delivered tokens.
