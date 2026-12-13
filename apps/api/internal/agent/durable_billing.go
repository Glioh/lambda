package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

// AH5 billing inside durable runs (ADR 0013, ADR 0017 amendment 2026-12-12). The owner's detach
// confirms a quote computed here from the trusted tariff and frozen on the durable run. The
// reserve activity converts it into the run's hold; every paid operation (model attempt, Code
// Mode sandbox) is admitted against it under a stable operation identity before any I/O; the
// settle activity converts the hold into at most one charge from committed usage facts. An
// approval decision may extend the dispatch window, never the ceiling or prices.

const (
	// codeSandboxBudget is the sandbox time one Code Mode call may bill: its 15 s execution
	// timeout plus its 15 s cleanup bound.
	codeSandboxBudget = 30 * time.Second
	microPerMillion   = 1_000_000
)

// errBillingRefused means the hold cannot cover the next paid operation.
var errBillingRefused = errors.New("durable billing refused the operation")

// DurableBillingPlan is the trusted tariff durable runs are quoted against. It never comes from
// a client.
type DurableBillingPlan struct {
	RateVersion string
	Rates       usage.AgentRateCard
}

// SetDurableBilling enables AH5 billing for durable runs prepared afterwards. Call it before
// serving requests; without it durable runs are unbilled (the mock-only default).
func (s *Service) SetDurableBilling(credits *usage.Service, plan DurableBillingPlan) {
	s.billing, s.billingPlan = credits, plan
}

// durableQuote is the content-free quote frozen on a durable run.
type durableQuote struct {
	RateVersion        string              `json:"rate_version"`
	Rates              usage.AgentRateCard `json:"rates"`
	Ceiling            int64               `json:"ceiling"`
	SupplierCeiling    int64               `json:"supplier_ceiling"`
	InvocationCustomer int64               `json:"invocation_customer"`
	InvocationSupplier int64               `json:"invocation_supplier"`
	CodeCustomer       int64               `json:"code_customer"`
	CodeSupplier       int64               `json:"code_supplier"`
	ExpiresAt          time.Time           `json:"expires_at"`
	LastDispatchBy     time.Time           `json:"last_dispatch_by"`
	Fingerprint        [32]byte            `json:"fingerprint"`
}

// worstCase prices a reference numerator (micro-USD per million units) for the customer, with
// markup, and for the supplier, rounded up.
func worstCase(numerator int64) (int64, int64, error) {
	customer, err := usage.AgentFractionalPrice(numerator, microPerMillion)

	return customer, (numerator + microPerMillion - 1) / microPerMillion, err
}

// quoteDurable prices a run's worst case: its model invocation budget plus one paid retry after
// an unknown outcome, each at the full uncached input and output limits, plus one Code Mode
// sandbox budget when Code Mode is wired. Expected cache discounts are never counted.
func (s *Service) quoteDurable(runID uuid.UUID, config string, request []byte, now time.Time) ([]byte, error) {
	rates, limits := s.billingPlan.Rates, limitsFor(config)

	invocationCustomer, invocationSupplier, err := worstCase(
		limits.inputTokens*rates.InputPerMillion + maxOutputTokens*rates.OutputPerMillion,
	)
	if err != nil {
		return nil, ErrInvalidRequest
	}

	q := durableQuote{
		RateVersion: s.billingPlan.RateVersion, Rates: rates,
		InvocationCustomer: invocationCustomer, InvocationSupplier: invocationSupplier,
		ExpiresAt: now.Add(usage.AgentQuoteWindow), LastDispatchBy: now.Add(usage.AgentQuoteWindow),
	}

	if s.codeSandbox != nil {
		q.CodeCustomer, q.CodeSupplier, err = worstCase(
			codeSandboxBudget.Milliseconds() * rates.SandboxPerSecond * 1000,
		)
		if err != nil {
			return nil, ErrInvalidRequest
		}
	}

	paid := int64(limits.attempts) + 1
	q.Ceiling = max(paid*q.InvocationCustomer+q.CodeCustomer, 1)
	q.SupplierCeiling = paid*q.InvocationSupplier + q.CodeSupplier

	if q.Ceiling > microPerMillion || q.SupplierCeiling > microPerMillion {
		return nil, ErrInvalidRequest
	}

	q.Fingerprint = sha256.Sum256(fmt.Appendf(nil, "agent-durable-quote-v1\x00%s\x00%s\x00%d\x00%d\x00%s",
		runID, q.RateVersion, q.Ceiling, q.SupplierCeiling, request))

	return json.Marshal(q)
}

