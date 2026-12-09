# ADR 0010: Proposed Agent Run Events and Publication Races (AH-ADR5)

- Status: Accepted for internal mock-only AH1; live services and later releases remain gated
- Date: 2026-12-09
- Related: proposed ADR 0009; accepted ADRs 0001, 0004 and 0008

This proposal defines a bounded event/persistence contract for review. It does not authorize
an event API, durable replay, detached runs or a change to ordinary Chat SSE.

## Proposed event and persistence boundary

The run owner stores authoritative run state and a versioned, sanitized event projection;
events are observations, not commands or the source of truth for Chat history. Each event
has run ID, schema version, per-run sequence, kind, occurrence time and bounded payload.
Never include credentials, full prompts/results by default, signed object URLs, raw provider
continuation state or unbounded tool output. Token deltas may be transient/coalesced; terminal
state and publication result must be recoverable from authoritative state. Slow observers
must not block the run. Replay, cursor retention, payload schema and delivery guarantees are
unresolved until owner review; no exactly-once delivery claim.

For initial AH1, prefer request-scoped delivery and authoritative `GET` state if needed;
do not persist a replay journal just because the PRD lists logical Run Event entities. If a
minimal event record is accepted, it must be bounded and versioned. AH7 must separately
specify durable cursor/replay and workflow reconciliation.

## Lock and transaction constraints

Preserve the current lock order in `apps/api/ARCHITECTURE.md`: request claim (new row only),
Project Workspace key-share, Chat update lock, Credit, Message/generation rows, Project
Workspace activity. **Proposed single terminal/publication transaction, pending Go lead
acceptance:** the Chat owner starts one PostgreSQL transaction and locks Project Workspace
key-share, Chat update, then the run row (and only the existing Credit/Message/generation
rows needed by Chat publication). It reauthorizes and checks generation, then writes the
run terminal state, unique `(run_id, generation_id)` publication identity, final Message and
Chat checkpoint metadata together, delegating run-owned writes to a narrow run-owner
transaction operation. Run state therefore must be in the same database. A stale
generation writes `superseded` without a Message. Chat/Workspace deletion uses the same
ownership locks and FK/cascade for relational run content; object cleanup follows commit and
retries idempotently. After lost commit acknowledgment, read/retry by publication identity;
unknown commit remains `incomplete`, never a blind second append. Run-only cancellation uses
a conditional run-row transition; publish/history-changing operations follow Workspace →
Chat → run order to avoid inversion. Start may claim a new idempotency row first but cannot
hold a committed request claim while waiting for Chat. Keep model/tool calls,
streaming and object-store/provider cleanup outside PostgreSQL transactions. Do not execute
parallel queries on one transaction. `chat.Completion.save` is the present precedent for
reauthorizing under the Chat lock and conditional generation finalization, but its message
types and persistence operation are ordinary Chat completions, not an existing agent API.

## Transition/race matrix

| Race                                                          | Durable fact to commit                                                                               | Event / caller result                                                                                                                                                                                                                                                           |
| ------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Start claim vs same-key retry                                 | One idempotency row and one run binding, or replay of committed result                               | Same-key retry returns stored result; mismatched fingerprint rejects                                                                                                                                                                                                            |
| Two starts with different keys                                | Each accepted action has distinct request and generation identity                                    | The run attached to a no-longer-current generation becomes `superseded`; do not let its finalizer publish                                                                                                                                                                       |
| Finalizer vs Chat edit/retry/send                             | Chat-locked compare of captured generation with current generation; at most one publication identity | Winner commits first; stale result is discarded and reported superseded                                                                                                                                                                                                         |
| Finalizer vs duplicate finalizer / lost commit acknowledgment | Stable `(run_id, generation_id)` publication identity with uniqueness/conditional write              | Return/reconcile original publication; never duplicate assistant Message                                                                                                                                                                                                        |
| Cancel vs terminal transition                                 | Conditional update of run state; final publication uses the Chat → run transaction above             | **Recommendation pending product/web acceptance:** cancel on nonterminal run records cancellation and cooperatively stops work; cancel after any terminal state returns the already committed terminal outcome unchanged (idempotent success), with no new event or publication |
| Disconnect vs explicit cancel                                 | Same cancellation intent path for request-owned execution                                            | Stop admission, cancel active call; response stream loss is not proof that cancellation persisted                                                                                                                                                                               |
| Delete vs finalizer                                           | Chat ownership lock/authorization plus cascade for DB-owned live content                             | Deletion prevents later publication; post-commit external cleanup can retry without restoring content                                                                                                                                                                           |
| Artifact upload vs run terminal/deletion                      | Artifact authorization and ownership check at publication; cleanup state remains retryable           | Never expose an orphan or let a late upload republish into a deleted/superseded Chat                                                                                                                                                                                            |
| Event write vs state transaction failure                      | State is authoritative; no event claims a transition that did not commit                             | Event projection is committed with its state change or derived/reconciled; exact method unresolved                                                                                                                                                                              |
| Slow/disconnected observer vs run                             | Observer has no ownership of execution outcome                                                       | Buffer is bounded; request-owned disconnect cancels AH1 execution, whereas later durable mode must define observer independence                                                                                                                                                 |

## Cancellation, deletion and output rules

Cancellation stops new steps and propagates context cancellation to current inference or
executor. Do not claim that a dispatched side effect was undone. An operation with uncertain
external outcome remains `incomplete`/unknown and cannot be blindly retried. In AH1 the
request owns the run, so disconnect cancels by requirement in issue #83; detach/approval and
observer-independent execution are AH7 gates.

Chat deletion prevents subsequent publication by reauthorization and Chat lock. Remove
database-owned events/results/artifact metadata with the owning Chat/run transaction when
possible. Delete external objects after commit and retry cleanup idempotently. If a tombstone
is necessary to fence delayed workers, the current proposal is a non-content tombstone for at
most 7 days (ADR 0009); owner acceptance must confirm its fields, expiry and privacy behavior.
Do not preserve content merely to simplify replay.

## Open owner decisions

- Go lead: accept/refine the proposed same-database terminal/publication transaction, lock
  order, FK/cascade and lost-acknowledgment handling; update placement guidance only after
  acceptance.
- Security owner: event payload allowlist, artifact access, tombstones and retention.
- Product and web owners: accept/refine idempotent cancel-after-terminal response, incomplete
  result UI and API semantics; ordinary Chat SSE remains unchanged.
- Vevo counterpart: later durable event/lease/fencing contract; this proposal makes no
  workflow or queue capability claim.
- ADR 0004: current request goroutine remains authoritative for existing Chat. Any detached
  event observer or restart recovery requires an explicit accepted amendment and AH7 evidence.

These roles were not individually named or accepted in the reviewed issue/repository sources.

## Acceptance scope

On 2026-12-09, the repository owner explicitly accepted ADRs 0009–0014 in the
implementation session for internal mock-only AH1, including lifecycle, authorization,
retention, inference and finite mock budgets. This supersedes pending-acceptance language
below only within that scope. Recommendations remain gated for live services, paid tests,
pricing, executor selection and Vevo integration. Historical proposal wording records the
reviewed design; it is not evidence of implemented behavior or real-service conformance.
