# ADR 0009: Proposed Agent Run Ownership and Lifecycle (AH-ADR1)

- Status: Proposed; Go lead, product and security acceptance pending
- Date: 2026-12-09
- Related: PRD §§5, 7, 11; accepted ADRs 0001, 0004 and 0008

This is a review proposal, not an accepted architecture decision. No agent package,
schema, route or runtime is authorized by this document.

## Context

Accepted ADR 0001 makes Chat the exclusive owner of Messages and Chat-specific execution
results. `apps/api/ARCHITECTURE.md` assigns Chat history and completion policy to `chat`;
`Completion.save` reauthorizes under the Chat row lock and persists only when the claimed
generation is still pending. `message.changeHistory` takes locks in this order: optional
new `chat_requests` claim, Project Workspace key-share, Chat update, Credit, Messages and
generation, then Project Workspace activity. ADR 0008 makes `(User, idempotency key)` a
request replay identity, not an execution identity. ADR 0004 predates agent execution and
its no-queue/request-goroutine statement applies to current completions, not a future
durable agent.

## Proposed ownership and identity

If AH1 needs a distinct owner, add a cohesive `apps/api/internal/agent` domain only after
this proposal is accepted and the placement guide is extended. `agent` would own run
identity, bounded orchestration, invocation/attempt records, budget policy and run outcome.
`chat` remains the authority for Chat authorization, generation supersession and publication
of a final assistant Message. `ai` owns provider invocations; `attachment` owns its existing
image lifecycle; `storage` owns bytes. No owner may write another domain's tables directly.

Keep these identifiers distinct:

| Identity           | Proposed meaning                         | Lifetime / constraint                                                                                               |
| ------------------ | ---------------------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| Run ID             | One user-visible agent execution         | Stable across its steps; unique opaque ID, bound to canonical User, Project Workspace and Chat                      |
| Start request key  | Retry identity for one start HTTP action | Scoped as ADR 0008 requires; same key and same fingerprint replays the original response, a new key is a new action |
| Chat generation ID | The Chat answer currently owed           | Fresh for each send/edit/retry; run must capture it and publication must condition on it still being current        |
| Invocation ID      | One logical model request in a run       | Stable across attempts and settlement reconciliation                                                                |
| Attempt ID         | One actual invocation attempt            | Unique per retry; never used as the logical invocation or billing idempotency key                                   |
| Event sequence     | Order within the run's event projection  | Monotonic per run; not a timestamp or identity for external effects                                                 |

Provider request IDs and tool call IDs are correlation data, not Lambda authorization
identities. A retry that can incur provider cost needs a new attempt and idempotent accounting
under a separately accepted AH-ADR6 policy. Do not infer exactly-once execution from IDs.

## Proposed state and transition rules

Proposed run states: `created`, `running`, `cancelling`, `succeeded`, `failed`,
`budget_exhausted`, `cancelled`, `incomplete`, `superseded`; `queued` is permitted only if
admission actually queues work. Terminal states are `succeeded`, `failed`,
`budget_exhausted`, `cancelled`, `incomplete` and `superseded`; a terminal run cannot
transition again. This refines the PRD's illustrative `Created`, `Running`, `WaitingApproval`,
`Cancelling`, `Cancelled`, `Completed`, `Failed` and `BudgetExhausted` names: keep approval
states out of AH1 because approvals are not in that release. Invocation outcome distinguishes
`completed`, `failed`, `cancelled`, and `unknown`; an unknown external effect is never silently
retried.

| Current condition / race                                       | Proposed winner and required result                                                                                                                                                                                                                                    |
| -------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Start request commits; response is lost; same key repeats      | Replay same run/start result without new Credit, run or generation (ADR 0008 semantics)                                                                                                                                                                                |
| Same key, different start parameters                           | Reject as idempotency-key reuse; no second run                                                                                                                                                                                                                         |
| Two distinct starts race on one Chat                           | Serialize through the Chat history lock; each committed user action gets a distinct generation. Earlier run becomes superseded when the later generation wins                                                                                                          |
| Run finalization races with send/edit/retry                    | Both serialize on the Chat lock. Final publication checks captured generation; if stale, do not append or replace Chat history and finalize the run `superseded`                                                                                                       |
| Completion wins Chat lock before a later edit/retry            | Completion may publish once for its generation; later history change truncates/replaces as current Chat semantics dictate                                                                                                                                              |
| Edit or retry commits before old run finalization              | Fresh generation wins; old final output/checkpoint is discarded, including unchanged-prompt retry                                                                                                                                                                      |
| Request disconnect / cancellation races with final publication | For AH1 request-owned mode, disconnect requests cancellation. Whichever Chat-locked terminal operation commits first is authoritative; persist a cancelled/incomplete outcome under the captured generation only if still current. No post-terminal second publication |
| Chat or Project Workspace deletion races with run              | Deletion wins ownership removal; finalization reauthorizes under the Chat lock, finds no owned Chat and publishes nothing. Delete run content/artifacts transactionally where owned; external cleanup is retryable and idempotent                                      |
| Process loss before final commit                               | No claim of recovery in request-owned MVP. Surface incomplete if the system has an authoritative record; user may start a new paid action only under approved billing policy                                                                                           |
| Same run finalizer repeats after lost commit acknowledgment    | Detect committed finalization by stable run/generation identity and return the committed result; never append a duplicate Message                                                                                                                                      |