func storedQuote(d durableRun) (*durableQuote, error) {
	if len(d.durable.Quote) == 0 {
		return nil, nil //nolint:nilnil // An unbilled run has no quote.
	}

	var q durableQuote
	if err := json.Unmarshal(d.durable.Quote, &q); err != nil {
		return nil, ErrIdentityMismatch
	}

	return &q, nil
}

// ReserveDurable converts the run's confirmed quote into its hold, once. A replay returns the
// existing hold; a quote that expired before the first reservation, or a hold the balance and
// limits cannot cover, ends the run budget_exhausted/billing before any paid work.
func (s *Service) ReserveDurable(ctx context.Context, runID uuid.UUID, epoch int64) (DurableStep, error) {
	d, err := s.fenceDurable(ctx, runID, epoch)
	if err != nil {
		return DurableStep{}, err
	}

	q, err := storedQuote(d)
	if err != nil || q == nil {
		return DurableStep{}, err
	}

	if s.billing == nil {
		return s.durableTerminal(ctx, d, "failed", "billing_unavailable")
	}

	_, err = s.billing.ReserveAgent(ctx, usage.AgentQuote{
		Rates:           q.Rates,
		RunID:           runID,
		UserID:          d.run.UserID,
		Fingerprint:     q.Fingerprint,
		RateVersion:     q.RateVersion,
		Ceiling:         q.Ceiling,
		SupplierCeiling: q.SupplierCeiling,
		ExpiresAt:       q.ExpiresAt,
		LastDispatchBy:  q.LastDispatchBy,
	})

	switch {
	case errors.Is(err, usage.ErrAgentBudget):
		return s.durableTerminal(ctx, d, "budget_exhausted", "billing")
	case errors.Is(err, usage.ErrAgentBillingIdentity):
		return s.durableTerminal(ctx, d, "failed", "billing_identity")
	case err != nil:
		return DurableStep{}, err
	}

	return DurableStep{}, nil
}

// admitDurable binds one paid operation's maximum liability to its stable identity before I/O.
func (s *Service) admitDurable(
	ctx context.Context, d durableRun, operationID uuid.UUID, kind string, customer, supplier int64,
) error {
	q, err := storedQuote(d)
	if err != nil || q == nil {
		return err
	}

	if s.billing == nil {
		return errBillingRefused
	}

	_, err = s.billing.AdmitAgentOperation(ctx, d.run.UserID, d.run.ID, usage.AgentOperation{
		ID: operationID, Digest: sha256.Sum256([]byte(kind + "\x00" + operationID.String())),
		CustomerMax: customer, SupplierMax: supplier,
	})
	if errors.Is(err, usage.ErrAgentBudget) || errors.Is(err, usage.ErrAgentBillingIdentity) ||
		errors.Is(err, pgx.ErrNoRows) {
		return errBillingRefused
	}

	return err
}

func (s *Service) admitDurableInvocation(ctx context.Context, d durableRun, attemptID uuid.UUID) error {
	q, err := storedQuote(d)
	if err != nil || q == nil {
		return err
	}

	return s.admitDurable(ctx, d, attemptID, "model", q.InvocationCustomer, q.InvocationSupplier)
}

func (s *Service) admitDurableCode(
	ctx context.Context,
	d durableRun,
	key agentdb.GetAgentDurableCodeParams,
	attempt int16,
) error {
	q, err := storedQuote(d)
	if err != nil || q == nil {
		return err
	}

	id := uuid.NewSHA1(
		key.RunID,
		fmt.Appendf(nil, "agent-durable-code:%s:%s:%d", key.InvocationID, key.ProviderCallID, attempt),
	)

	return s.admitDurable(ctx, d, id, "code", q.CodeCustomer, q.CodeSupplier)
}

