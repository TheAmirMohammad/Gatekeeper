# 8. Hashed High-Entropy API Keys

Date: 2026-10-10

## Status

Accepted

## Context

Storing plaintext API keys in the database poses catastrophic breach risks if database snapshots or replicas are compromised. Conversely, using slow password hashing algorithms like bcrypt or Argon2 for API keys degrades gateway request throughput under high traffic.

## Decision

1. Gateway API keys are generated as high-entropy random strings:
   `gk_<prefix>_<32 cryptographically secure random bytes base62>` (256 bits of entropy).
2. Because keys possess 256 bits of uniform entropy, they cannot be cracked via dictionary or rainbow-table attacks. Therefore, keys are hashed using SHA-256.
3. Database stores `(tenant_id, prefix, key_hash bytea)`.
4. Authentication resolves candidate keys by prefix lookup, then verifies using constant-time comparison `subtle.ConstantTimeCompare`.

## Consequences

- Database compromises do not expose usable credentials.
- Fast, constant-time verification without adding CPU bottlenecks.