The proposed final publication seam is a narrow Chat-owned operation, called by the run
owner, that validates User/Chat ownership and captured generation under the Chat lock and
atomically publishes at most one final assistant Message (plus any Chat-owned checkpoint
metadata) and records publication identity. The agent package must not append directly or
hold a transaction over inference/tool work. Exact cross-domain transaction and persistence
shape remains for design review; do not add a generic event bus or Unit of Work to solve it.

### Start, disconnect, retry and future Branches

The initial run is bounded and request-owned: the request context owns execution, and a
disconnect cancels it. There is no detached run, approval wait, browser-independent
continuation or restart-recovery claim; those belong to AH7 after actual workflow/queue
contracts and AH-ADR5/AH-ADR7 acceptance. Explicit cancel is idempotent and only accepted
from the owning User while the run is nonterminal. It cancels work cooperatively; it does
not claim to undo a tool effect already issued.

Send, edit and retry retain current ordinary Chat behavior and Credit rules. Each history
mutation supersedes every active run whose captured generation it replaces. Retry of the
same prompt still creates a new generation and supersedes the old run. Branches are not in
current accepted scope (ADR 0004); if later added, a Branch receives its own Chat and run
binding and cannot inherit active execution or implicitly share run results.

## Artifacts are not image Attachments

Accepted ADR 0006 defines Attachment as a validated image linked to a Message with a
specific upload, decoding, retrieval and cleanup lifecycle. Generated documents, code,
archives and other run outputs are not Attachments and must not reuse its image metadata,
limits, MIME allowlist, upload URL or message-linking rules. Proposed general artifacts are
run-owned metadata plus private object bytes, authorized by User/Project Workspace/Chat/run,
with size/type/checksum/retention policy and idempotent post-commit cleanup. A separately
reviewed publication action may create an ordinary Chat reference; it does not convert the
artifact into an image Attachment. The owning domain for general artifacts remains
unresolved; do not create a package or table until the Go lead and security owner accept it.

## Deletion and retention proposal

Deleting a Chat or Project Workspace removes live run content, event payloads, invocation
inputs/outputs and artifact metadata in the same database ownership boundary where
possible. Object bytes and provider/executor state are cleaned after commit, idempotently
and retryably, as ADR 0001 requires for external storage. Keep only the minimum security,
accounting or audit tombstone explicitly required by an accepted retention policy; it must
not retain prompts, results, artifact bytes or a recoverable content copy. Idempotency
records keep their current ADR 0008 behavior and are not repurposed as run tombstones.
Exact retention windows, legal/accounting exceptions, event replay retention and artifact
cleanup ownership are unresolved.

## Review gates / unresolved

- **Go lead:** accept/refine `internal/agent` ownership and the Chat publication seam; extend
  `apps/api/ARCHITECTURE.md` only after acceptance.
- **Security owner:** accept run/artifact authorization, deletion and retained audit fields.
- **Product/billing owner:** accept cancellation semantics and any user-visible run outcome;
  approve AH-ADR6 before paid execution.
- **Web owner:** accept how request-owned run status and incomplete results map to UI/API.
- **Vevo counterpart / Go lead:** reconcile request-owned operation with eventual durable
  activity, lease/fencing and cancellation contract; no workflow integration assumed here.
- **ADR 0004 reconciliation:** its accepted no-queue request-goroutine rule is current
  behavior, not a ban on separately accepted bounded agent work. Any durable run or
  independent owner changes ADR 0004/architecture and requires explicit accepted amendment.

No named individual or owner acceptance was present in issues #82/#83 or the reviewed repo
docs on 2026-12-09; role ownership above is therefore pending, not inferred.
