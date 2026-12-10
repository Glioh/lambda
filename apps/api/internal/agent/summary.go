package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Quantity preserves absent versus explicit zero. Observed is a lower bound when partial.
type Quantity struct {
	Certainty string `json:"certainty" enum:"final,partial,unknown"`
	Observed  *int64 `json:"observed,omitempty"`
}

// RunSummary derives retained progress from committed records, never provider deltas.
type RunSummary struct {
	Actions              []RunAction   `json:"actions"`
	ModelCalls           int           `json:"modelCalls"`
	ToolCalls            int           `json:"toolCalls"`
	ToolsCompleted       int           `json:"toolsCompleted"`
	InputTokens          Quantity      `json:"inputTokens"`
	OutputTokens         Quantity      `json:"outputTokens"`
	CachedInputTokens    Quantity      `json:"cachedInputTokens"`
	SandboxMilliseconds  Quantity      `json:"sandboxMilliseconds"`
	StorageBytes         Quantity      `json:"storageBytes"`
	SupplierCostMicroUSD Quantity      `json:"supplierCostMicroUsd"`
	ModelCostMicroUSD    Quantity      `json:"modelCostMicroUsd"`
	ToolCostMicroUSD     Quantity      `json:"toolCostMicroUsd"`
	SandboxCostMicroUSD  Quantity      `json:"sandboxCostMicroUsd"`
	StorageCostMicroUSD  Quantity      `json:"storageCostMicroUsd"`
	ChargeMicroUSD       int64         `json:"chargeMicroUsd"`
	CeilingMicroUSD      int64         `json:"ceilingMicroUsd"`
	BillingStatus        string        `json:"billingStatus" enum:"free,pending,settled"`
	MaxModelCalls        int           `json:"maxModelCalls"`
	MaxToolCalls         int           `json:"maxToolCalls"`
	MaxSeconds           int           `json:"maxSeconds"`
	Artifacts            []RunArtifact `json:"artifacts"`
}

// RunAction is a bounded display of a committed read-only tool result.
type RunAction struct {
	Name      string `json:"name" maxLength:"128"`
	State     string `json:"state" enum:"reserved,completed"`
	Result    string `json:"result,omitempty" maxLength:"1024"`
	Truncated bool   `json:"truncated"`
}

