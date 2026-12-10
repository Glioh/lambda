# AH4 internal Code Mode implementation and evaluation status

- Owner acceptance: the owner selected **Accept E2B approach and bounded tests**, explicitly accepting ADR 0016's restricted E2B approach and existing metadata/CPU/process/storage limitations for Code Mode.
- Authorized live scope: bounded E2B runtime/bridge security tests within the remaining **$10 total E2B ceiling**. No paid model evaluation or production activation.
- Decision: [ADR 0016](../adr/0016-code-mode-executor.md).
- Issues: [AH4.1 #100](https://github.com/Glioh/lambda/issues/100), [AH4.2 #101](https://github.com/Glioh/lambda/issues/101), [AH4.3 #102](https://github.com/Glioh/lambda/issues/102), [AH4.4 #103](https://github.com/Glioh/lambda/issues/103).

## Implemented boundary

The internal agent Service optionally exposes one `codemode` tool. It evaluates a JavaScript
async function body only inside the existing E2B microVM. The host verifies guest Node
`v20.9.0`; the bootstrap is embedded in the Go binary and hashed in live evidence. The accepted
template is `rki5dems9wqfm4r03t7g`, envd/OpenAPI pins remain as in ADR 0015, and deny-all egress,
disabled public traffic and disabled localhost-port exposure remain unchanged.

Code receives only `tools.discover()`, `tools.schema(name)` and `tools.invoke(name,args)` as the
host tool API. The initial authorized nested catalog is `mock.v1.read` with `alpha`/`beta` keys.
Guest root can still access guest runtime/files/processes: these JavaScript conveniences are
not a language security boundary. No host filesystem, arbitrary HTTP/SQL or live connector is
added. Production never calls `SetCodeSandbox`, so no User-facing activation changes.

Each newline JSON frame carries a random per-session capability, exact monotonic sequence and
operation. The host rejects unknown/duplicate/case-aliased envelope fields, malformed or oversized
frames, stale capabilities, foreign allocation/User, closed sessions, terminal/stale generations,
recursive execution and excessive calls. The trusted stream binds the audience; guest input
cannot name a different run/Chat/attempt. Every request reauthorizes current persisted authority.
The capability is deliberately readable by guest code, never a reusable provider credential.

| Limit                       | Enforcement                                                                                       |
| --------------------------- | ------------------------------------------------------------------------------------------------- |
| Code / argument envelope    | 4 KiB / 8 KiB, host parsing before dispatch                                                       |
| Frame / combined transcript | 16 KiB / 64 KiB; all stdout, stderr and host replies counted                                      |
| Selected result             | 8 KiB, explicit failure on excess                                                                 |
| RPCs / nested invokes       | Twelve total frames, three nested calls; serial even under `Promise.all`                          |
| Backend executions          | Existing four-per-run budget includes the parent and all nested calls                             |
| Code Mode admission         | One per run, including failed or unknown execution; exact completed replay reads committed output |
| Wall time / VM              | Fifteen seconds within parent deadline; 2 vCPU / 512 MiB; test VM backstop thirty seconds         |
| Teardown                    | Entire VM destroyed on completion/failure/cancellation before successful parent output commits    |

`agent_nested_calls` persists the host-generated logical ID, parent invocation/attempt/call,
sequence and canonical argument digest before calling the same `DispatchTool` used by direct
calls. Foreign keys bind it to the parent's reserved execution. Shared reservation/result
commit, run budget, output checks and audit correlation remain authoritative. Commit uncertainty
never triggers blind retry. Nested results remain outside model context unless the code selects
them for its final value. Exact completed parent replay creates no new VM or backend calls.

Direct tools remain supported and are the default when Code Mode is not configured. The request
loop pairs Code Mode output to its original model call and publishes only after authoritative
result persistence. Failure does not automatically rerun another arm: explicit fallback uses
a new run/choice. Time, randomness and discovery are nondeterministic inputs; stored call IDs
are correlation evidence, not a deterministic runtime journal, snapshot or durable recovery.

## Actual executor evidence

`TestE2BLiveCodeTransport` confirmed the pinned template's runtime and a real host-to-guest
stdin response over envd. `TestCodeLive` exercises actual JavaScript execution, scoped
discovery/schema, dependent reads, serial fan-out, filtered return values, exact parent replay,
syntax errors, forbidden tools, nested-call exhaustion, oversized results/stdout, forged
capabilities, an infinite loop, a detached descendant, public egress response denial,
host credential/canary absence, cancellation during a real nested dispatch, valid-capability
frame replay, a 600 MiB allocation against the 512 MiB VM, near-limit persisted-result replay and the complete
scripted model/run/publication loop. Every case requires an empty final provider listing.

Offline real-PostgreSQL tests cover fragmented frames, wrong/replayed/out-of-order capabilities,
foreign User/VM, metadata/transcript budgets, mixed-case/duplicate/unknown envelope fields,
terminal return replay, single Code Mode admission, nested argument mismatch and revocation
after run termination. The pre-existing policy corpus still covers native/MCP dispatch; this
does not claim the entire corpus was driven through the guest transport. Transport unit tests
prove callback failure/input overflow kills the process without quoting callback error text.
A native Go fuzz target seeds ambiguous code envelopes and checks accepted code bounds.
Lost nested-admission COMMIT acknowledgements prove zero backend calls. Injected failed VM
destruction leaves the parent reserved and allocation cleanup-pending rather than reporting success.

Replay development caught two separate representation issues: the test initially compared JSON
bytes even though PostgreSQL JSONB changes spacing/order, and a near-limit result expanded past
the tool cap when JSONB inserted whitespace. The regression failed on the actual executor before
the fix. Code Mode replay now compacts the stored JSON before size/output validation, while the
test uses the existing precision-preserving semantic JSON comparison. Numbers are not converted
through floating point. JSONB may still expand extreme exponent notation; an oversized replay
fails explicitly rather than widening the tool limit.

AH3 already measured private/public/DNS/redirect/port behavior and bounded credential/file
scans against this same deny-all profile. This slice additionally checks public response denial
and credential hashes from actual JavaScript, without claiming proof of remote one-way packet
delivery denial or a full VM forensic scan. MMDS remains the explicitly accepted reachable
four-field schema exception. Independent CPU-time/process/storage quotas remain unavailable.
The old template runtime is pinned for these internal measurements, not recommended as a
general-purpose public runtime. A runtime/template change needs renewed evidence and versioning.

## Paired deterministic controls; AH4.4 remains open

The frozen feature-local corpus is `testdata/code-tasks-v1.json`: dependent chain, three-read
fan-out and small-payload selection. `TestCodePairedLive` runs three pairs per case with fresh
run/User state, identical registry/data/ground truth and alternating arm order. Direct calls
and actual E2B Code Mode both use trusted dispatch. Setup/admission and Code Mode VM teardown
are included in measured latency. The direct chain uses known fixture keys; this tests executor
equivalence, not a model planning a dependent chain. Three repeats per deterministic case are
not independent task-quality observations.

The nine pairs all matched their exact ground truth (9/9 in each arm). Code Mode
was much slower on these tiny in-memory reads because of VM setup/bridge/teardown. The raw
records preserve per-pair latency, backend-call counts and fixture digest. Model calls/tokens
and billed cost are `null`/unknown in this comparison because no inference model is invoked
and no billing invoice is available. The separately scripted whole-loop test uses two model
invocations as a protocol control; it is not evidence of model-call savings.

The formatted-bootstrap control run measured direct p50/p95 53.394/118.34 ms and Code Mode
p50/p95 1526.784/3568.217 ms (nearest rank over nine observations; p95 is simply the sample
maximum). These tiny, correlated controls do not estimate production latency or uncertainty
in model task success. The current live provider adapters also lack a semantic `Invoke` transport;
their offline normalization fixtures are not a runnable matched model-quality route.

Missing gates for #103 and AH4 milestone closure:

- A versioned large-payload filtering task using an approved tool/data contract. The current mock contract returns only two small fixed values; whitespace padding would not establish useful filtering.
- A matched provider/model evaluation with accepted corpus, graders, sample size, success uncertainty, token/model-call accounting and separately authorized spend. No paid model call was made.
- Owner-ratified success/call-reduction thresholds and an accepted latency/cost tradeoff. ADR 0012 explicitly leaves the PRD's 30%/5-point targets proposed; this run cannot ratify them.

Code Mode stays disabled in production. These missing gates cannot be closed with scripted
call counts, the nine deterministic pairs or an unsupported claim of zero quality regression.

## Reproduction and validation

From `apps/api`, inject `E2B_API_KEY` through existing local secret configuration and set
`TEST_DATABASE_URL` to the local test PostgreSQL. Only after bounded authorization:

```powershell
$env:LAMBDA_E2B_CODE_SMOKE='1'
$env:TEST_DATABASE_URL='postgres://lambda:lambda@127.0.0.1:55433/lambda?sslmode=disable'
node --env-file=../../.env --env-file=.env -e "process.exit(require('node:child_process').spawnSync('go',['test','-count=1','-v','-timeout=5m','-run','^(TestCodeLive|TestCodePairedLive)$','./internal/agent'],{stdio:'inherit'}).status??1)"
```

Ordinary test runs skip cloud calls. Explicit opt-in without configured credentials fails.
All test-created VMs use unique environment tags; no existing sandbox is targeted. This work
uses far below the existing ceiling (even 100 test VMs at their thirty-second maximum are
about $0.10 at the spike's recorded list rate; actual invoice cost remains unknown).
No HTTP contract changes; SQL query generation/drift checks apply to migration 00018 and the
new agent-owned nested-call queries. Required workspace checks run in a clean validation
snapshot to preserve unrelated dirty load-test work and its pre-existing lint error.

Final raw evidence: [live suite](raw/ah4-code-mode/live-final.txt), [paired rows](raw/ah4-code-mode/paired-final.json), [source/configuration manifest](raw/ah4-code-mode/manifest.json). The final suite permits at most 29 VMs with thirty-second backstops (870 VM-seconds, about $0.027 at the recorded spike list rate); invoice cost remains unknown. These timings were collected while local PostgreSQL verification was also running, so they are executor controls rather than a production performance benchmark.

Final verification passed in order: `npm run format`, `npm run format:check`, `npm run lint` (zero Go issues), `npm run typecheck`; then full serial `go test -p 1 -count=1 ./...` against real local PostgreSQL, and Linux Go 1.27.4 `go test -race -p 1 -count=1 ./internal/agent ./internal/sandbox/...`. SQLC drift check passed. The final cloud suite passed all twenty Code Mode cases (including the whole loop) and all nine paired controls. HTTP/generated-client checks were unnecessary because no HTTP contract changed.

The code-envelope fuzz target completed 23,484 executions in a bounded three-second fuzz run without an invariant failure.

Subsequent AH4.4 preparation adds a bounded live semantic transport, meaningful synthetic large-payload controls and an opt-in pilot runner. The historical missing-gate inventory above describes the original implementation checkpoint. See the [evaluation packet](agent-harness-ah44-evaluation-plan.md) and [completed owner-authorized pilot](agent-harness-ah44-pilot-results.md). The pilot did not meet the proposed benefit gates; diagnosis, a separately authorized follow-up and threshold ratification remain open.
