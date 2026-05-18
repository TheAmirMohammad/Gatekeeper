# 7. Zero Prompt and Secret Logging by Default

Date: 2026-10-10

## Status

Accepted

## Context

Logging user prompts or model completions directly into standard log streams or telemetry drains creates significant compliance, GDPR, and security vulnerabilities. Developers frequently paste API keys, JWT tokens, customer emails, and credit cards into LLM prompts.

## Decision

1. By default, prompt messages and completions are NEVER logged to console, disk, or OpenTelemetry span attributes.
2. Logging prompts is only enabled if the tenant policy explicitly sets `log_prompts: true`.
3. Even when logging is enabled, pluggable safety filters sanitize all log text:
   - Secret redaction: API keys (`sk-...`, `gk-...`), Bearer tokens, private keys.
   - PII redaction: emails, phone numbers, and credit card numbers (validated with Luhn check).
4. API keys are never logged in full; only key prefixes (e.g. `gk_prod_...`) appear in traces and logs.

## Consequences

- Secure-by-default architecture complying with enterprise data privacy standards.
- Prevents accidental credential leakage into observability platforms.