// extendDurableDispatch extends the hold's dispatch window after the owner resolved an approval
// the run waited for, keyed by that approval. A refused extension is not an error here: the next
// paid operation is then refused admission and the run ends budget_exhausted/billing.
func (s *Service) extendDurableDispatch(
	ctx context.Context,
	d durableRun,
	invocationID uuid.UUID,
	callID string,
) error {
	q, err := storedQuote(d)
	if err != nil || q == nil || s.billing == nil {
		return err
	}

	approval, err := s.q.GetAgentApprovalState(ctx, agentdb.GetAgentApprovalStateParams{
		RunID: d.run.ID, InvocationID: invocationID, ProviderCallID: callID,
	})
	if err != nil {
		return err
	}

	if approval.State == "pending" {
		return nil
	}

	_, err = s.billing.ExtendAgentDispatch(
		ctx,
		d.run.UserID,
		d.run.ID,
		approval.ID,
		time.Now().Add(usage.AgentQuoteWindow),
	)
	if errors.Is(err, usage.ErrAgentBudget) {
		return nil
	}

	return err
}

// platformFaults are terminal reasons attributable to Lambda; their runs are waived (AH5.2).
func platformFault(reason string) bool {
	switch reason {
	case "durable_activity_failed", "durable_claim_failed", "workflow_lost", "continuation_lost", "billing_identity":
		return true
	default:
		return false
	}
}

// SettleDurable converts a terminal run's hold into at most one charge. Facts derive only from
// committed rows that can no longer change once the run is terminal, so every retry computes the
// same settlement and usage.SettleAgent's digest check makes a duplicate a no-op. Unknown usage
// (an attempt without a recorded result, unmetered sandbox time) keeps the bill pending for
// reconciliation; it is never guessed.
func (s *Service) SettleDurable(ctx context.Context, runID uuid.UUID) error {
	run, err := s.q.GetAgentRunByID(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The Chat was deleted with its facts; the hold stays pending until reconciliation.
		return nil
	}

	if err != nil || run.Status == "running" {
		return err
	}

	durable, err := s.q.GetAgentDurableRun(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && len(durable.Quote) == 0 || s.billing == nil {
		return nil
	}

	if err != nil {
		return err
	}

	q, err := storedQuote(durableRun{durable: durable})
	if err != nil {
		return err
	}

	facts, err := s.settlementFacts(ctx, run, q)
	if err != nil {
		return err
	}

	_, err = s.billing.SettleAgent(ctx, run.UserID, runID, facts)
	if errors.Is(err, pgx.ErrNoRows) {
		// Never reserved (refused at admission): nothing to settle.
		return nil
	}

	if errors.Is(err, usage.ErrAgentBillingIdentity) {
		return ErrIdentityMismatch
	}

	return err
}

func (s *Service) settlementFacts(
	ctx context.Context,
	run agentdb.AgentRun,
	q *durableQuote,
) (usage.AgentSettlement, error) {
	attempts, err := s.q.ListAgentAttemptUsage(ctx, run.ID)
	if err != nil {
		return usage.AgentSettlement{}, err
	}

	unsettled, err := s.q.CountAgentUnsettledDurableWork(ctx, run.ID)
	if err != nil {
		return usage.AgentSettlement{}, err
	}

	var (
		metered usage.AgentMeteredUsage
		final   = unsettled.Attempts == 0 && (unsettled.Code == 0 || q.Rates.SandboxPerSecond == 0)
		known   = false
	)

	for _, a := range attempts {
		var detail storedUsage

		_ = json.Unmarshal(a.UsageDetail, &detail)

		metered.Input += a.UsageInput
		metered.Output += a.UsageOutput

		if detail.CachedInput != nil {
			metered.CachedInput += *detail.CachedInput
		}

		final = final && a.UsageCertainty == "final"
		known = known || a.UsageCertainty != "unknown"
	}

	var reason struct {
		Reason string `json:"reason"`
	}

	_ = json.Unmarshal(run.TerminalResult, &reason)

	certainty := "unknown"

	switch {
	case final:
		certainty = "final"
	case known:
		certainty = "partial"
	}

	total, err := usage.MeteredAgentPrice(q.Rates, metered)
	if err != nil {
		return usage.AgentSettlement{}, err
	}

	evidence, _ := json.Marshal(struct {
		Run       uuid.UUID                                 `json:"run"`
		Attempts  []agentdb.ListAgentAttemptUsageRow        `json:"attempts"`
		Unsettled agentdb.CountAgentUnsettledDurableWorkRow `json:"unsettled"`
		Reason    string                                    `json:"reason"`
	}{run.ID, attempts, unsettled, reason.Reason})

	facts := usage.AgentSettlement{
		Total: total, Certainty: certainty, PlatformFault: platformFault(reason.Reason),
		EvidenceDigest: sha256.Sum256(evidence),
	}
	if final {
		facts.Usage = &metered
	}

	return facts, nil
}
