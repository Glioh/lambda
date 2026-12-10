import assert from "node:assert/strict";
import { it } from "node:test";
import { isRunSummary } from "../src/agent-summary";

it("validates bounded progress and rejects private fields, malformed counts and absent final usage", () => {
	const value = {
		actions: [],
		artifacts: [],
		billingStatus: "free",
		cachedInputTokens: { certainty: "unknown" },
		ceilingMicroUsd: 0,
		chargeMicroUsd: 0,
		inputTokens: { certainty: "partial", observed: 0 },
		outputTokens: { certainty: "unknown" },
		sandboxMilliseconds: { certainty: "final", observed: 0 },
		storageBytes: { certainty: "final", observed: 0 },
		modelCostMicroUsd: { certainty: "unknown" },
		toolCostMicroUsd: { certainty: "unknown" },
		sandboxCostMicroUsd: { certainty: "unknown" },
		storageCostMicroUsd: { certainty: "unknown" },
		supplierCostMicroUsd: { certainty: "unknown" },
		modelCalls: 1,
		toolCalls: 0,
		toolsCompleted: 0,
		maxModelCalls: 2,
		maxToolCalls: 4,
		maxSeconds: 60,
	};
	assert.equal(isRunSummary(value), true);
	assert.equal(isRunSummary({ ...value, continuation: "private" }), false);
	assert.equal(isRunSummary({ ...value, inputTokens: { certainty: "final" } }), false);
	assert.equal(isRunSummary({ ...value, modelCalls: -1 }), false);
	assert.equal(
		isRunSummary({
			...value,
			actions: [{ name: "mock", state: "completed", truncated: false, result: "x".repeat(1025) }],
		}),
		false,
	);
});
