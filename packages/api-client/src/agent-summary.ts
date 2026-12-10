import type { RunSummary } from "./generated/types/RunSummary";

function record(value: unknown): value is Record<string, unknown> {
	return !!value && typeof value === "object" && !Array.isArray(value);
}
function keys(value: Record<string, unknown>, allowed: string[]) {
	return Object.keys(value).every(key => allowed.includes(key));
}
function integer(value: unknown, maximum = Number.MAX_SAFE_INTEGER) {
	return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 && value <= maximum;
}
function quantity(value: unknown) {
	return (
		record(value) &&
		keys(value, ["certainty", "observed"]) &&
		["final", "partial", "unknown"].includes(String(value.certainty)) &&
		(value.observed === undefined || integer(value.observed)) &&
		(value.certainty !== "final" || value.observed !== undefined)
	);
}

/** Validate retained progress before it enters UI state; private extra fields fail closed. */
export function isRunSummary(value: unknown): value is RunSummary {
	if (
		!record(value) ||
		!keys(value, [
			"$schema",
			"actions",
			"artifacts",
			"billingStatus",
			"cachedInputTokens",
			"ceilingMicroUsd",
			"chargeMicroUsd",
			"inputTokens",
			"maxModelCalls",
			"maxSeconds",
			"maxToolCalls",
			"modelCalls",
			"outputTokens",
			"sandboxMilliseconds",
			"storageBytes",
			"supplierCostMicroUsd",
			"modelCostMicroUsd",
			"toolCostMicroUsd",
			"sandboxCostMicroUsd",
			"storageCostMicroUsd",
			"toolCalls",
			"toolsCompleted",
		])
	)
		return false;
	if (
		![
			"inputTokens",
			"outputTokens",
			"cachedInputTokens",
			"sandboxMilliseconds",
			"storageBytes",
			"supplierCostMicroUsd",
			"modelCostMicroUsd",
			"toolCostMicroUsd",
			"sandboxCostMicroUsd",
			"storageCostMicroUsd",
		].every(key => quantity(value[key]))
	)
		return false;
	if (
		![
			"modelCalls",
			"toolCalls",
			"toolsCompleted",
			"maxModelCalls",
			"maxToolCalls",
			"maxSeconds",
			"chargeMicroUsd",
			"ceilingMicroUsd",
		].every(key => integer(value[key]))
	)
		return false;
	if (!["free", "pending", "settled"].includes(String(value.billingStatus))) return false;
	if (
		!Array.isArray(value.artifacts) ||
		value.artifacts.length > 10 ||
		!value.artifacts.every(
			item =>
				record(item) &&
				keys(item, ["id", "name", "contentType", "byteSize"]) &&
				typeof item.id === "string" &&
				/^[0-9a-f-]{36}$/i.test(item.id) &&
				typeof item.name === "string" &&
				item.name.length <= 255 &&
				typeof item.contentType === "string" &&
				item.contentType.length <= 255 &&
				integer(item.byteSize, 25 * 1024 * 1024),
		)
	)
		return false;
	return (
		Array.isArray(value.actions) &&
		value.actions.length <= 4 &&
		value.actions.every(
			item =>
				record(item) &&
				keys(item, ["name", "state", "result", "truncated"]) &&
				typeof item.name === "string" &&
				item.name.length <= 128 &&
				["reserved", "completed"].includes(String(item.state)) &&
				typeof item.truncated === "boolean" &&
				(item.result === undefined ||
					(typeof item.result === "string" && item.result.length <= 1024)),
		)
	);
}
