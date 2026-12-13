# Lambda Go Backend Architecture

Ownership and placement guide for `apps/api`. `.golangci.yml` (depguard, forbidigo, revive,
sloglint, containedctx, gochecknoglobals, gochecknoinits) and Go's `internal/` rule enforce
the import boundaries and coding conventions; this file covers what they cannot.

Be strict about ownership and dependency direction, flexible inside those boundaries. Do not
create empty packages, interfaces or files for a target layout. If a rule here conflicts with
correctness or the current code, raise it with evidence instead of silently deviating.

## 1. Lambda decisions

- **Titles.** `chat` generates a Project Workspace's title from its first Chat (GO-08) and saves
  it through `project.SetGeneratedName`. `project` owns the name and `name_source`: Users may
  rename at any time, and an automatic title only replaces the default name (ADR 0007).
- **Starting a Chat.** `chat` owns `Start`, which creates a Project Workspace (through
  `project.CreateTx`), its first Chat and first Message in one transaction, because `chat`
  already depends on `project`. `chat` likewise marks Project Workspace activity through
  `project.TouchTx`.
- **Credits.** Every operation that will produce an AI response (start, send, edit-and-resend,
  retry) spends one Credit with `usage.ChargeTx` inside its own transaction, so the Credit is
  spent exactly when the history change commits. Title generation is free. There are no
  refunds, as in the TypeScript API. Each of these accepts an `Idempotency-Key` recorded in
  the same transaction (ADR 0008) and starts a new generation (below).

### Chat history concurrency

**Order.** Messages are ordered by `messages.position`, unique per Chat and assigned as the
next position while the Chat's row is locked. Edit and retry truncate with `position > n`.
Message IDs are random and timestamps can tie, so neither orders a Chat.

**Lock order.** Every transaction that changes Chat history takes locks in this order, and
any new operation touching these rows must keep it. `chat.changeHistory` owns steps 1 to 3
and 6: an operation passes it a plan that validates under the Chat lock with read-only
access and returns one change. `chat.commitChange` then spends exactly one Credit, applies
the change and starts the generation (steps 4 and 5); `Start` calls it on its uncommitted
Chat. A test in `internal/chat` fails if anything else charges, writes prompt Messages, holds or
touches the Workspace. `Completion.save` alone writes terminal answers and checkpoints.

| #   | Lock                                           | Taken by                            | Waits only for                                       |
| --- | ---------------------------------------------- | ----------------------------------- | ---------------------------------------------------- |
| 1   | `chat_requests` row (new insert only)          | keyed requests (`ClaimChatRequest`) | the same key's first request, at most 3 s (ADR 0008) |
| 2   | `project_workspaces` row, `FOR KEY SHARE`      | `project.HoldTx`                    | a Project Workspace delete                           |
| 3   | `chats` row, `FOR UPDATE`                      | `LockOwnedChat`                     | other history changes to this Chat, a delete         |
| 4   | `credit_usage` row                             | `usage.ChargeTx`, in `commitChange` | the User's other Credit-spending changes             |
| 5   | `messages` rows, `chats.pending_generation_id` | the change, in `commitChange`       | nothing new: the Chat lock covers them               |
| 6   | `project_workspaces` row, `FOR NO KEY UPDATE`  | `project.TouchTx`, last             | other changes in this Workspace, a rename            |
| 7   | `agent_runs` row                               | `agent`, after Workspace and Chat   | finalization/attempt recording for the same run      |

### Agent runs and Chat publication (accepted for internal mock-only AH1)

`agent` owns run, step, invocation/attempt and authoritative invocation-result rows.
`chat` owns Chat authorization, publication generations and assistant Messages. To avoid
an import cycle, `agent` is the initiating service and depends on `chat`; it begins the
transaction, calls narrow Chat-owned `...Tx` operations, then performs its own writes with
agent queries bound to that same transaction. Chat never imports `agent`, and neither
owner writes the other's tables. This is the accepted initiating-owner transaction pattern,
not a generic transaction abstraction.

Agent start and final publication take locks in this order: a newly inserted
`agent_start_requests` row (only while uncommitted, with `chat_id` unset), Project Workspace
`FOR KEY SHARE`, owned Chat `FOR UPDATE`, then the run row. A duplicate start locks/reads its
committed request only to replay and takes no later lock. The Chat operation authorizes the
canonical User and Chat and captures or compares the current publication generation before
agent writes. Existing send/edit/retry locks the Workspace then Chat and clears the active
agent generation fence; a later run operation records the stale run as `superseded`. Agent
must never lock a run and then request a Chat lock. Workspace deletion
cascades through Chat to every run and child record. Start-key replay first locks/reads the
existing request without taking later locks; a deleted Chat has deleted its dedupe record,
so replay cannot recreate it. No run-owned content survives Chat deletion.

Agent generations are publication fences only: starting one neither inserts a prompt
Message, claims an ordinary completion, nor charges Credits. Finalization is the one
cross-owner transaction: agent locks Workspace and Chat through the Chat operation, then
locks the run, conditionally records its sole terminal outcome/publication identity and asks
Chat to append one result only if the captured generation is current. Stale finalization
records `superseded` without a Message. A retry after uncertain COMMIT checks the stable
run/generation publication identity and returns the committed result; it does not append
again. Model/tool calls and all other external I/O remain outside transactions. A result
that is absent or cannot be reconciled remains explicitly incomplete/unknown.

Synchronous execution claims a run durably before its first inference. Duplicate Execute
calls only read the current run; they cannot take over a claimed execution. A process crash
after the claim leaves the run unrecoverable in this mock-only slice; there is no automatic
retry or lease expiry.

Native read-only mock tool dispatch uses a second, per-run admission cap and a durable
`reserved`/`completed` result record keyed by the committed invocation and logical call.
Admission commits before backend work; result commits after output validation. A lost
admission acknowledgement leaves a reservation that is never reclaimed, because backend
work may have started. A lost result acknowledgement returns an unconfirmed outcome; an
authorized exact call can replay a committed result without rerunning the backend. This is
bounded local admission for the read-only mock, not an external-effect journal, retry engine,
or crash-recovery guarantee. Expired tool contexts cannot publish output. MCP adapters must
reuse this boundary when introduced; external writes remain disabled.

Policy corpus (AH2.4, local). `internal/agent/policy_*_test.go` holds one table of adversarial
rows that `TestPolicyCorpus` runs against both the native mock and the local MCP fixture
connector (`TestMCPFixtureServer` modes) through `DispatchTool`. Rows cover spoofed
user/run/invocation/attempt/call/scope identities, uncommitted or digest-mismatched calls,
revoked or superseded runs, wrong config versions and foreign tools, model-supplied
owner/repo/ref/path, malformed/duplicate/NUL/oversized input and output, malicious MCP
metadata and paging, fan-out and deadline/budget limits. Every row asserts fail-closed errors,
the backend invocation count, no completed execution row for a denial, and no credential
canary or payload in logs, errors or stored results; discovery, disabled effect classes and
concurrent admission have their own tests. A later entry point (Code Mode bridge, durable
activity) assigns `policyScenario.entry` and reuses the rows unchanged. Known limits: backend
output is released as received, so a native backend that emits duplicate JSON keys is
accepted (MCP output is re-encoded); a reservation consumed before a metadata or budget
denial is not reclaimed. The corpus itself contacts no service; the real-connector row is
covered by the authorized #94 live smoke below.

