import assert from "node:assert/strict";
import { cancelAgentRun, getAgentRun, getAgentSummary, startAgentRun } from "@lambda/api-client";
import { streamAgentRun } from "@lambda/api-client/agent-stream";
import { createApiClient } from "@lambda/api-client/client";

// Launched by the Go HTTP fixture when LAMBDA_AH5_CLIENT_E2E=1. Real HTTP, generated
// transport and SSE parser; all model, storage and sandbox providers remain mocks.
const [origin, chatId, artifactRunId, artifactId] = process.argv.slice(2);
assert.ok(origin && chatId && artifactRunId && artifactId);
Object.defineProperty(globalThis, "window", {
	value: { location: { origin } },
	configurable: true,
});
const originalFetch = globalThis.fetch;
globalThis.fetch = async (input, init) => {
	const request = new Request(input, init);
	assert.equal(new URL(request.url).origin, origin);
	request.headers.set("X-Test-User", request.headers.get("X-Test-User") ?? "alice");
	return originalFetch(request);
};
const client = createApiClient({ baseURL: origin });
try {
	const key = crypto.randomUUID();
	const body = { chatId, task: "read demo resources", scenario: "batch" as const };
	const { data: run } = await startAgentRun({ client, body, headers: { "Idempotency-Key": key } });
	const statuses: string[] = [];
	let progress = 0;
	const result = await streamAgentRun(
		run.id,
		key,
		{ task: body.task, scenario: body.scenario },
		{ onState: run => statuses.push(run.status), onProgress: () => progress++ },
	);
	assert.equal(result.unconfirmed, false);
	assert.equal(statuses.at(-1), "succeeded");
	assert.ok(progress > 0);
	const { data: summary } = await getAgentSummary({ client, path: { runId: run.id } });
	assert.equal(summary.modelCalls, 2);
	assert.equal(summary.toolsCompleted, 2);
	assert.equal(summary.chargeMicroUsd, 0);
	await streamAgentRun(run.id, key, { task: body.task, scenario: body.scenario }, {});
	assert.equal(
		(await getAgentSummary({ client, path: { runId: run.id } })).data.modelCalls,
		2,
		"replay executed another model call",
	);
	const artifactPath = `/api/agent-runs/${artifactRunId}/artifacts/${artifactId}`;
	const file = await fetch(origin + artifactPath);
	assert.equal(file.status, 200);
	assert.deepEqual(await file.json(), { value: "safe" });
	const foreign = await fetch(origin + artifactPath, { headers: { "X-Test-User": "bob" } });
	assert.equal(foreign.status, 404);
	const stopKey = crypto.randomUUID();
	const { data: stoppable } = await startAgentRun({
		client,
		body,
		headers: { "Idempotency-Key": stopKey },
	});
	await cancelAgentRun({ client, path: { runId: stoppable.id } });
	assert.equal(
		(await getAgentRun({ client, path: { runId: stoppable.id } })).data.status,
		"cancelled",
	);
	assert.equal(
		(await getAgentSummary({ client, path: { runId: stoppable.id } })).data.modelCalls,
		0,
	);
	console.log(
		"AH5 generated client/Go HTTP E2E passed: progress, replay, Stop, accounting, authorized artifact retrieval.",
	);
} finally {
	globalThis.fetch = originalFetch;
	Reflect.deleteProperty(globalThis, "window");
}
