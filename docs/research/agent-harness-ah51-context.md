# AH5.1 bounded request-owned context

The owner explicitly instructed development to proceed onto AH5 despite AH4.4 qualification
remaining open. This supersedes the earlier development dependency in #104. Code Mode remains
disabled in production; no paid model or E2B operation was performed for this implementation.
A future stronger model remains an evaluation direction, not evidence of a completed fix.

## Context behavior

`agent.Execute` now prepares each request through a bounded run-local context policy. The task
instruction and every complete assistant-call/tool-result group remain present. Parallel result
IDs stay paired even when results arrive in a different order. Mutable argument, result, schema
and continuation byte slices are copied at the model boundary.

Under input pressure, descriptions of tools already used may be omitted while their names and
input schemas remain intact. If configured with the existing Artifact owner, older results of
at least 512 bytes are replaced progressively by small, explicit references until the full
request fits the existing configuration's byte cap. Newer results remain inline where possible.
The reference states that content is omitted and includes only an Artifact ID, full byte size,
checksum and bounded read-tool name. No URL, object-store key or truncated content is exposed.

`artifact.PublishJSON` commits host-validated JSON through existing per-file/run/file-count caps,
verified storage upload and run-fenced Artifact publication. It creates no sandbox. Upload,
validation, ownership, cancellation and commit failures cannot produce a usable reference.
Context references are cached by call ID only within this execution, so rebuilding the context
does not upload the same result again. Chat/run deletion uses the existing Artifact lifecycle.

The model sees `agent.v1.read_result` once a result has been offloaded. Reads go through the
same committed-invocation/argument-digest admission, execution budget, result persistence and
current-run authorization as other tools. The Artifact must belong to the current User and run.
Each read returns at most 256 bytes, adjusts the end to a UTF-8 boundary and exposes an explicit
next byte offset or null at EOF, plus source checksum. Missing/null/duplicate/negative/out-of-range
or interior-UTF-8 offsets fail. Reads consume existing tool-call limits; this is bounded retrieval,
not an unlimited paging mechanism or a larger context allowance. Large data may still require
Code Mode selection or a later explicitly supported workflow. A reference is not evidence that
the model has inspected its omitted content.

If complete protocol, instructions and metadata cannot fit, the run stops `budget_exhausted`
with the existing `input_tokens` reason. If reference publication fails, it stops with
`context_unavailable`. No tool result or task instruction is silently sliced or discarded.
This is deterministic compaction of metadata and result bodies, not model-generated summarization.

## Private continuation

Adapters may advertise the optional `ai.ContinuationModel` contract with an explicit provider,
model and continuation version. The same route must remain selected throughout this execution;
returned continuation provider/version must match it. Opaque bytes are deep-copied and forwarded
only within the same run/User. New runs begin with no continuation, and no public request accepts
a caller-supplied resume token. Unsupported or changed routes stop explicitly incomplete before
tool dispatch. Empty bytes and absent continuation remain distinct.

New attempt records store a digest of continuation instead of its raw state, preserving identity
checks without retaining provider secrets. The request fingerprint is also a digest. HTTP/SSE and
logs do not receive raw continuation. There is no process-crash resume or durable checkpoint.
Existing old records are not rewritten by this change; their owning Chat/run retention still
applies. Ordinary Chat checkpoint storage/invalidation and its inference path are unchanged.

The live OpenAI Chat Completions invocation adapter and the Anthropic decoder do not implement
provider-hosted continuation. They remain explicitly unsupported. Synthetic route fixtures test
copying, isolation and limits; they are not signed-provider conformance evidence. An opaque-state
context that exceeds its budget fails explicitly rather than rewriting history or signatures
without a provider-specific compaction contract.

## Integration and verification

The command entry point supplies the existing Artifact owner when object storage and sandbox
configuration are present. Agent execution still uses its existing mock route and opt-in controls;
neither this wiring nor the continuation interface enables a real model or Code Mode.
No public HTTP contract, SQL query, migration, dependency or ordinary Chat pricing rule changes.

Feature-local tests cover a real PostgreSQL run with four parallel reads and an oversized next
context, complete JSON offload and exact chunk reconstruction, cached references, cross-User/run
denial, cancellation, required-offset validation, UTF-8 boundaries and storage failures without
any VM creation. Existing normalized OpenAI/Anthropic parallel-call wire fixtures pass through
the new context builder with their provider identities and pairing intact. Additional continuation
fixtures cover route/model/User/run mismatch, private forwarding, absent/empty state, unsupported
adapters and explicit failure when opaque history cannot fit. Attempt rows are checked for raw
and base64 continuation canaries. Ordinary Chat checkpoint and HTTP regression suites are run
alongside agent, artifact and provider tests. No live service conformance is inferred from mocks.

AH5.1's local context behavior is implemented. AH5.2 accounting/settlement, AH5.3 complete run UI
and AH5.4 operational qualification remain separate issues. Paid availability still requires its
accepted billing policy; AH4.4 remains deferred rather than silently marked passed.