Code Mode (AH4, internal opt-in). `agent` owns the bootstrap, frame decoder, capability and
nested-call admission. `SetCodeSandbox` registers the sandbox owner and run releaser before
requests; production does not enable it. The bounded `codemode` tool is added to the internal
mock catalog only when explicitly configured. `sandbox.ExecRequest.Exchange` carries trusted
host callbacks over envd stdin/stdout; only the E2B adapter knows Connect `SendInput`. Callbacks
honor the execution deadline; callback/protocol/input-cap failures abort execution and tear
down the VM. No generated code executes in Go or a host JavaScript process.

The capability is request-local, bound to the persisted User/Workspace/Chat/run/generation,
parent invocation/attempt/call and actual allocation. Every frame checks current authority,
capability, sequence, operation, frame/transcript/call budget and allocation; closing the
session or terminating/superseding the run revokes admission. No HTTP callback/network exception.
The guest can forge all frames, including claimed return values, but cannot choose trusted
identities or acquire a stronger tool. Only selected JSON enters model context, after runtime
exit, confirmed VM destruction and publication reauthorization.

`agent_nested_calls` records the host-generated logical call ID, sequence, parent and canonical
argument digest before nested dispatch. Its transaction follows Workspace/Chat/run lock order
and commits before calling `DispatchTool`; the shared dispatcher verifies the record against a
reserved parent execution and reuses existing bounded reservation, output validation and result
commit. Nested calls consume the parent's existing four-execution budget. There is one Code Mode
admission per run (including failure); three nested calls maximum, no recursion or external writes.
Exact completed parent replay uses its committed selected result without recreating a VM.
Nested identities persist for correlation, not process recovery: there is no replay of time,
randomness, live discovery or a guest process after failure. Direct tools remain available;
fallback is an explicit new run/choice, never an automatic uncertain re-execution. See ADR 0016
and `docs/research/agent-harness-ah4-code-mode.md` for actual evidence and evaluation limits.

Evaluation preparation (AH4.4). The internal-only `evaluation-v1` configuration is gated by
`SetEvaluationTools`, which production does not call. It exposes one deterministic synthetic
records tool and permits four model invocations with separately bounded input/output, while
ordinary mocks retain their original two-invocation caps. Migration 00019 raises only the table's
step ceiling; owner validation selects the configuration-specific bound. The paid test runner
requires a separately approved manifest hash and clean source commit, reserves worst-case model
cost before I/O, halts on uncertainty and creates an atomic one-pilot claim. Synthetic controls
are not model-quality evidence. See `docs/research/agent-harness-ah44-evaluation-plan.md`.

The OpenAI adapter's semantic `Invoke` path reuses the bounded SSE decoder through the existing
explicit SDK configuration. It has no retries, refuses redirects and unsupported continuation,
validates history and bounds request/response bytes. Stable provider-safe tool aliases map only
against the exact request catalog. No public agent route wires a real model by this change;
Chat/title text streaming remains separate from semantic invocation.

AH5.1 context policy is request-local to `agent.Execute`. The owner explicitly deferred AH4.4
qualification as a dependency for AH5 development on 2026-12-10; this does not enable production
Code Mode or authorize a paid evaluation. Every invocation retains the task and complete
assistant-call/tool-result groups. Previously used tool descriptions can be omitted under input
pressure, but names and schemas remain. When an artifact owner is configured, older large tool
results become explicit committed references before newer results; neither raw bytes nor protocol
groups are truncated. `artifact.PublishJSON` reuses Artifact caps, verified upload and run-fenced
commit without allocating a VM. `agent` calls this owner and never writes its rows or object keys.
The bounded `agent.v1.read_result` tool appears in model context after offloading and enters
`DispatchTool` like every other read, enforcing current authority, same User/run ownership, fixed
256-byte UTF-8 chunks and the existing execution budget. With no artifact owner or no safe fit,
context construction fails explicitly. `cmd/api` supplies the existing Artifact owner when R2
and E2B are configured; it does not enable Code Mode.

Opaque continuation lives only within that execution and is copied into the next request for
the same User/run and adapter-advertised provider/model/version route. Unknown or changed routes
end explicitly incomplete before dispatch. Only a continuation digest enters new attempt records;
raw state is not persisted, logged or projected into HTTP/SSE. Without a provider-specific
compaction contract, an oversized context carrying opaque state fails rather than rewriting it.
The optional `ai.ContinuationModel` contract is exercised by synthetic fixtures; the live OpenAI
adapter and Anthropic stream decoder still do not support hosted continuation/resume. Ordinary
Chat checkpoint selection/invalidation and text-stream callers remain owned by `chat`.

GitHub MCP adapter (AH2.3, local; `internal/agent/connector.go`). The adapter targets the real
`github-mcp-server` v2.3.0 (commit `c6b62954`), launched as
`stdio --read-only --tools issue_read,get_file_contents`. Nothing wires it in production yet.

- Identity: `initialize` must report name `github-mcp-server` and version `v2.3.0` (with the
  `v`).
- Catalog pinning: `tools/list` must be one page with exactly `issue_read` and
  `get_file_contents`. The SHA-256 of each full tool object (name, description, input/output
  schema, annotations, icons, title, `_meta`; encoding/json of the SDK `mcp.Tool`, sorted keys)
  must equal the digest in `pinnedGitHubToolDigests`. Any difference fails closed. The capture
  is committed as `testdata/github-mcp-v2.3.0-tools.json` and a test recomputes the pins from
  it. Frames are capped at the 32 KiB result limit; the real catalog (about 16 KB compact) fits
  and a test checks that. The upstream schemas are never shown to the model, which sees only the
  narrowed registry descriptors (`issue_number` 82 / `path` README.md).
- Host-derived arguments: the model supplies one fixed value and nothing else. The host sends
  `{"method":"get","owner":"Glioh","repo":"lambda","issue_number":82}` and
  `{"owner":"Glioh","repo":"lambda","path":"README.md","sha":"ee4fdf5a…"}`. Method, ref, sha,
  fields and pagination are never forwarded from the model.
- Output: text blocks, plus an embedded text resource only for `get_file_contents` whose URI is
  exactly `repo://Glioh/lambda/sha/<pinned sha>/contents/README.md`. Blob resources, resource
  links, images and everything else are rejected. Results are normalized to
  `{"content":[{"type":"text","text":…}]}`; `structuredContent` and `_meta` are dropped. The
  32 KiB cap and NUL/UTF-8 checks apply.
- Binary pinning: `newPinnedGitHubMCP(token, executable, sha256)` takes an absolute, clean path
  from trusted configuration (no PATH lookup) and a lowercase hex digest, and hashes the file
  before every launch, refusing a mismatch. The check and the exec are not atomic (TOCTOU): a
  writer to the executable or its directory can still win the race, so keep both writable only
  by the trusted operator. The child environment is only `GITHUB_PERSONAL_ACCESS_TOKEN`; on
  Windows `os/exec` appends `SYSTEMROOT` itself, which the Go runtime needs.

