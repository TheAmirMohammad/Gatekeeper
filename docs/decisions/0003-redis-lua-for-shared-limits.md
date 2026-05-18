# 3. Redis Lua Scripts for Shared Multi-Instance Limits

Date: 2026-10-10

## Status

Accepted

## Context

In high-availability deployments, multiple Gatekeeper gateway instances run concurrently behind a load balancer. If rate limits and token buckets are tracked in-process, instances cannot coordinate: bursts can exceed quotas by N times, or instances can experience clock skew if token refill logic relies on local server clocks.

## Decision

1. All rate limiting (requests/minute and tokens/minute) state is held in Redis.
2. Token bucket refill and deduction logic is executed atomically inside Redis Lua scripts using Redis's own monotonic time (`redis.call('TIME')`).
3. Multi-instance concurrency races are prevented by Lua script execution atomicity.

## Consequences

- Consistent global rate limiting across any number of horizontally scaled gateway replicas.
- Eliminates clock drift discrepancies between host nodes.
