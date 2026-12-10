package usage

import "encoding/json"

// AgentRateCard is a trusted, immutable USD reference tariff. No identifiers are secrets.
// Token rates are micro-USD per million tokens; sandbox rates are micro-USD per second.
type AgentRateCard struct {
	ModelSnapshot    string
	InputPerMillion  int64
	CachedPerMillion int64
	OutputPerMillion int64
	SandboxPerSecond int64
}

func (r AgentRateCard) valid() bool {
	return r.ModelSnapshot != "" && len(r.ModelSnapshot) <= 128 && validTokenRate(r.InputPerMillion) &&
		validTokenRate(r.CachedPerMillion) && validTokenRate(r.OutputPerMillion) &&
		r.CachedPerMillion <= r.InputPerMillion && r.SandboxPerSecond >= 0 && r.SandboxPerSecond <= 1_000_000
}

func validTokenRate(rate int64) bool { return rate >= 0 && rate <= 1_000_000_000 }

func sameRateCard(data []byte, rates AgentRateCard) bool {
	var stored AgentRateCard
	return json.Unmarshal(data, &stored) == nil && stored == rates
}

// AgentMeteredUsage is confirmed billable usage, with cached input a subset of Input.
// Missing provider quantities cannot be passed here as guessed zero.
type AgentMeteredUsage struct{ Input, CachedInput, Output, SandboxMilliseconds int64 }

// MeteredAgentPrice charges cached input once and rounds only the combined run cost.
// Tax is unsupported by this initial internal core; paid activation needs its integration.
func MeteredAgentPrice(r AgentRateCard, u AgentMeteredUsage) (int64, error) {
	if !r.valid() || u.Input < 0 || u.Input > 1_000_000 || u.CachedInput < 0 || u.CachedInput > u.Input ||
		u.Output < 0 ||
		u.Output > 1_000_000 ||
		u.SandboxMilliseconds < 0 ||
		u.SandboxMilliseconds > 300_000 {
		return 0, ErrAgentBudget
	}

	numerator := (u.Input-u.CachedInput)*r.InputPerMillion + u.CachedInput*r.CachedPerMillion +
		u.Output*r.OutputPerMillion + u.SandboxMilliseconds*r.SandboxPerSecond*1000

	return AgentFractionalPrice(numerator, 1_000_000)
}