Live smoke (owner-authorized only). Passed once on 2026-12-09T21:52Z: server
`github-mcp-server/v2.3.0`, binary SHA-256 `8ef05e67…758429`, one run, two released read
calls (issue 82 `get`, README.md at `ee4fdf5`), 1.2 s total, $0; the fine-grained token
(Glioh/lambda only, Contents/Issues read) was deleted locally after the run. `TestGitHubMCPLiveSmoke`
skips unless `LAMBDA_GH_MCP_SMOKE=1`, `LAMBDA_GH_MCP_BIN` (absolute), `LAMBDA_GH_MCP_SHA256`,
`LAMBDA_GH_MCP_TOKEN_FILE` and `TEST_DATABASE_URL` are all set. It requires a `github_pat_`
token (otherwise it fails before launching), makes one run with two `DispatchTool` calls (issue
82, README.md), asserts the issue title `[AH] Agent harness`, no comment array, the README
heading read from `git show ee4fdf5:README.md`, no token in logs/rows/results and under 30 s, and
logs only IDs, digests, sizes and durations. `TestGitHubMCPBinaryIdentityAndCatalog` (needs only
`LAMBDA_GH_MCP_BIN` and `LAMBDA_GH_MCP_SHA256`) launches the binary with a placeholder token
and runs `Validate` only.

```sh
cd apps/api
TEST_DATABASE_URL=postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable \
LAMBDA_GH_MCP_SMOKE=1 LAMBDA_GH_MCP_BIN=/abs/path/github-mcp-server \
LAMBDA_GH_MCP_SHA256=<digest> LAMBDA_GH_MCP_TOKEN_FILE=/abs/path/token \
go test -count=1 -v -run '^TestGitHubMCPLiveSmoke$' ./internal/agent
```

Foreign-key checks take `FOR KEY SHARE` on the referenced row: inserting a Message on the
Chat (already locked at step 3), the first Credit charge and a new key record on the
`users` row. A Project Workspace delete locks the Workspace, then cascades to its Chats,
their Messages, Attachments and `chat_requests`; it conflicts with step 2, so it waits for
running history changes, and changes that start after it find nothing (404). A rename takes
only the Workspace row. Holding the Workspace with `KEY SHARE` rather than updating it first
keeps independent Chats of one Workspace from waiting for each other until step 6; measured
with 8 Chats in one Workspace, it raised throughput from about 650 to 750 sends a second.
All of a User's changes still take turns at step 4, so that limit is per User, not per Chat.

Step 1 is safe before step 2 only because the claim inserts a new row: its `chat_id` is NULL
and uncommitted, so a delete's cascade cannot find it. A transaction that changes Chat
history must never hold a lock on a _committed_ `chat_requests` row while it takes a later
lock: that row names a Chat, the delete reaches it last through its cascade, and the two wait
for each other. Reusing an expired key once did this (it took over the old record in place);
expired records are now deleted before the transaction, and a claim that meets any committed
record only locks it to replay it, which takes no further lock. The pre-transaction cleanup
uses `SKIP LOCKED` throughout, so it never waits. `docs/research/go-backend-correctness-audit.md`
has the full lock graph and the reproduction.

Deleting a User is not offered yet, and a plain `DELETE FROM users` deadlocks with a running
first charge: it holds the `users` row and cascades to the Chat (step 3), while the charge's
foreign-key check waits for the `users` row. Account deletion must first delete the User's
Project Workspaces, which follows the order above, then the User.

**Generations.** Every Credit-spending change (start, send, edit-and-resend, retry) sets
`chats.pending_generation_id` to a new UUID at step 5. It names the answer the Chat is
waiting for; one Credit pays for one generation. No transaction stays open across AI
inference or streaming, so GO-08 must:

1. Read `pending_generation_id` and the history in one short transaction holding the Chat
   lock, and refuse to answer when it is NULL (nothing is owed, so no free answers).
2. Run inference with no transaction open.
3. Store the answer in a second short transaction holding the Chat lock, with
   `UPDATE chats SET pending_generation_id = NULL WHERE id = $1 AND pending_generation_id = $2`,
   inserting the answer only if that updated a row.

A newer change supersedes every older attempt, even a retry of the unchanged prompt, which
the prompt's `id`, `updated_at` and position cannot detect. Clearing in the same statement
stores at most one answer per generation, and deleting the Chat discards any attempt.

**Sidebar pages.** `GET /api/projects` pages by `(updated_at, id)`, newest first.
`updated_at` only moves forward: activity and renames set it to
`greatest(updated_at, clock_timestamp())`. Not `now()`, which is when the transaction began:
a history change that waited for a lock would write a time older than a change that
committed while it waited, and a Workspace already listed could fall behind the cursor and
be listed again. So a Project Workspace active during paging jumps ahead of the cursor: it
can be missed by later pages but never listed twice, and untouched ones are each listed once. Clients refetch from the
first page after any change they make or observe, and key merged pages by `id` (GO-10).

## Sandbox boundary (AH3.1, ADR 0015)

`internal/sandbox` is a new cohesive owner because a sandbox has its own lifecycle, durable
records, caps and failure handling that fit neither `agent` (run/step/invocation state) nor
`storage` (bytes). It depends on neither `agent` nor `httpapi`; `agent` depends on it only
through the `agent.RunReleaser` interface (`SetRunReleaser`), called after a run becomes terminal
(including cancellation and supersession). The E2B adapter, the only importer of
`connectrpc.com/connect`, lives in `internal/sandbox/e2b` like `ai/openai`; its generated envd
client is private under `e2b/internal/envd` (`npm run generate:e2b`, drift check
`npm run check:e2b`, protos vendored in `e2b/proto` with the Apache-2.0 license and source commit).
`sandbox/sandboxtest` holds the in-memory fake. Nothing wires a model-facing tool, route or
Code Mode path; `cmd/api` only constructs the service when `E2B_API_KEY` and `E2B_TEMPLATE_ID`
are both set and registers it as the run releaser.

- **Scope.** `Service.Exec(ctx, runID, ...)` reads the run's canonical User and status from
  persisted state (`agent_runs` joined to its Chat and Workspace); arguments never name a User or
  sandbox. Only `running` runs may use a sandbox. A run is allocated at most one sandbox for its
  lifetime (unique `sandbox_allocations.run_id`): no reuse, no replacement, no cross-User sharing,
  and an allocation whose `user_id` no longer matches the run's owner is refused.
- **Allocation record.** The row (`allocating`) is committed before the provider create call,
  carries the allocation ID as the E2B `Idempotency-Key`, and the sandbox is tagged
  `lambda_run_id`, `lambda_user_id`, `lambda_env`. It becomes `active` with the provider ID after
  create, `create_failed` on a definite refusal, `cleanup_pending` when the outcome is unknown or a
  destroy failed, and `destroyed` only after the provider confirms (204/404). The table has no
  foreign keys on purpose: deleting a Chat must not erase the only record of a possibly live
  sandbox. No transaction spans a provider call.
- **Teardown.** `ReleaseRun` (run terminal/cancel/supersession) kills in-flight commands then
  destroys. A cancelled command is killed by the adapter (`SendSignal` by exec tag; closing the
  stream alone leaves the process running), then the Service destroys the sandbox. A failed destroy
  is returned (`ErrDestroyFailed`), logged by class and kept `cleanup_pending`; the sweeper (below)
  retries it. A crashed Lambda leaks at most the 300 s sandbox timeout (E2B kills on timeout).
