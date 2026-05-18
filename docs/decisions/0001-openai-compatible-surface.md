# 1. OpenAI-Compatible API Surface

Date: 2026-10-10

## Status

Accepted

## Context

Production teams adopting LLMs have standardized around the OpenAI Chat Completions REST API (`/v1/chat/completions`) and client SDKs (OpenAI Python, OpenAI Node, LangChain, LlamaIndex). Requiring internal client applications to integrate a proprietary gateway SDK increases adoption friction, prevents drop-in testing, and locks teams into custom library wrappers.

## Decision

Gatekeeper exposes an exact OpenAI-compatible Chat Completions endpoint (`POST /v1/chat/completions`) and model listing (`GET /v1/models`).
1. Existing applications switch to Gatekeeper purely by altering `OPENAI_BASE_URL=http://gateway:8080/v1` and configuring their tenant API key.
2. Both non-streaming and Server-Sent Events (`stream: true`) requests follow the OpenAI response schema verbatim.
3. Extensions (such as cache bypass, forced fallback, or debug headers) are passed via standard HTTP headers (`X-Gatekeeper-*`) without altering the core JSON body contract.

## Consequences

- Zero integration friction for existing engineering teams.
- Seamless compatibility with third-party tools, evaluators, and agent runtimes.
