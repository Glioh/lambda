# ADR 0013: Staged Agent Billing and Test Budget (AH-ADR6)

- Status: Accepted for internal mock-only AH1; Stage 2 policy accepted for implementation on 2026-12-10, activation requirements remain
- Date: 2026-12-09
- Related: PRD §§3, 11.3, 14; proposed AH-ADR8 in ADR 0012; accepted ADR 0008

The original stages below preserve the historical authorization boundary. The owner accepted
the linked Stage 2 tariff and authorized implementation and future paid policy decisions on
2026-12-10. That acceptance supersedes earlier unresolved-pricing wording for AH5; operational
configuration, finite budgets and qualification requirements still apply.

## Stage 0: current authorized default

Agent evaluations and development default to deterministic mocks/local fixtures, with
external provider calls, connector calls and paid sandbox provisioning disabled. Approved
live-test spend ceiling is **$0** until the product/billing owner records explicit bounded
authorization. Missing, malformed or exhausted budget means fail closed before initiating a
paid operation. No developer subscription, API key or existing Chat Credit is implicit
authorization to spend for an experiment. Ordinary Chat's accepted one-Credit history-change
rule remains unchanged (ADR 0004/current architecture); agent activity never silently
inherits that price or Credit semantics.

## Stage 1: separately authorized live test (not granted)

Before any paid call/provisioning, a written approval must fill every field below. Empty
fields mean no execution:

| Approval field                                        | Required value                                      |
| ----------------------------------------------------- | --------------------------------------------------- |
| Approving product/billing owner and security reviewer | Named individuals and dated approval                |
| Experiment / commit / task corpus                     | Immutable identifiers and allowed purpose           |
| Provider, model, executor, region and account         | Exact approved destinations/configuration           |
| Total spend ceiling and currency                      | Explicit finite amount; no standing authorization   |
| Per-run and per-invocation ceiling                    | Finite limits plus call/token/time/resource caps    |
| Eligible users/tasks and maximum attempts             | Explicit allowlist and retry policy                 |
| Start/end window and stop contact                     | Expiry and named operator                           |
| Metering source and uncertainty handling              | Source, freshness and behavior when absent/partial  |
| Settlement and evidence destination                   | Reconciliation owner and redacted evidence location |

Reserve the maximum authorized amount before admission where the provider can charge
without a usable usage report. Release unused reservation only after a reconciled terminal
outcome. Never admit a call when remaining budget cannot cover its maximum permitted charge.
Stop new work at the ceiling; retain completed evidence and mark active unknown work
`incomplete`/usage `unknown`. No automatic extra budget or best-of-N retry.

## Stage 2: paid product policy (separate decision)

The [AH5.2 paid policy proposal](../research/agent-harness-ah52-paid-policy-proposal.md)
was explicitly accepted by the repository owner on 2026-12-10 for implementation, including
its prices, holds, settlement and proposed financial-retention scope. The owner also granted
standing authorization to apply future policy proposals, including paid policies, without
another policy-permission question. Apply recorded limits; absent numerical rate cards,
payment integration or required operational/security evidence still fails closed. This
acceptance does not qualify production Code Mode or supply a new evaluation manifest.

Before paid agent availability, product/billing must define and approve a user-visible pricing
model, admission reservation, per-run and account limits, Credit or currency relationship,
price changes, cancellation, retries, refunds (if any), taxes/receipts as applicable, usage
uncertainty, settlement and dispute/support behavior. No value is selected here. No pricing
is delegated to Vevo.

For implementation review, distinguish:

- **Reservation:** idempotent upper-bound hold before cost-incurring execution.
- **Usage report:** provider/executor facts with `final`, `partial` or `unknown` certainty;
  absence is unknown, not zero.
- **Settlement:** one idempotent final charge/release per logical invocation or run according
  to accepted policy; duplicate reports cannot charge twice.
- **Retry:** new attempt identity and potential new cost; must fit remaining reservation and
  declared retry policy. Replaying an already settled logical result incurs no new charge.
- **Cancellation:** stop new work and reconcile active usage; cancellation is not an automatic
  refund or proof that the provider stopped billing.
- **Unknown commit/usage:** reconcile by stable IDs and provider evidence; do not resubmit
  blindly or settle a guessed amount. Keep the User-facing state explicitly incomplete until
  resolved under accepted policy.

## Unresolved owners and gates

- **Product/billing owner:** explicitly approve any Stage 1 spend ceiling and later choose
  Stage 2 pricing, reservations, settlement, cancellation/refund and user disclosure.
- **Security owner:** approve provider/account scope, credential handling, retention and
  external-service exposure for a specific experiment.
- **Evaluation owner:** validate experiment manifest, attempt count, cost measurement and
  stop behavior against AH-ADR8.
- **Go lead:** design idempotent accounting only after policy is accepted; preserve existing
  ordinary Chat Credit behavior.
- **Operations owner:** verify budget alert and kill-switch path before a live run.

No individual owner acceptance, bounded spend authorization, provider price or agent billing
rule was found in issues #82/#86 or reviewed source on 2026-12-09. Therefore live paid tests
and paid agent availability remain blocked. Any future authorization is specific to its
experiment and does not imply a product price.

## Acceptance scope

On 2026-12-09, the repository owner explicitly accepted ADRs 0009–0014 in the
implementation session for internal mock-only AH1, including lifecycle, authorization,
retention, inference and finite mock budgets. This supersedes pending-acceptance language
below only within that scope. Recommendations remain gated for live services, paid tests,
pricing, executor selection and Vevo integration. Historical proposal wording records the
reviewed design; it is not evidence of implemented behavior or real-service conformance.