- **Lease, expiry and sweeper (AH3.3, `sweep.go`, migration 00016).** `expires_at` mirrors the
  provider timeout (`min(run budget, 300 s)`), never longer. `cleanup_attempts`, `next_cleanup_at`
  (retry backoff and the sweeper's lease) and `end_reason` (why teardown began: `released`,
  `command_failed`, `sandbox_lost`, `no_credential`, `expired`, `create_unknown`,
  `create_not_recorded`, `shutdown`) are durable. `Service.RunSweeper` is an in-process loop (no job
  queue; every API instance may run one) on a 30 s jittered interval. `ClaimDueSandboxAllocations`
  is one statement (`FOR UPDATE SKIP LOCKED` plus a `next_cleanup_at` lease), so no transaction is
  open during a provider call. The lease covers the bounded provider call and outcome recording
  for each batch, preventing concurrent sweepers from handling the same row. It leases `cleanup_pending`
  rows whose backoff elapsed, `active` rows past `expires_at` or whose run is no longer `running`
  (a missed release), and `allocating` rows (or provider-less pending rows) older than 2 min. Each
  is destroyed with a bounded call; `destroyed` is recorded only on confirmed 204/404, otherwise
  the row stays `cleanup_pending`, `cleanup_attempts` rises and the next try is 5 s doubling to a
  5 min cap with jitter. At 5 failed attempts an alert-level log line (`alert=true`) is emitted. A
  second step lists provider sandboxes tagged `lambda_env` and destroys any whose run has no
  allocation, whose allocation is terminal (`destroyed`/`create_failed`) or names a different
  sandbox, e.g. an unknown create outcome that completed later; sandboxes without a parsable run
  tag, or of another environment, are left alone. Batches, concurrency, per-call timeouts and
  orphan counts are bounded.
- **Outcomes, never false success.** A command whose provider reports `not_found`/`no_credential`
  (after a restart the in-memory envd token is gone) or whose sandbox `Inspect` shows gone or not
  running returns `ErrSandboxLost`, destroys the remnant and records the reason. A later command on
  that run gets `ErrSandboxLost` or `ErrSandboxExpired` (an expired sandbox is destroyed by the
  sweeper or on use), never a new sandbox: a run's one sandbox is never replaced, resumed or
  snapshot-restored. A command timeout destroys the sandbox and returns a deadline error alongside
  its partial `ExecOutcome`; an output cap remains an explicit `too_large` outcome. A
  cancelled run's in-flight command is `stopped`/`cancelled`, never `completed`. `RunOutcome(err)`
  maps these errors to the run terminal write the caller should make: cancellation → `cancelled`;
  deadline/budget → `failed`/`deadline`; lost or expired → `incomplete`/`sandbox_lost`; failed
  destroy → `incomplete`/`sandbox_cleanup_failed`; unavailable → `incomplete`/`sandbox_unavailable`.
  Nothing calls it yet because no model-facing tool exists; the first caller (AH3.2/AH4) must
  finalize through it. "Recovery" means only a new run from committed inputs and the pinned
  template; the boundary has no process, snapshot or pause/resume recovery.
- **Shutdown.** `cmd/api` cancels and joins the sweeper after the HTTP server drains (in-flight
  commands are cancelled and destroy their own sandbox), then `Service.Shutdown(ctx)` (20 s) stops
  admission, kills running commands and destroys the sandboxes this process created and still owns.
  In-progress creates are fenced as cleanup-pending without waiting for their provider call; a
  late response cannot activate that allocation and destroys the sandbox instead.
  A sandbox not confirmed gone stays `cleanup_pending` and due immediately for the next start's
  sweeper; the pool is closed afterwards.
- **Caps.** Wall time `min(remaining run budget, 300 s)` at create and per command; stdout+stderr
  capped in the Go stream reader (the process is killed and the outcome is `too_large`, with the
  kept prefix reported, never silently truncated; frames above 1 MiB are `too_large` too);
  concurrent commands per run (default 2). **CPU-time and process-count quotas are not enforceable
  at the E2B boundary** (AH0.3 measurement; the guest user can be root), so they are not claimed
  and not imitated with guest `ulimit`. The VM (2 vCPU / 512 MiB), deny-all egress,
  `allowPublicTraffic=false` and `exposeLocalhostPorts=false` are enforced by E2B at create.
- **Secrets.** `E2B_API_KEY` is only in `config.E2B` and the adapter; the per-sandbox envd token
  is held in adapter memory, dropped at destroy, and absent from the interface, records, logs and
  errors (errors carry an operation, class and HTTP status only). After a restart the token is
  gone, so the next command on a still-active allocation fails (`no_credential`) and the sandbox is destroyed.

## Durable runs and the job queue (ADR 0017)

Temporal is the workflow engine and job queue. `internal/durable` is its only importer
(depguard). It owns the client/worker lifecycle, the `agent.run.v1` workflow, versioned activity
adapters and maintenance Schedules; it writes no table. `agent` owns the durable operations in
`agent/durable.go` (`PrepareDurable`, `ClaimDurable`, `StepDurable`, `DispatchDurable`,
`FinishDurable`), migration 00022 (`agent_durable_runs`, `agent_durable_attempts`) and the
replayable projection in `agent/observe.go`. No owner imports `durable`.

- **Payloads.** Workflow and activity payloads carry identifiers, epochs, step numbers and
  classes only; a codec rejects any payload over 2 KiB and activity failures carry only a class.
  Tasks, model output and tool results live in PostgreSQL, so Chat deletion still erases them.
- **Identity and fencing.** Workflow ID `agent-run/<run>` (reject-duplicate, use-existing): one
  execution per run. `ClaimDurable` takes the request-owned execution claim and advances
  `agent_durable_runs.epoch` under the Workspace, Chat, run lock order; every step checks the
  epoch, and starting a model attempt re-checks it under the durable row lock. A run claimed by a
  request first can never become durable, and vice versa.
- **Steps.** Each activity rebuilds context from the first completed attempt of each earlier step
  and the completed tool results, with a deterministic invocation ID and deadline, so a retry has
  the same step fingerprint. A committed result replays without a model call. A `started`
  attempt without a recorded result is marked `unknown`; at most two invocations per step, and
  retries consume the run's invocation budget. Context is offloaded to Artifacts under
  identities derived from the run and call (`artifact.PublishJSONOnce`), so a retried step
  republishes nothing; opaque continuation is stored in `agent_durable_continuations` with its
  attempt and reloaded, digest-checked and route-bound, by the next step (ADR 0017 amendment).
- **Tools.** `DispatchDurable` reuses `dispatchCalls`/`DispatchTool`; completed calls replay. A
  reservation without a result is an unknown effect: the run ends `incomplete/tool_effect_unknown`
  and the call is never re-executed (AH7.2 adds per-effect-class reconciliation).
- **Code Mode and sandbox.** Dispatch hands a Code Mode call to its own `agent.v1.code`
  activity (`CodeDurable`), which records the guest's inputs (code/bootstrap digests, runtime,
  PRNG seed, frozen clock) in `agent_durable_code_executions` before any sandbox work and pins
  them in the guest. After a crash the call replays, retries once if no sandbox was ever
  allocated, or ends `incomplete/code_effect_unknown`; `agent.v1.release` destroys a terminal
  run's sandbox when the workflow closes. Both are behind `workflow.GetVersion("agent-effects")`.
- **Billing.** With `AGENT_DURABLE_MODEL` and its rate card set, detach freezes a quote on the
  durable run; `agent.v1.reserve` creates the AH5 hold, every model attempt and Code Mode
  execution is admitted under a stable operation ID before I/O, and `agent.v1.settle` settles
  once from committed facts when the workflow closes (unknown usage stays pending; platform
  faults are waived). A resolved approval extends the hold's dispatch window by up to five
  minutes, keyed by the approval (`usage.ExtendAgentDispatch`); ceiling and prices never change.
