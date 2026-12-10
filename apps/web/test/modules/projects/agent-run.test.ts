import assert from "node:assert/strict";
import { after, before, it, mock } from "node:test";
import type { AgentRun, RunSummary } from "@lambda/api-client/types";

const summary: RunSummary = {
	actions: [],
	artifacts: [],
	billingStatus: "free",
	cachedInputTokens: { certainty: "unknown" },
	ceilingMicroUsd: 0,
	chargeMicroUsd: 0,
	inputTokens: { certainty: "unknown" },
	outputTokens: { certainty: "unknown" },
	sandboxMilliseconds: { certainty: "final", observed: 0 },
	storageBytes: { certainty: "final", observed: 0 },
	modelCostMicroUsd: { certainty: "unknown" },
	toolCostMicroUsd: { certainty: "unknown" },
	sandboxCostMicroUsd: { certainty: "unknown" },
	storageCostMicroUsd: { certainty: "unknown" },
	supplierCostMicroUsd: { certainty: "final", observed: 0 },
	modelCalls: 1,
	toolCalls: 0,
	toolsCompleted: 0,
	maxModelCalls: 2,
	maxToolCalls: 4,
	maxSeconds: 60,
};
let executions = 0;
let starts = 0;
let cancels = 0;
let reads = 0;
let status: AgentRun["status"] = "incomplete";
let disconnect = false;
let abortDuringStart: AbortController | undefined;
mock.module("@lambda/api-client", {
	namedExports: {
		startAgentRun: async () => {
			starts++;
			abortDuringStart?.abort();
			return { data: { id: "run-1", chatId: "chat-1", status: "created" } };
		},
		cancelAgentRun: async () => {
			cancels++;
			return { data: { id: "run-1", chatId: "chat-1", status: "cancelled" } };
		},
		getAgentRun: async () => {
			reads++;
			return { data: { id: "run-1", chatId: "chat-1", status } };
		},
		getAgentSummary: async () => ({ data: summary }),
	},
});
mock.module("@lambda/api-client/agent-stream", {
	namedExports: {
		streamAgentRun: async () => {
			executions++;
			if (disconnect) throw new Error("connection lost");
			return { unconfirmed: true, stopped: false };
		},
	},
});
let executePreviewRun: typeof import("@/modules/projects/lib/agent-run").executePreviewRun;
before(async () => {
	({ executePreviewRun } = await import("@/modules/projects/lib/agent-run"));
});
after(() => mock.restoreAll());

it("reconciles a broken execution connection without re-executing or retrying start", async () => {
	disconnect = true;
	const states: AgentRun[] = [];
	await executePreviewRun(
		"chat-1",
		"task",
		new AbortController().signal,
		run => states.push(run),
		() => {},
	);
	assert.equal(executions, 1);
	assert.equal(starts, 1);
	assert.equal(reads, 1);
	assert.equal(states.at(-1)?.status, "incomplete");
});

it("Stop during admission still cancels the admitted identity before any execution", async () => {
	const abort = new AbortController();
	abortDuringStart = abort;
	const previous = executions;
	await executePreviewRun(
		"chat-1",
		"task",
		abort.signal,
		() => {},
		() => {},
	);
	abortDuringStart = undefined;
	assert.equal(executions, previous);
	assert.equal(cancels, 1);
});

it("keeps a still-running outcome explicitly unconfirmed", async () => {
	status = "running";
	disconnect = true;
	await assert.rejects(
		executePreviewRun(
			"chat-1",
			"task",
			new AbortController().signal,
			() => {},
			() => {},
		),
		/unconfirmed/,
	);
});
