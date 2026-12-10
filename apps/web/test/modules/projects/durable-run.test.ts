import assert from "node:assert/strict";
import { after, before, it, mock } from "node:test";
import type { AgentApproval } from "@lambda/api-client/types";

const calls: { operation: string; options: unknown }[] = [];
let detachFails = false;
mock.module("@lambda/api-client", {
	namedExports: {
		startAgentRun: async (options: unknown) => {
			calls.push({ operation: "start", options });
			return { data: { id: "run-1", chatId: "chat-1", status: "created" } };
		},
		detachAgentRun: async (options: unknown) => {
			calls.push({ operation: "detach", options });
			if (detachFails) throw new Error("Lost response");
			return { data: { id: "run-1", chatId: "chat-1", status: "running" } };
		},
		decideAgentApproval: async (options: unknown) => {
			calls.push({ operation: "decide", options });
			return { data: {} };
		},
	},
});
let durable: typeof import("@/modules/projects/lib/durable-run");
before(async () => {
	durable = await import("@/modules/projects/lib/durable-run");
});
after(() => mock.restoreAll());

export const approval: AgentApproval = {
	id: "approval-1",
	action: "Create issue",
	target: "Glioh/lambda",
	impact: "Publishes a new issue",
	toolName: "github.create_issue",
	toolVersion: "v1",
	argumentDigest: "a".repeat(64),
	expiresAt: "2099-01-01T00:00:00Z",
	state: "pending",
};

it("requires explicit durable availability, independently of request-owned admission", () => {
	for (const value of [
		undefined,
		{},
		{ enabled: true, requestOwned: true },
		{ enabled: true, durable: false },
		{ enabled: false, durable: true },
	]) {
		assert.equal(durable.durableRunsAvailable(value), false);
	}
	assert.equal(durable.durableRunsAvailable({ enabled: true, durable: true }), true);
});

it("retains run identity before detach, sends the same task/key and never repeats uncertain detach", async () => {
	calls.length = 0;
	detachFails = true;
	let admitted = "";
	await assert.rejects(
		durable.startDurableRun("chat-1", "demo task", id => {
			admitted = id;
			assert.deepEqual(
				calls.map(call => call.operation),
				["start"],
			);
		}),
		/Lost response/,
	);
	assert.equal(admitted, "run-1");
	assert.deepEqual(
		calls.map(call => call.operation),
		["start", "detach"],
	);
	const start = calls[0].options;
	assert.ok(start && typeof start === "object" && "headers" in start);
	assert.deepEqual(calls[1].options, {
		path: { runId: "run-1" },
		body: { task: "demo task", scenario: "batch" },
		headers: start.headers,
	});
	detachFails = false;
});

it("approves and denies exactly the displayed approval digest", async () => {
	for (const decision of ["approve", "deny"] as const) {
		await durable.decideDurableApproval("run-1", approval, decision);
		assert.deepEqual(calls.at(-1), {
			operation: "decide",
			options: {
				path: { runId: "run-1", approvalId: approval.id },
				body: { decision, argumentDigest: approval.argumentDigest },
			},
		});
	}
});

it("restores per-chat run identity and per-run cursors, and tolerates blocked or invalid storage", t => {
	const storage = new Map<string, string>();
	Object.defineProperty(globalThis, "sessionStorage", {
		configurable: true,
		value: {
			getItem: (key: string) => storage.get(key) ?? null,
			setItem: (key: string, value: string) => storage.set(key, value),
		},
	});
	t.after(() => Reflect.deleteProperty(globalThis, "sessionStorage"));
	assert.equal(durable.rememberDurableRun("chat-1", "run-1"), true);
	assert.equal(durable.rememberEventId("run-1", "12"), true);
	assert.equal(durable.storedDurableRun("chat-1"), "run-1");
	assert.equal(durable.storedDurableRun("chat-2"), "");
	assert.equal(durable.storedEventId("run-1"), "12");
	assert.equal(durable.storedEventId("run-2"), "0");
	storage.set("agent-cursor:run-1", "corrupt");
	assert.equal(durable.storedEventId("run-1"), "0");
	Object.defineProperty(globalThis, "sessionStorage", {
		configurable: true,
		get: () => {
			throw new Error("blocked");
		},
	});
	assert.equal(durable.storedDurableRun("chat-1"), "");
	assert.equal(durable.storedEventId("run-1"), "0");
	assert.equal(durable.rememberDurableRun("chat-1", "run-1"), false);
	assert.equal(durable.rememberEventId("run-1", "1"), false);
});