- **Worker loss.** Worker shutdown cancels an activity with cause `ErrExecutorLost`;
  `finishInterrupted` then records nothing and Temporal retries the activity on another worker.
  Workflow cancellation cancels normally and the workflow finalizes `cancelled` in a disconnected
  context. Cancel commits in PostgreSQL first, then `CancelAgentRun` is delivered.
- **Reconciliation.** The `reconcile_agent_runs` job starts durable runs whose start was lost and
  finalizes `incomplete/workflow_lost` runs whose workflow closed or vanished.
- **Maintenance.** With `TEMPORAL_ADDRESS` set, `cmd/api` starts none of the object deletion,
  attachment, artifact, sandbox or billing loops; `cmd/worker` registers one Schedule per job
  (overlap Skip) instead: `object_deletions` (1 min), `attachment_sweep` and `artifact_sweep`
  (hourly expiry), `attachment_orphan_sweep` and `artifact_orphan_sweep` (daily backstop),
  `sandbox_sweep`, `agent_billing_reconcile` and `reconcile_agent_runs`. Without Temporal the
  in-process loops remain. Sandbox `Shutdown` stays in `cmd/api`.
- **HTTP.** `POST /api/agent-runs/{runId}/detach` (202) prepares and starts a durable run;
  `GET /api/agent-runs/{runId}/observe` streams `agent.event.v1` with monotonic `id`s derived
  from committed rows and resumes from `Last-Event-ID`; observers never block workers and a
  browser disconnect does not cancel a durable run. `AGENT_DURABLE_ENABLED` requires
  `TEMPORAL_ADDRESS`; routes stay engineering-only. `agent.DurableModelFor` runs scripted
  scenarios on the mock model and other requests on the configured live adapter (none by default).
- **Production Temporal.** Durable mode requires persistent Temporal: history and visibility
  in a durable store (PostgreSQL 12+ via `temporal-sql-tool` schema setup and upgrade on every
  server upgrade, or Temporal Cloud), a dedicated namespace with explicit retention (7 days, the
  payload rule makes longer retention unnecessary), backups of the Temporal database, and TLS
  plus per-namespace credentials on the frontend. The in-memory dev server loses every open
  workflow on restart and is for tests only. `compose.yaml` profile `temporal-persistent`
  (frontend 57234, namespace `lambda`, 168 h retention) is the local reference setup;
  `TestPersistentTemporalSurvivesServerRestart` restarts it while a workflow waits.
- **Tests.** `internal/durable` tests need `TEST_TEMPORAL_ADDRESS` (compose service `temporal`,
  port 57233, namespace `lambda-test`) and `TEST_DATABASE_URL`; they skip otherwise.

ADR 0004's no-queue rule remains true for ordinary Chat completions only.

## Artifact transfer and publication (AH3.2, ADR 0015)

`internal/artifact` is a small new owner rather than an extension of `internal/attachment`.
Attachments are User-uploaded, image-only, direct-PUT and Message-linked; their validation and
lifecycle must stay unchanged. Artifacts are run-generated, host-pulled, multi-type and run-owned,
with a different lifecycle (pending/committed/incomplete) and different authorization (persisted
run state). `artifact` depends on `sandbox` (file transfer), `attachment` (read one authorized
image) and `storage`; none of them import it. `attachment` gained one additive read,
`ChatFile`. `cmd/api` owns the artifact cleanup loop when R2 and E2B are enabled.
Retrieval is service-level (`Get`, `List`, `Read`) and owner-only; the first HTTP consumer
adds its route and generated contract.

- **Sandbox side** (`sandbox/files.go`, optional `FileProvider` on the provider, E2B in
  `e2b/files.go` over envd `/files` and the filesystem `Stat` Connect call). Fixed roots
  `/home/user/input` and `/home/user/output`; callers pass relative paths, `ConfinePath` refuses
  (not normalizes) empty, absolute, `.`/`..`, `//`, backslash, `%`, control characters, invalid
  UTF-8, depth over 8 and over-long names. `OpenOutput` stats the output root, every parent and the
  file (no symlink following) and refuses anything but directories above a regular file. The guest
  can still swap a file between stat and read, so byte validation never trusts the stat.
- **Inputs** (`CopyInput(userID, runID, attachmentID)`): User and Chat come from the persisted running
  run; the authenticated owner explicitly selects one ready, owned Attachment linked to a
  Message of that Chat. Never enumerate Chat history or accept model-selected input IDs.
  `artifact_inputs` records the selection and checksum before transfer; per-run file/byte caps
  include failed transfers, and a retry must match the original checksum.
  The destination is `<id>.<ext>` under the input root. Bytes are read host-side from R2 and
  written through the provider; no URL, key or credential enters the sandbox, and no URL is fetched.
- **Outputs** (`Publish(runID, outputs)`): read with a per-file cap and the remaining run cap
  (`io.LimitReader(limit+1)`, so oversize reports `too_large`/`run_too_large`, never truncates),
  SHA-256 over the bytes, archive magic rejection (zip, gzip, bzip2, xz, zstd, 7z, rar, tar,
  lz4, cab, ar, rpm, cpio) before type checks, extension allow-list (txt, log, md, csv, json, png,
  jpg, webp, pdf) whose content must then match (UTF-8 without control characters, valid JSON,
  magic bytes). Nothing is ever extracted. Optional expected SHA-256 and content type reject on
  mismatch.
- **Commit protocol.** In one short transaction, the run row is locked `FOR NO KEY UPDATE`
  (proving the run is `running` and serializing count/size caps), caps are checked and a `pending`
  `artifacts` row with the opaque key `u/<user>/artifacts/<run>/<artifact>` is inserted. The upload happens
  outside any transaction and is read back and hashed; then a short transaction locks the run again and conditionally commits the
  row only if still `pending` and the run is still `running`, serialized with finalization. Failure at any point after the
  reservation records `incomplete` with an error class and releases `object_key`, which records the
  key in `object_deletions` in the same statement (see Object deletion queue); the object is then
  deleted at once or by the retrying drain. `Sweep` also expires abandoned `pending` rows after an
  hour the same way, and the daily `SweepOrphans` backstop deletes unreferenced
  `u/<user>/artifacts/` objects older than 24 hours (the attachment orphan sweep ignores that key
  shape). Retrieval reads committed rows only and re-verifies the
  checksum, so an uploaded-but-uncommitted object is unreachable (no signed URL is ever issued).
  Lock order: the run lock is taken alone, so it cannot invert the Workspace, Chat, run order.
- **Limits** (`artifact.Limits`, defaults): 25 MiB per file, 10 files and 50 MiB per run. The
  sandbox boundary additionally caps one transfer at 64 MiB. Inputs also retain the image Attachment validation and cap.
- **Not covered here:** teardown/loss (AH3.3), adversarial isolation (AH3.4), an HTTP route.
  Deleting a Chat cascades the rows, and the cascade records their objects for deletion; `RunSweep` is cancelled and joined by `cmd/api` when R2 and E2B are configured.

## Secrets manager (AH7.6, ADR 0018)

`internal/secrets` is a new owner because no existing package fits: credentials have their
own lifecycle (put/replace, revoke, delete, KEK rotation), their own authorization (owner for
writes, persisted run state for resolution) and their own audit. It depends on nothing but
its generated queries; `agent` imports it and `httpapi` calls its owner operations. It never
imports `agent`, and it reads `agent_runs` only to prove a grant's run is live and owned.

