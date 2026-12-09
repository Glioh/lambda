# ADR 0014: Proposed Agent Inference Contract (AH-ADR7 local portion)

- Status: Accepted for internal mock-only AH1; live services and later releases remain gated
- Date: 2026-12-09
- Related: proposed ADRs 0009-0013; accepted ADR 0004; issue #85

This documents the local semantic proposal and deterministic fixtures only. It does not
change `ai.Model`, authorize production implementation, or freeze Vevo wire/API behavior.
The Vevo conformance and workflow/queue portions remain blocked: the external-readiness note
records no published pinned DP contract artifacts or approved Vevo integration decision.

## Proposed provider-neutral contract

An invocation request contains an invocation ID, attempt ID, ordered typed input messages,
versioned tool definitions, output-token ceiling and deadline. A result contains ordered
content blocks, zero or more complete tool calls, a normalized stop reason, usage with
`final`, `partial` or `unknown` certainty, opaque provider continuation bytes with an
explicit provider/version tag when present, and a terminal error/cancellation outcome.
An event stream may carry content/tool-argument deltas and provisional usage, but only a
terminal result is dispatchable. This is a proposal for AH1 review, not a type/API shape.

The normalization rules proposed here are:

- Buffer tool calls by provider call ID and provider order; parallel calls remain distinct.
  Dispatch only after the provider marks the invocation complete, arguments parse as one
  complete JSON value and pass the registered schema. Empty, duplicate, missing-ID,
  malformed, truncated or unknown-tool calls fail closed; never dispatch partial arguments.
- Tool results pair exactly once to the originating provider call ID. Unknown, duplicate or
  missing result IDs are protocol errors. Preserve provider-required assistant/tool ordering.
- Normalize termination without losing provider reason: `final`, `tool_calls`, `length`,
  `refusal`, `paused`, `cancelled`, `failed`, `incomplete`, or `unknown`, with the raw
  provider reason retained as non-authoritative metadata. Only `tool_calls` with every call
  complete permits dispatch; `length`, `incomplete`, cancellation and unknown termination
  do not.
- Preserve continuation opaquely and encrypted/otherwise protected at rest if required.
  Never fabricate, parse, log, sign or replay continuation bytes without an accepted
  provider contract. The fixtures include a placeholder discriminator with no secret or
  purportedly valid signed value. Provider-hosted continuation and `pause_turn` resume
  behavior remain blocked pending explicit capability and retention review.
- Usage is `final` only when a provider signals complete usage for the invocation;
  provisional/incremental counters are `partial`; absent, conflicting or lost terminal usage
  is `unknown`, never zero. Preserve raw token/cost fields and provider provenance separately.
- Cancellation/completion is a single terminal compare-and-set by the run owner. A complete
  provider result observed before cancellation may be committed; if cancellation commits
  first, late completion is recorded only as late/unknown evidence and cannot dispatch tools
  or publish. Lost commit acknowledgments are reconciled by stable invocation/attempt IDs.

The existing `ai.Model` streams only text and serves Chat completion/title generation.
Proposal consumers are future agent invocation orchestration and its provider adapters;
ordinary Chat remains on its current text stream. No production caller changes in this
preparation slice.

## Provider facts and deterministic fixtures

Provider wire fixtures live beside the contract under
`apps/api/internal/ai/testdata/agent-contract-v1/`. `normalized.json` is synthetic contract
truth; `openai-wire.json` and `anthropic-wire.json` are deterministic, hand-authored
representative wire excerpts, not complete streams, captured network traffic or conformance
evidence. Omitted envelopes, message-start/message-stop events and transport terminators
must be added before these examples can test a real adapter's completion detection.
They record provenance URLs and retrieval date. OpenAI Chat Completions documents streaming
`tool_calls`, finish reasons including `stop`, `length`, `tool_calls`, `content_filter` and
deprecated `function_call`, plus optional final-chunk usage when requested. Anthropic
Messages documents `tool_use`, `pause_turn`, `max_tokens`, refusal and other stop reasons,
streamed partial JSON deltas and input/output usage. See official references:

- [OpenAI Chat Completions streaming events](https://developers.openai.com/api/reference/resources/chat/subresources/completions/streaming-events)
- [OpenAI Chat Completions create](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create)
- [Anthropic Messages API](https://docs.anthropic.com/en/api/messages)
- [Anthropic streaming messages](https://docs.anthropic.com/en/api/messages-streaming)

Fixtures cover complete single and parallel calls, interrupted/partial arguments, malformed
arguments, tool-result pairing, terminal/stop reasons, absent or partial usage, continuation
uncertainty, and cancellation/completion ordering. Synthetic race cases describe Lambda
outcomes and are not provider capabilities. No real provider key, call, continuation token,
signature or inferred provider guarantee is included.

## External and accepted-architecture boundary

Issue #85 permits this proposal and fixture preparation but remains blocked for acceptance
and implementation readiness. The external-readiness research found no available pinned
Vevo DP0 invocation contract, fixtures or integration ADR. Therefore Vevo field names,
envelopes, IDs, cancellation guarantees, continuation handling, usage certainty and workflow
or queue APIs are intentionally unspecified here. Reconcile against published immutable
Vevo artifacts and owner conformance before implementation.

ADR 0004 currently says requests are handled in a request goroutine and does not define a
general inference/tool invocation protocol. This proposal does not amend it: Go lead review
must decide whether ordinary Chat remains unchanged while the future bounded agent path gets
a separate `ai` contract, then explicitly record any needed ADR 0004 amendment. No canonical
accepted vocabulary, architecture, capability, spend or runtime decision is made here.

## Review owners

- Go lead: accept semantic fields, completion/dispatch invariants and ADR 0004 reconciliation.
- Security owner: accept raw continuation handling, fixture boundary and retention implications.
- Product/billing owner: accept usage certainty and unknown-usage behavior; paid spend remains
  $0 and pricing unresolved under proposed ADR 0013.
- Vevo counterpart: publish pinned inference and lifecycle artifacts plus conformance evidence;
  this proposal does not substitute for them.

## Acceptance scope

On 2026-12-09, the repository owner explicitly accepted ADRs 0009–0014 in the
implementation session for internal mock-only AH1, including lifecycle, authorization,
retention, inference and finite mock budgets. This supersedes pending-acceptance language
below only within that scope. Recommendations remain gated for live services, paid tests,
pricing, executor selection and Vevo integration. Historical proposal wording records the
reviewed design; it is not evidence of implemented behavior or real-service conformance.