// RunArtifact contains authorized metadata only; keys and capabilities stay private.
type RunArtifact struct {
	ID          string `json:"id" format:"uuid"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	ByteSize    int64  `json:"byteSize"`
}

func knownQuantity(n int64) Quantity { return Quantity{Certainty: "final", Observed: &n} }

type usageTotal struct {
	sum   int64
	known int
	final bool
}

func (t *usageTotal) add(value int64, present, final bool) {
	if present {
		t.sum += value
		t.known++
	}

	t.final = t.final && present && final
}

func (t usageTotal) quantity(count int) Quantity {
	if t.known == 0 && count > 0 {
		return Quantity{Certainty: "unknown"}
	}

	q := knownQuantity(t.sum)
	if !t.final {
		if t.known == 0 {
			return Quantity{Certainty: "unknown"}
		}

		q.Certainty = "partial"
	}

	return q
}

func aggregateUsage(attempts []agentdb.AgentAttempt, terminal bool) (Quantity, Quantity, Quantity) {
	input, output, cache := usageTotal{final: terminal}, usageTotal{final: terminal}, usageTotal{final: terminal}

	for _, attempt := range attempts {
		var stored storedUsage

		_ = json.Unmarshal(attempt.UsageDetail, &stored)
		final := attempt.UsageCertainty == "final"
		available := attempt.UsageCertainty != "unknown"
		input.add(attempt.UsageInput, available && (stored.InputKnown || final), final)
		output.add(attempt.UsageOutput, available && (stored.OutputKnown || final), final)

		cached := int64(0)
		if stored.CachedInput != nil {
			cached = *stored.CachedInput
		}

		cache.add(cached, available && stored.CachedInput != nil, final)
	}

	return input.quantity(len(attempts)), output.quantity(len(attempts)), cache.quantity(len(attempts))
}

// Summary authorizes before reading any child records. Public routes are mock-only:
// no charge does not imply unobserved supplier consumption was zero.
func (s *Service) Summary(ctx context.Context, u user.User, runID uuid.UUID) (RunSummary, error) {
	run, err := s.Get(ctx, u, runID)
	if err != nil {
		return RunSummary{}, err
	}

	unknown := Quantity{Certainty: "unknown"}
	out := RunSummary{
		InputTokens:          unknown,
		OutputTokens:         unknown,
		CachedInputTokens:    unknown,
		SandboxMilliseconds:  unknown,
		StorageBytes:         unknown,
		SupplierCostMicroUSD: unknown,
		ModelCostMicroUSD:    unknown,
		ToolCostMicroUSD:     unknown,
		SandboxCostMicroUSD:  unknown,
		StorageCostMicroUSD:  unknown,
		BillingStatus:        "free",
		MaxModelCalls:        int(limitsFor(run.ConfigVersion).attempts),
		MaxToolCalls:         maxToolExecutions,
		MaxSeconds:           int(maxRunDuration.Seconds()),
		Artifacts:            []RunArtifact{},
		Actions:              []RunAction{},
	}

	attempts, err := s.q.ListAgentAttempts(ctx, runID)
	if err != nil {
		return out, err
	}

	out.ModelCalls = len(attempts)
	out.InputTokens, out.OutputTokens, out.CachedInputTokens = aggregateUsage(attempts, run.Status != "running")

	executions, err := s.q.ListAgentExecutions(ctx, runID)
	if err != nil {
		return out, err
	}

	for _, execution := range executions {
		action := publicAction(execution.ToolName, execution.State, execution.Result)

		out.Actions = append(out.Actions, action)
		out.ToolCalls++
		if execution.State == "completed" {
			out.ToolsCompleted++
		}
	}

	if run.ConfigVersion == "mock-v1" {
		out.CachedInputTokens = knownQuantity(0)
		out.SandboxMilliseconds = knownQuantity(0)
		out.ModelCostMicroUSD = knownQuantity(0)
		out.ToolCostMicroUSD = knownQuantity(0)
	}

	out.SandboxMilliseconds, err = s.sandboxElapsed(ctx, runID)
	if err != nil {
		return out, err
	}

	if out.SandboxMilliseconds.Observed != nil && *out.SandboxMilliseconds.Observed == 0 &&
		out.SandboxMilliseconds.Certainty == "final" {
		out.SandboxCostMicroUSD = knownQuantity(0)
	}

	if s.contextArtifacts != nil {
		items, listErr := s.contextArtifacts.List(ctx, u.ID, runID)
		if listErr != nil {
			return out, listErr
		}

		var size int64
		for _, item := range items {
			size += item.ByteSize
			out.Artifacts = append(out.Artifacts, RunArtifact{
				ID: item.ID.String(), Name: item.Name, ContentType: item.ContentType, ByteSize: item.ByteSize,
			})
		}

		out.StorageBytes = knownQuantity(size)
	} else {
		out.StorageBytes = knownQuantity(0)
		out.StorageCostMicroUSD = knownQuantity(0)
	}

	if allKnownZero(out.ModelCostMicroUSD, out.ToolCostMicroUSD, out.SandboxCostMicroUSD, out.StorageCostMicroUSD) {
		out.SupplierCostMicroUSD = knownQuantity(0)
	}

	return out, nil
}

func allKnownZero(quantities ...Quantity) bool {
	for _, quantity := range quantities {
		if quantity.Certainty != "final" || quantity.Observed == nil || *quantity.Observed != 0 {
			return false
		}
	}

	return true
}

func publicAction(name, state string, result []byte) RunAction {
	action := RunAction{Name: name, State: state}
	// Only the explicitly public mock's validated result is exposed here.
	if name == mockToolName {
		action.Result = string(result)
		if len(action.Result) > 1024 {
			action.Result = action.Result[:1024]
			action.Truncated = true
		}
	}

	return action
}

func (s *Service) sandboxElapsed(ctx context.Context, runID uuid.UUID) (Quantity, error) {
	owner, ok := s.releaser.(*sandbox.Service)
	if !ok {
		return knownQuantity(0), nil
	}

	row, err := owner.Allocation(ctx, runID)
	if errors.Is(err, sandbox.ErrSandboxUnavailable) {
		return knownQuantity(0), nil
	}

	if err != nil {
		return Quantity{}, err
	}

	end := row.DestroyedAt
	final := !end.IsZero()
	if end.IsZero() {
		end = time.Now()
	}

	q := knownQuantity(max(end.Sub(row.CreatedAt).Milliseconds(), 0))
	if !final {
		q.Certainty = "partial"
	}

	return q, nil
}

// ReadArtifact authorizes both the run and artifact owner before returning bounded bytes.
func (s *Service) ReadArtifact(ctx context.Context, u user.User, runID, id uuid.UUID) (artifact.Content, error) {
	if _, err := s.Get(ctx, u, runID); err != nil {
		return artifact.Content{}, err
	}

	if s.contextArtifacts == nil {
		return artifact.Content{}, ErrRunNotFound
	}

	meta, err := s.contextArtifacts.Get(ctx, u.ID, id)
	if err != nil || meta.RunID != runID {
		return artifact.Content{}, ErrRunNotFound
	}

	return s.contextArtifacts.Read(ctx, u.ID, id)
}