- **Envelope.** Each write draws a fresh 256-bit DEK and AES-256-GCM-seals the value; the DEK
  is sealed by the active KEK of the configured ring. Both AADs bind a domain label, the User,
  secret ID, purpose and version, and the DEK wrap also binds the KEK ID. The stored envelope is
  one versioned binary blob whose decoder is strict and fuzzed; any tamper fails closed.
- **Owner API.** Put/replace (one secret per User and purpose, version increments), list
  metadata, revoke, delete. No operation returns a value. HTTP lives in `httpapi/secrets.go`.
- **Resolution.** `Resolve(ctx, Grant)` is for trusted callers only. The grant is built from the
  persisted run (User, run) and the connector descriptor (purpose), never model or sandbox
  input. One transaction locks the secret `FOR SHARE` (serializing with revoke/replace/delete),
  checks the run is `running` and owned, decrypts and records a content-free audit row; the value
  is released only after commit. It returns `secrets.Value`, whose String/Format/JSON/Text/slog
  and gob encodings emit a fixed marker, so it cannot reach logs, HTTP, rows or Temporal payloads.
- **Rotation.** `Rotate` re-wraps DEKs held under non-active KEKs with conditional writes;
  ciphertext is unchanged. Retired KEKs stay in the ring until `Rotate` reports none remain.
- **Audit.** `secret_access_events` holds action/outcome/version/KEK ID only. It has no foreign
  key to the secret (survives delete), cascades with the User, and nulls `run_id` when the run's
  Chat is deleted.

## 2. Placement

1. HTTP request/response behavior: `httpapi/<domain>.go` or `<domain>_<capability>.go`.
2. Product decision, invariant, authorization check or use case: the owning domain package.
3. SQL statement: `database/queries/<owning-domain>/<resource>.sql`.
4. Schema change: a new Goose migration in `migrations/`; one history for all domains.
5. External inference, object storage, identity verification or configuration: `ai/`,
   `storage/`, `auth/` or `config/`.
6. No existing owner fits: justify a new cohesive package and update this file first.

| Package      | Owns                                                                                                                                                                                  | Does not own                                                                      |
| ------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------- |
| `httpapi`    | Routes, request decoding, HTTP validation, status/errors, response serialization, SSE protocol, transport middleware                                                                  | Product decisions, accounting, provider execution                                 |
| `chat`       | Chat and Message lifecycle, edit/retry/branch, completion policy, Chat context, title generation, Chat authorization and orchestration                                                | Byte storage, independent file lifecycle, provider protocol                       |
| `project`    | Project Workspace lifecycle, name and title finalization, settings, project authorization and project rules                                                                           | Internal Chat operations                                                          |
| `attachment` | Upload/finalization, file metadata, file validation, ownership, retrieval authorization, retention, cleanup, attachment association invariants                                        | Chat history policy, physical storage protocol                                    |
| `usage`      | Credits, reservations, settlement, idempotent accounting                                                                                                                              | HTTP abuse prevention, provider wire-format decoding                              |
| `agent`      | Mock-only run lifecycle, canonical run identity, invocation/attempt records and outcomes                                                                                              | Chat authorization/history/publication, Credits, artifacts, provider protocols    |
| `sandbox`    | Lambda `Provider` interface for disposable run-scoped sandboxes, durable allocation records, run-owned lazy lifecycle, exec/output/concurrency caps, teardown, confined file transfer | Model-facing tools, artifact policy and records, vendor protocols                 |
| `artifact`   | Run-owned input copy authorization, output validation (caps, checksum, type, archives), artifact rows and R2 objects, owner-only retrieval, artifact sweep                            | Sandbox lifecycle, Attachment upload/validation, provider protocols, Chat history |
| `secrets`    | Per-User credential envelopes (KEK ring, DEK wrap, AAD), write-only owner operations, metadata, revoke/delete, KEK rotation, content-free access audit, trusted run-bound resolution  | Connector protocols, run lifecycle, HTTP, cloud KMS                               |
| `user`       | Canonical Lambda User identity and account lifecycle                                                                                                                                  | External session verification                                                     |
| `auth`       | External identity verification, session/token mechanics, authenticated principal                                                                                                      | Resource-specific authorization, account business policy                          |
| `ai`         | Provider invocation, routing, streaming normalization, model capabilities, provider usage metadata                                                                                    | Chat history mutation, Credit accounting policy                                   |
| `durable`    | Temporal client/worker lifecycle, workflow definitions, activity adapters, maintenance schedules                                                                                      | Business state, policy, authorization, table writes                               |
| `storage`    | Object storage and byte-level operations, the `object_deletions` queue and its retrying drain                                                                                         | Attachment product policy, ownership, file limits                                 |

A table, foreign key, route prefix or endpoint is not a package boundary. Attachments are a
separate domain because they have an independent lifecycle (upload, validation, storage,
access, cleanup); `chat` owns when they enter Chat history. Messages, edits, retries, titles
and completions share the Chat lifecycle and its consistency rules, so they stay in `chat` as
capability files (`message.go`, `completion.go`). Extend an existing owner by default; split
only when an independently meaningful capability emerges, never for file length. Name files
by capability, never `helpers`, `utils`, `common`, `types`, `models` or `manager`.

The following table names likely edit locations, not mandatory edits. An existing operation may require no new route, schema, or generated code.

| Feature                 | HTTP                                                  | Domain                                                    | SQL source                                               | Other                                                                         |
| ----------------------- | ----------------------------------------------------- | --------------------------------------------------------- | -------------------------------------------------------- | ----------------------------------------------------------------------------- |
| Edit message            | `httpapi/chat_message.go` (or `chat.go` if not split) | `chat/message.go`                                         | `database/queries/chat/message.sql`                      | `chat/message_test.go`; contract if changed                                   |
| Branch chat             | `httpapi/chat.go`                                     | `chat/branch.go` if substantial, otherwise `chat/chat.go` | `database/queries/chat/chat.sql` or relevant message SQL | Branch/isolation tests; contract                                              |
| Add message reaction    | `httpapi/chat_message.go`                             | `chat/message.go`                                         | `database/queries/chat/message.sql`                      | Migration only if schema changes                                              |
| Upload attachment       | `httpapi/attachment.go`                               | `attachment/upload.go`, `validation.go`                   | `database/queries/attachment/attachment.sql`             | Storage adapter only if new capability needed                                 |
| Attach file to message  | Chat handler                                          | `chat/message.go` coordinates `attachment`                | Each owning domain's SQL                                 | Shared transaction if atomicity requires it                                   |
| Stream completion       | `httpapi/chat_completion.go`                          | `chat/completion.go`, `context.go`                        | Chat SQL as needed                                       | `ai/` for provider mechanics; `usage/` for accounting                         |
| Add Anthropic provider  | No new endpoint by default                            | `ai/anthropic/`                                           | None by default                                          | Provider contract only if needed; `config/`, `cmd/api`, adapter tests         |
| Reserve usage credits   | Existing usage/chat handler as applicable             | `usage/credits.go`, `accounting.go`                       | `database/queries/usage/usage.sql`                       | Concurrency/idempotency tests                                                 |
| Change attachment limit | Transport if affected                                 | `attachment/`                                             | None by default                                          | `constants/attachment.go` if genuinely shared; contract and tests if affected |
| Add schema field        | If API changes                                        | Owning domain                                             | Owning SQL source                                        | Goose migration; regenerate affected domains                                  |

## 3. HTTP and SSE

