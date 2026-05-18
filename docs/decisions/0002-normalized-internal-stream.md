# 2. Normalized Internal Stream Interface

Date: 2026-10-10

## Status

Accepted

## Context

Different model providers format streaming events with incompatible protocols and schemas:
- OpenAI emits JSON chunks with `choices[0].delta.content`.
- Anthropic Claude emits SSE event types `message_start`, `content_block_delta`, `message_delta`, and `message_stop`.
- Google Gemini returns JSON arrays of candidate parts with `usageMetadata`.

If routing, circuit breakers, rate limiters, and token accounting had to parse provider-specific formats, gateway middleware would become tightly coupled, error-prone, and fragile.

## Decision

All model adapters implement a single internal Go stream interface:
```go
type Stream interface {
    Next() (Event, error) // Event: Delta | Usage | Finish | Error
    Close() error
}
```
1. Adapters normalize incoming provider bytes into discrete typed `Event` objects.
2. The core middleware pipeline, SSE relay, token counter, and accounting engine interact solely with this normalized stream.
3. Non-streaming client requests are served simply by draining the stream and aggregating the deltas into a single response object.

## Consequences

- Completely decouples gateway business logic from provider wire formats.
- Adding a new provider adapter requires implementing only one interface.
