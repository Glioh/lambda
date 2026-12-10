# AH5.2 paid agent policy — proposal for review

Status: **Accepted for implementation by the repository owner on 2026-12-10; activation
requirements below still apply.** Prepared 2026-12-10 for
[#105](https://github.com/Glioh/lambda/issues/105), under
[ADR 0013, Stage 2](../adr/0013-agent-billing-and-test-budget.md#stage-2-paid-product-policy-separate-decision).
The owner explicitly approved these terms and directed completion of AH5, with standing
authorization to apply future policy proposals, including paid policies, without another
policy-permission question. This supersedes the proposal's pending-acceptance wording below;
it does not supply missing model/rate/payment configuration or evidence. Existing mock runs
remain $0. Production Code Mode stays disabled and AH4.4 qualification stays open.

## Recommended decision

Use a separate prepaid USD Agent Balance. Charge metered model and sandbox usage at **125%
of the reference provider rates frozen in the User's quote**, with no per-run minimum.
Include bounded read-only tools and artifact storage in that price. Require confirmation of
a maximum total price before each run, reserve that amount, and return the unused balance
after settlement. Keep ordinary Chat Credits and free title generation unchanged.

This selects a pricing formula and financial behavior. Each supported model snapshot and
sandbox profile still needs an approved numerical rate card before it can be quoted or used.
No replacement model has been selected; approving this policy would not promote a model or
authorize another evaluation.

## Prices and limits proposed for the first paid release

All amounts below are USD. These are proposed product limits, not permission to incur them.

| Item                       | Proposed rule                                                                                                                                                                                                                  |
| -------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Agent Balance              | Separate from Credits; prepaid, no overdraft, no automatic top-up. A User with no funded balance cannot start paid work.                                                                                                       |
| Model price                | 1.25 × frozen reference rates for observed uncached input, cached input and output tokens. No fixed fee or charge per model call.                                                                                              |
| Sandbox price              | 1.25 × frozen reference rate for the chosen profile and its documented billable duration/rounding. One VM maximum per run.                                                                                                     |
| Read-only tools/connectors | Included; only connectors with no incremental supplier fee may be enabled under this policy. A paid connector needs a new approved price.                                                                                      |
| Artifact storage/transfers | Included within current caps: 10 artifacts, 25 MiB each, 50 MiB per run. No recurring storage charge. Existing authorized retrieval/deletion rules apply.                                                                      |
| Run ceiling                | $0.25 default; User may choose a lower ceiling or raise it to $1.00 maximum before admission. Includes applicable tax and all run charges.                                                                                     |
| User limits                | One executing paid run, $5 per UTC day and $20 per UTC calendar month. User may lower these limits. Raising the release maxima requires a policy change.                                                                       |
| Operator limit             | Proposed $10 daily and $100 monthly aggregate supplier exposure for the initial allowlisted rollout, including holds, uncertain operations and cleanup. A separately recorded activation must fund and authorize these limits. |
| Retries                    | No automatic paid retries. An explicit new run requires a new quote and confirmation. Replaying a committed result costs $0.                                                                                                   |
| Increases                  | Never increase the ceiling or change a run's prices after confirmation. A new price needs a new quote and confirmation.                                                                                                        |

Token, call, elapsed-time, tool and sandbox limits remain independently enforced; money
does not buy permission to exceed them. A paid configuration must pin all those limits and
have a finite worst-case supplier cost. Mock limits are not evidence that a future model or
sandbox profile fits a paid quote.

The rate card must contain exact provider, model snapshot, region/account scope where
applicable, currency, uncached/cached/output unit rates, sandbox resource profile, billing
increments/minimums, effective date and verification source/date. Only USD supplier rates
are supported initially. Missing or stale pricing, unsupported usage semantics, or a
supplier operation with no enforceable finite liability blocks admission. Promotional
credits and subscriptions are not assumed to make supplier cost zero. Do not silently
switch to a stronger or more expensive model.

Reference rates are published in the quote; this is a usage tariff, not a promise to pass
through Lambda's eventual invoice or negotiated discounts. Supplier invoice differences
are Lambda's responsibility. The 25% markup is a proposed margin, not demonstrated
profitability: payment fees, included tools/storage, support and waived usage must be
measured before broader rollout.

## Quote, admission and reservation

The User sees the model, per-unit prices, sandbox profile if applicable, maximum total,
execution limits, remaining Agent Balance and the cancellation/failure rules before
confirming. Quotes expire after five minutes. Confirmation binds a rate-card version,
configuration, task digest and ceiling; changing any of them requires a fresh confirmation.

Admission atomically reserves the confirmed maximum against the balance and all User
limits, and the worst-case supplier exposure against the operator budget. All active holds
count against current daily/monthly limits, even across a UTC boundary; settled charges
belong to their run's admission window. Never reset or release an active hold at midnight.
The User's available balance is funded balance minus settled charges and active holds.
Same-key, same-input admission returns the original run/hold; changed input is rejected.
No provider call or VM creation precedes confirmed reservation commit. If commit is
uncertain, reconcile by the original key; do not call the provider or start a second hold.

Before every model/tool/sandbox operation, remaining reservation and supplier budget must
cover its conservative maximum liability, including outstanding work and sandbox teardown.
Do not count expected cache discounts when calculating a worst case. Stop new work and
report `budget_exhausted` when the next operation will not fit. No auto-resume after funding.
Unexpected supplier overages, including cleanup beyond the reserved maximum, are absorbed
by Lambda; they never increase the User's confirmed ceiling. Cleanup still runs when the
execution budget is exhausted.

## Usage and settlement

Keep usage facts separate from charges. Each invocation/attempt, tool execution and sandbox
allocation has a stable identity. Preserve absent versus explicit zero and `final`,
`partial` or `unknown` certainty; partial totals are observed lower bounds, not estimates of
final consumption. Store bounded provider usage privately. Never expose credentials,
continuation state, raw prompts or full provider payloads in bills, events or logs.

Normalize cache semantics per provider so cached tokens are not also charged at the full
input rate. A missing cache split cannot be guessed as zero or billed at the more expensive
rate. Sandbox host elapsed time and destroy acknowledgement are operational evidence;
they are not automatically a final provider bill. Use the rate card's verified metering
source and rounding rules. Keep internal storage/tool cost facts even when their User price
is included; included price $0 does not mean supplier cost $0.

Settle once per run, atomically converting its hold into one charge and releasing the
remainder. Derive charge lines once from unique committed usage identities, not SSE events
or repeated provider reports. Same-key retries, duplicate reports, cancellation races and
lost settlement acknowledgements must return the committed result without charging again.
No external calls occur inside the settlement transaction. Store immutable rate versions
and receipt lines so amounts can be independently recomputed.

Calculate with exact decimal/rational arithmetic, never binary floating point. Apply the
1.25 multiplier to the sum of billable reference-cost lines; round the run subtotal up once
to one microdollar ($0.000001). Apply the quoted jurisdiction's tax rules and enforce the
tax-inclusive reservation. No per-call rounding or minimum charge. Show sub-cent amounts
accurately in the balance/receipt; do not display a positive charge as $0.00. Unsupported
tax treatment blocks paid admission rather than inventing a tax rate.

## Cancellation, failures and missing evidence

| Outcome                                                                               | Proposed financial behavior                                                                                                                                                                                                                      |
| ------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Success                                                                               | Charge confirmed eligible usage, release the remainder.                                                                                                                                                                                          |
| User Stop, disconnect, supersession or Chat deletion                                  | Stop new work, cancel active requests and destroy the sandbox. Charge eligible confirmed usage incurred before cancellation took effect, within the original ceiling. Cancellation does not prove the supplier stopped billing.                  |
| Model mistake, refusal, unusable answer or exhausted execution budget                 | Charge eligible confirmed usage; disclose that payment is for computation, not a guaranteed answer. No automatic paid retry. Support may issue an adjustment.                                                                                    |
| Confirmed Lambda implementation, policy enforcement, bridge or infrastructure failure | Waive the entire run charge. Lambda absorbs supplier cost. Record the cause and waived amount; do not turn a fault into a paid retry.                                                                                                            |
| Partial/unknown usage or unclear fault attribution                                    | Show billing `pending`, separately from execution status. Stop additional paid work on this run and retain its hold for reconciliation. No estimated debit or blind provider retry.                                                              |
| Still unresolved 72 hours after the last dispatched operation                         | Finalize at the eligible confirmed portion only; waive unresolved components. If an infrastructure fault cannot be ruled out, waive the whole run. Release the rest of the hold. Late evidence may lower/refund a charge but cannot increase it. |

An explicitly reported zero can settle as zero. An absent report remains unknown even when
the User is ultimately charged $0 by waiver. If every billable component is final, settle
promptly after terminal execution; otherwise use stable supplier request/allocation IDs to
reconcile until the deadline. Alert operators on pending billing older than one hour and
any unresolved hold at 24 hours. Settlement/reconciliation needs a monitored, idempotent
maintenance path that survives process restarts; this does not promise restart recovery
of agent execution or authorize detached runs.

Deleting a Chat cancels its run and removes run content according to existing ownership
rules. It does not forgive confirmed eligible usage. Retain only content-free financial
records (User/transaction identity, non-content run correlation, rates, quantities, totals,
status and timestamps) for a proposed 24 months, unless applicable law requires a different
period approved before launch. Do not retain task text or tool output in this ledger or
depend on cascading run rows to preserve the balance. This is a proposed, narrowly scoped
financial-retention exception requiring privacy review, not a change already accepted by
ADRs 0009/0010.

## Funding, receipts and support

Funding is an explicit User-authorized payment, proposed $5 minimum / $20 maximum per
top-up, with a $20 balance cap. Payment confirmation/webhook replay must credit the balance
once. No transfer or conversion between Agent Balance and Credits; Plan status alone grants
no paid-agent balance. Paid activation requires a reviewed payment integration; no payment
service or checkout is selected by this proposal.

Provide a receipt with the run ceiling, rate-card version, quantities/certainty, included
items, waived amounts, tax, final charge and released hold. UI distinguishes execution
`incomplete` from billing `pending` or `settled`; GET state remains authoritative after a
stream error. State explicitly that disconnect stops execution and may still incur usage.

Users may dispute a charge within 30 days through the operator's published support contact;
respond within two business days. Correct duplicate/incorrect charges through idempotent
ledger adjustments, preserving the original receipt. Refund unused prepaid funds to the
original payment method on request or closure, subject to applicable law and payment
processor settlement constraints disclosed before funding. No processing fee deducted from
the refund; Lambda absorbs currency rounding differences. Holds must settle or be waived
before refunding their reserved portion. Top-ups do not expire. Publish payment/refund,
tax and privacy terms before collecting funds.

## Worked examples for review

These are arithmetic fixtures, **not approved vendor prices or a selected model**. Assume
reference rates of $2/million uncached input, $0.50/million cached input, $8/million output
and $0.00003 per billable sandbox second; no tax in these examples.

- Successful run: 2,000 uncached + 1,000 cached + 500 output tokens and 60 sandbox seconds
  cost $0.004 + $0.0005 + $0.004 + $0.0018 = $0.0103 at reference rates. Charge
  $0.012875; release $0.237125 from a $0.25 hold. Included tool/storage lines add $0.
- User cancellation: 1,000 uncached + 200 output tokens, confirmed no sandbox allocation.
  Charge ($0.002 + $0.0016) × 1.25 = $0.0045; release $0.2455.
- Missing sandbox bill: the first example's model subtotal is final ($0.0085), sandbox
  usage unknown. Hold pending; after 72 hours, if eligible and no infrastructure fault,
  charge $0.010625 and waive the sandbox component. A later bill cannot debit the User.
- Duplicate settlement or same-key replay: return the original receipt; no additional
  charge, model call or sandbox. A genuinely new run requires a new confirmation/hold.
- Confirmed bridge failure after model usage: charge $0, release the $0.25 hold and record
  the known supplier expense as Lambda's loss; do not rewrite observed usage as zero.

## Acceptance and activation are separate

**Accepted 2026-12-10:** the owner approved this policy's 25% markup, separate USD balance,
limits, included services, failure/72-hour waiver rules, refund terms and financial-retention
proposal, and authorized AH5 completion. Reservation/settlement implementation is authorized.
The owner also granted standing authorization to apply future policy proposals, including
paid policies, without another policy-permission question. Keep the selected finite budgets;
do not interpret standing authorization as an unlimited balance or a missing rate card.

**Required before any paid activation:**

- Record product/billing acceptance and security/privacy review, including lawful tax,
  payment/refund and financial-retention treatment for supported jurisdictions.
- Record verified numerical rate cards and exact model snapshots, payment integration,
  eligible Users, operator budget, dated rollout window and support/stop contact. The owner
  authorized paid policy decisions; missing configuration/evidence still blocks activation.
- Pass real PostgreSQL tests for concurrent starts, duplicate funding/reports/settlement,
  retries, cancel/complete races, unknown commits, UTC boundaries, ceiling exhaustion,
  Chat deletion and restart reconciliation; prove no negative available balance or
  duplicate charge. Check the arithmetic examples against implementation.
- Prove worst-case supplier admission, cancellation/teardown exposure, durable billing
  reconciliation, alerts and independent kill switches with mock failure injection first.
  Any real-provider verification must stay within a recorded finite test budget; the owner
  has supplied standing policy authorization, not an unlimited test allowance.
- Complete AH5 API/UI/operational evidence. Preserve ordinary Chat's one-Credit committed
  history-change behavior and free titles. Keep production Code Mode disabled while AH4.4
  is unqualified. Do not close AH5 based only on acceptance of this proposal.

## Alternatives considered

A flat Credit per agent run hides variable model/sandbox liability and changes the meaning
of existing Credits. A subscription-only allowance has the same unresolved cost exposure.
A success-only charge requires subjective grading and makes model failures an uncapped
Lambda expense. The recommended metered tariff makes the ceiling explicit and keeps model
quality separate from billing correctness, while Lambda absorbs confirmed platform faults
and usage it cannot reconcile by the deadline.