Keep completion endpoints in `httpapi/chat_completion.go`, apart from ordinary Chat CRUD: SSE
needs headers, event framing, flushing, disconnects, deadlines and errors after headers are
committed. Transport validation checks request shape; domain validation enforces product rules
for every caller. The SSE split:

- `httpapi/chat_completion.go`: HTTP/SSE protocol, flushing, client write errors and disconnect propagation.
- `chat/completion.go`: completion lifecycle, persistence, usage coordination, cancellation and failure policy.
- `ai/`: provider stream decoding, normalization and provider-specific errors.

Validate before committing headers; map post-header failures to the stream error protocol, not
a JSON response. Do not silently change client event semantics during migration. Generated
database structs must not dictate public API shape. Ownership checks belong at the Go API and
domain boundary, keyed by canonical Lambda User IDs, never provider IDs.

## 4. Persistence and transactions

Use generated sqlc queries directly in the owning domain; no handwritten repositories that
forward every parameter. Nested `internal/` restricts imports, not SQL: a query can still
touch another domain's table. Cross-domain reads and joins are fine when correctness,
authorization or efficiency justifies them; cross-domain writes must go through the owning
domain's operation. Do not leak private generated types in exported signatures, and do not add
a shared models package to deduplicate generated structs (`chatdb.Project` and
`projectdb.Project` may coexist).

The initiating operation owns begin/commit/rollback. Participating domains expose narrow
`...Tx(ctx, tx, ...)` operations that bind their own queries with `WithTx(tx)`, never start or
commit their own transaction, and never fall back to pool-bound queries for state that depends
on the uncommitted transaction. No Unit of Work framework, transactions in context values, or
concurrent queries on one transaction. Transactions alone do not prevent lost updates,
check-then-act races or deadlocks: use constraints, conditional writes and the lock order
above. Never hold a transaction across inference, streaming or other slow external calls. Do
not silently change billing semantics while restructuring.

If a cross-domain operation would create an import cycle, move it to its true initiating owner
instead of adding a shared package, event bus or interface layer.

### Connection pool budget

`database.Open` takes an explicit per-process `config.DatabasePool`, so a replica's share of
PostgreSQL's `max_connections` is known rather than pgx's `max(4, NumCPU)` default with a
30-minute idle timeout. `config.Load` resolves one pool per role from the same optional
variables; `cmd/api` uses the API pool and `cmd/worker` the worker pool. Explicit settings
override any `pool_*` parameters in `DATABASE_URL`.

| Variable                       | API default | Worker default | Bounds                   |
| ------------------------------ | ----------- | -------------- | ------------------------ |
| `DATABASE_MAX_CONNS`           | 16          | 10             | 1–200                    |
| `DATABASE_MIN_CONNS`           | 2           | 1              | 0–max conns              |
| `DATABASE_MAX_CONN_LIFETIME`   | `30m`       | `30m`          | `1m`–`24h` (+10% jitter) |
| `DATABASE_MAX_CONN_IDLE_TIME`  | `5m`        | `5m`           | `10s`–max conn lifetime  |
| `DATABASE_HEALTH_CHECK_PERIOD` | `30s`       | `30s`          | `1s`–`10m`               |

Durations use Go syntax (`90s`, `1h`). Invalid values fail startup and name the role whose
resolved pool is invalid. Size the database for
`api replicas × API max + worker replicas × worker max` plus migrations (`cmd/migrate` and
`cmd/secretsrotate` use 2) and operator sessions. Transactions are short and never span slow
external calls, so a saturated pool makes callers wait for a connection (bounded by their
context) instead of failing; the worker's smaller pool delays activities rather than raising
the database budget. Tests keep pgx defaults (a zero `DatabasePool`).

## 5. Concurrency and lifecycle

Services are long-lived and called concurrently. Keep request state in locals and parameters,
never in service fields. Every goroutine has an owner, exit condition, cancellation and error
handling; every channel has a clear closer; queues are bounded with defined overload
behavior. SSE has one writer and no writes after the handler returns. Shutdown stops
admission, drains or cancels streams and workers within a deadline, then releases
dependencies. Add goroutines, channels, worker pools or locks only when the simplest correct
model needs them. Whether provider work continues after a disconnect is a product decision.
Never log complete prompts, responses, credentials or attachment content.

## 6. Choosing test techniques

Pick techniques from a feature's real failure modes; no feature needs all of them. Write them when the production code exists, never as scaffolding for planned features.

| Feature characteristics                                         | Expected tests                                                                |
| --------------------------------------------------------------- | ----------------------------------------------------------------------------- |
| Ordinary CRUD                                                   | Unit and PostgreSQL integration tests                                         |
| Parsers, decoders, complex input validation                     | Native Go fuzz test (`FuzzXxx`) that checks the rules, not just for panics    |
| Accounting and other numeric invariants; complex business rules | Rapid property test (`rapid.Check`)                                           |
| Stateful workflows                                              | Stateful Rapid property (`rt.Repeat`) comparing the system with a small model |
| Concurrent operations                                           | Concurrent tests against real PostgreSQL, plus the race detector              |
| Components owning goroutines, timers or shutdown                | Lifecycle tests; `testing/synctest` for time and cancellation; goleak         |
| Replacement or optimised algorithms                             | Differential test against the replaced implementation                         |
| Security-sensitive behaviour                                    | Negative tests, plus fuzz or property tests of the accept/reject rule         |

- A fuzz target's seeds go in `f.Add`; inputs the fuzzer finds go in the package's
  `testdata/fuzz/FuzzXxx/` and are committed. The nightly workflow discovers `Fuzz` functions.
  Fuzz targets must not need network services or credentials.
- A property's oracle states the rule in a few lines; it must not copy the implementation.
  Database-backed properties share one `databasetest.New` database and isolate each case with
  fresh identifiers. Keep each property to a few seconds.
- Packages whose code or tests start goroutines call `goleak.VerifyTestMain` in
  `main_test.go`; packages that start none do not. Never add ignore options: close what the
  test started.
- Use `testing/synctest` with an in-memory transport such as `net.Pipe` for timeouts and
  shutdown. Real sockets and database connections block outside the bubble.

## 7. Migration discipline

Move, verify, switch callers, then delete the obsolete implementation; leave no parallel
implementations or shims. Reject by default, unless evidence shows real benefit: per-entity
repositories, one interface per struct, speculative packages, DI frameworks or service
locators, provider registries before a second provider, CQRS or event sourcing, internal gRPC
or network services between domains, speculative queues, and premature Rust extraction.

## Completion delivery

Start/send/edit/retry pay for a generation. `POST /api/chats/{chatId}/completions`
claims it before SSE headers; duplicates receive 409. Claiming is durable across replicas.
A process crash after claiming requires the User to use retry, which spends a new Credit.
There are no provider retries and no refunds for provider failures, timeouts or cancellation.
A provider failure or timeout saves the partial answer, or an ERROR Message if no text arrived.
A disconnect saves only a nonempty partial. Message completion_status persists complete,
cancelled, timeout, provider_error, context_error or attachment_error independently of its
result/error type. Persistence has a separate five-second deadline, retries complete
transactions only for transient failures, and uses capped exponential backoff with jitter.
A unique Message generation_id reconciles lost COMMIT acknowledgements without repeating
inference, checkpoints or Credit charges. Every save attempt reauthorizes under the Chat
lock; deleted or superseded generations are discarded. A failed save retains the consumed
claim; explicit paid retry remains available. No execution lock spans inference.
The stream emits structured persistence_unconfirmed errors before [DONE]; clients preserve
the delivered answer for copying until persistence can be established. [DONE] terminates
transport and does not imply a successful save. There is no restart recovery before a durable
result store exists.

