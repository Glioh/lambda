import assert from "node:assert/strict";
import { beforeEach, it } from "node:test";
import { observeDurableAgentRun } from "@lambda/api-client/agent-observe";

const state = (status = "succeeded", id = "run-1") =>
	`event: agent.state.v1\ndata: ${JSON.stringify({ version: 1, run: { id, chatId: "chat-1", status } })}\n\n`;
const event = (seq: number, type = "model.recorded") =>
	`id: ${seq}\nevent: agent.event.v1\ndata: ${JSON.stringify({ version: 1, seq, type, name: "demo" })}\n\n`;
const done = "event: agent.done.v1\ndata: [DONE]\n\n";

beforeEach(t => {
	Object.defineProperty(globalThis, "window", {
		configurable: true,
		value: { location: { origin: "http://lambda.test" } },
	});
	t.after(() => Reflect.deleteProperty(globalThis, "window"));
});

it("uses the generated GET with credentials and cursor; ignores replay and confirms authoritative state", async t => {
	const requests: Request[] = [];
	t.mock.method(globalThis, "fetch", async (request: Request) => {
		requests.push(request);
		return new Response(event(2) + event(3, "approval.requested") + state() + done);
	});
	const seen: number[] = [];
	const states: string[] = [];
	const result = await observeDurableAgentRun(
		"run-1",
		{
			onEvent: item => seen.push(item.seq),
			onState: run => states.push(run.status),
		},
		undefined,
		"2",
	);
	assert.equal(requests[0].url, "http://lambda.test/api/agent-runs/run-1/observe");
	assert.equal(requests[0].method, "GET");
	assert.equal(requests[0].credentials, "same-origin");
	assert.equal(requests[0].headers.get("Last-Event-ID"), "2");
	assert.deepEqual(seen, [3]);
	assert.deepEqual(states, ["succeeded"]);
	assert.deepEqual(result, { stopped: false, unconfirmed: false, lastEventId: "3" });
});

it("reconnects a disconnected observer from the last accepted id without starting or cancelling", async t => {
	let calls = 0;
	t.mock.method(globalThis, "fetch", async (request: Request) => {
		assert.equal(request.method, "GET");
		assert.equal(request.headers.get("Last-Event-ID"), String(calls));
		calls++;
		return new Response(calls === 1 ? event(1) : state());
	});
	const attempts: number[] = [];
	assert.equal(
		(await observeDurableAgentRun("run-1", { onReconnect: attempt => attempts.push(attempt) }))
			.unconfirmed,
		false,
	);
	assert.equal(calls, 2);
	assert.deepEqual(attempts, [1]);
});

it("bounds reconnect attempts and never treats DONE or a terminal event alone as authoritative", async t => {
	let calls = 0;
	t.mock.method(globalThis, "fetch", async () => {
		calls++;
		return new Response(event(1, "run.terminal") + done);
	});
	const attempts: number[] = [];
	const result = await observeDurableAgentRun("run-1", {
		onReconnect: attempt => attempts.push(attempt),
	});
	assert.equal(result.unconfirmed, true);
	assert.equal(calls, 6);
	assert.deepEqual(attempts, [1, 2, 3, 4, 5]);
});

it("rejects malformed, foreign, unsupported and mismatched-cursor frames without saving a cursor", async t => {
	for (const frame of [
		"id: 1\nevent: agent.event.v1\ndata: nope\n\n",
		event(1, "unknown"),
		event(1).replace('"version":1', '"version":2'),
		event(1).replace("id: 1", "id: 2"),
		event(1).replace("id: 1", "id: -1"),
		state("succeeded", "foreign"),
		state("unexpected"),
	]) {
		const fetcher = t.mock.method(globalThis, "fetch", async () => new Response(frame));
		let saved = false;
		await assert.rejects(
			observeDurableAgentRun("run-1", {
				onEvent: () => {
					saved = true;
				},
			}),
			/reconcile/,
		);
		assert.equal(saved, false);
		fetcher.mock.restore();
	}
});

it("stops immediately on denied access, deletion or an expired cursor for reconciliation", async t => {
	for (const status of [401, 404, 410, 422]) {
		const fetcher = t.mock.method(globalThis, "fetch", async () => new Response("{}", { status }));
		await assert.rejects(observeDurableAgentRun("run-1", {}), /reconcile/);
		assert.equal(fetcher.mock.callCount(), 1);
		fetcher.mock.restore();
	}
});

it("aborts backoff promptly and preserves the last cursor without cancelling execution", async t => {
	const abort = new AbortController();
	const fetcher = t.mock.method(globalThis, "fetch", async (request: Request) => {
		assert.equal(request.method, "GET");
		return new Response(event(1));
	});
	const result = await observeDurableAgentRun(
		"run-1",
		{ onReconnect: () => abort.abort() },
		abort.signal,
	);
	assert.deepEqual(result, { stopped: true, unconfirmed: true, lastEventId: "1" });
	assert.equal(fetcher.mock.callCount(), 1);
});

it("rejects unsafe stored cursors before any network request", async t => {
	const fetcher = t.mock.method(globalThis, "fetch", async () => {
		throw new Error("Unexpected fetch");
	});
	for (const cursor of ["-1", "1.5", "NaN", "9007199254740992", "1\n2"]) {
		await assert.rejects(observeDurableAgentRun("run-1", {}, undefined, cursor), /cursor/);
	}
	assert.equal(fetcher.mock.callCount(), 0);
});

it("passes abort to the transport so leaving closes an in-flight observer without cancellation", async t => {
	const abort = new AbortController();
	const fetcher = t.mock.method(globalThis, "fetch", async (request: Request) => {
		assert.equal(request.method, "GET");
		return new Promise<Response>((_, reject) => {
			request.signal.addEventListener(
				"abort",
				() => reject(new DOMException("Aborted", "AbortError")),
				{ once: true },
			);
			abort.abort();
		});
	});
	assert.deepEqual(await observeDurableAgentRun("run-1", {}, abort.signal, "4"), {
		stopped: true,
		unconfirmed: true,
		lastEventId: "4",
	});
	assert.equal(fetcher.mock.callCount(), 1);
});

it("restarts from the first event when the server resets an unusable cursor", async t => {
	t.mock.method(
		globalThis,
		"fetch",
		async () =>
			new Response(
				'event: agent.cursor_reset.v1\ndata: {"version":1}\n\n' +
					event(1) +
					event(2) +
					state() +
					done,
			),
	);
	const seen: number[] = [];
	let resets = 0;
	const result = await observeDurableAgentRun(
		"run-1",
		{ onEvent: item => seen.push(item.seq), onReset: () => resets++ },
		undefined,
		"99",
	);
	assert.equal(resets, 1);
	assert.deepEqual(seen, [1, 2]);
	assert.equal(result.lastEventId, "2");
});