Title inference runs concurrently with generation, uses its existing ten-second deadline
and conditional default-name update, and is joined before [DONE]. Request cancellation
cancels both tasks. Title failure is nonfatal and never overwrites a manual rename.

Image retrieval (ten seconds), compaction (fifteen seconds), and provider inference share
the configured generation deadline; provider silence is bounded to twenty seconds between
text tokens, including the first. Failed compaction retains the previous checkpoint and
all unsummarized history; context exceeding the 3200-token input estimate fails explicitly.
Retrieval failures never silently remove requested images. Persistence uses its own context.
A superseded or deleted Chat discards its old answer and checkpoint atomically.

Checkpoints are SUMMARY Messages appended with the terminal answer and record the last
summarized Message position, so ordering never depends on timestamps. Edit/retry truncation
invalidates checkpoints whose coverage includes changed or removed Messages, in the same transaction. Unaffected checkpoints remain reusable even when appended after the truncation boundary. Context uses the latest checkpoint and later RESULT Messages.

The web streams from Go through authenticated resource rewrites. Start/send/edit/retry use
the generated Go client with idempotency keys; completion 409 means already claimed and never
causes an automatic paid mutation. GO-09 delivers ready inline image payloads from R2.
Inference, context construction and persistence remain separate functions in chat, with no
queue or speculative workflow interface. These execution invariants are the behavioral
contract for the future custom Rust workflow runtime, not an implementation of it.

## Attachment lifecycle

`attachment.Service` owns upload issuance, decoding, ownership, association and cleanup.
`storage/s3` owns R2 protocol and signing; only that adapter imports the AWS SDK.
Pending uploads use `u/{userId}/{attachmentId}` and a five-minute PUT capability with
signed Content-Type, Content-Length and `Cache-Control: private, immutable` headers.
Finalization fully decodes PNG/JPEG/WebP, rejects trailing payloads and excessive dimensions,
and writes the validated bytes to `u/{userId}/{attachmentId}/ready/{attemptId}`.
Each attempt has a unique key so neither a reused PUT URL nor a racing finalization can
replace a ready image. No image bytes enter PostgreSQL or an API upload request.

Issuance is serialized by a database counter: at most 30 URLs per clock hour and 20 pending
Attachments per User. A Message may link at most four ready, owned, unused Attachments,
with a combined size of 3 MiB. Linking runs inside the paid history transaction; failure
rolls back the Message, associations and Credit. Attachment row locks are taken in UUID
order after the Credit lock. Edit preserves the prompt's Attachments and truncates later
ones; retry and Workspace deletion collect keys before deletion and clean up after commit.

The hourly `Sweep` expires unattached metadata after 24 hours. The daily `SweepOrphans`
backstop removes only Lambda-shaped keys older than 24 hours that no row references, for
objects that never got a deletion record (a PUT through a still-valid upload URL after the
Attachment was deleted). Recent objects are never swept, protecting in-flight promotion and
upload capabilities. Without Temporal its goroutine is cancelled and joined before the
database pool closes.

### Object deletion queue (ADR 0004 amendment)

`storage.Deletions` owns `object_deletions` (migration 00023), the outbox of object keys no
row references any more. Triggers on `attachments` and `artifacts` record a key in the
transaction that deletes the row or replaces/releases its key, so FK cascades from User,
Project Workspace, Chat, Message and run deletion are covered and owners write no record in
Go. The one exception is `Enqueue`, for an object that provably never had a row (a finalized
copy whose `ReadyAttachment` found the row no longer pending); an uncertain outcome is left
to the orphan sweep, which re-checks references. Keys embed random UUIDs and are never
reused, so a recorded key is never referenced again.

- **Immediate attempt.** After commit the owner calls `Delete`, which deletes the objects and
  removes their records; a failure only logs, since the record stays due.
- **Retry.** `Drain` claims due records with `FOR UPDATE SKIP LOCKED`, scheduling each next
  attempt (30 s doubling, capped at 6 h) before any I/O, so concurrent drainers never claim
  the same key and a crashed drainer's records return after the backoff. It handles at most
  1,000 records per pass and fails only on database errors. After 20 failed attempts a record
  is parked (logged at error level, kept for an operator).
- **Scheduler.** Exactly one: the `object_deletions` Temporal job with `TEMPORAL_ADDRESS`, else
  `Deletions.Run` in `cmd/api`, joined before the pool closes. Deleting a missing object is
  success, so the immediate attempt racing a drain is harmless.
  Model image reads are authorized, bounded and parallel (at most four images), with omitted
  images represented as text markers. Provider requests contain base64 data URLs, never R2
  read capabilities. Owner read URLs are stable per UTC hour and expire two hours after the
  hour starts. Responses containing those capabilities are private and not API-cacheable.

## Request logging

### AH5 accounting and request-owned preview

`usage` owns the separate micro-USD Agent Balance, verified-payment deduplication, bounded
run holds, operation-liability admissions and idempotent settlement. `agent_bills` and its
content-free rate/usage evidence deliberately have no Chat/run foreign key: deleting a Chat
cannot erase a debit or release uncertain liability. These transactions lock the User's
Agent Balance first, then the singleton operator-admission row when reserving; they never
lock Chat/run rows or perform external I/O. No caller may enter billing while holding a
Chat/run lock. A paid operation requires confirmed hold and operation admission commits;
an uncertain commit must reconcile its stable identity before I/O. Duplicate operation
admission is a reconciliation/replay instruction, never permission to repeat paid work.

The approved [policy](../../docs/research/agent-harness-ah52-paid-policy-proposal.md) selects
the tariff and caps. The financial core freezes rate/quantity evidence and checks exact
arithmetic; it is not a payment processor or a verified provider invoice feed. Current
public agent routes still use deterministic mocks and charge $0. They cannot accept funds,
arbitrary prices, continuation or provider selection. Paid activation still requires the
payment/tax/refund integration and real metering configuration described in the release
packet. Ordinary Chat continues to spend one Credit only through `chat.commitChange`.

Retained progress is derived from bounded committed invocation/tool/artifact rows. The
execution POST emits `agent.state.v1` and `agent.progress.v1`; deltas are not a replay
journal. GET run/summary reconciles state without starting execution. The web owns one
AbortController per execution and stops on unmount; cancellation and state reads remain
available when admission is disabled. Artifact downloads call both owning services, return
private attachments and expose no object-store capability. There is no detached execution,
lease takeover or restart recovery claim. Billing reconciliation is separate process-owned
maintenance, cancelled and joined before the pool closes.

Independent deny controls apply to agent admission, tools, named tools, connectors, Code
Mode and sandbox admission. Production does not register Code Mode; a flag cannot enable
it. Durable mode is explicitly rejected. The allowlisted operations API combines fixed
process counters with owner-derived persisted health; no User/run/model identifiers are
metric labels. Prompts, tool arguments, response text and continuation are never metrics.

`telemetry` carries an immutable scoped slog logger in context; it owns no product state.
HTTP creates `request_id` and returns it as `X-Request-ID`. Authentication adds the canonical
`user_id`; completion preparation adds owned `project_id` and `chat_id`. The OpenAI adapter
adds its configured `model`, captures `provider_request_id` from the response header and
records full-stream `latency_ms`. Context deadlines and cancellation stay with the caller.
Never put prompts, response text, image contents or signed capability URLs in log fields.
