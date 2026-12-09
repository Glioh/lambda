import assert from "node:assert/strict";
import { it, mock } from "node:test";
import { streamAgentRun } from "@lambda/api-client/agent-stream";

it("executes through the generated API client and parses versioned run state", async t => {
	Object.defineProperty(globalThis, "window", {
		configurable: true,
		value: { location: { origin: "http://lambda.test" } },
	});
	t.after(() => Reflect.deleteProperty(globalThis, "window"));
	const fetcher = mock.method(
		globalThis,
		"fetch",
		async (input: RequestInfo | URL, init?: RequestInit) => {
			const request = input instanceof Request ? input : new Request(input, init);
			assert.equal(request.url, "http://lambda.test/api/agent-runs/run-1/events");
			assert.equal(request.method, "POST");
			assert.equal(request.credentials, "same-origin");
			assert.equal(request.headers.get("Idempotency-Key"), "request-1");
			return new Response(
				'event: agent.state.v1\ndata: {"version":1,"run":{"id":"run-1","chatId":"chat-1","status":"succeeded"}}\n\nevent: agent.done.v1\ndata: [DONE]\n\n',
				{ headers: { "content-type": "text/event-stream" } },
			);
		},
	);
	t.after(() => fetcher.mock.restore());
	let status = "";
	const result = await streamAgentRun(
		"run-1",
		"request-1",
		{ chatId: "chat-1", task: "test", scenario: "zero" },
		{
			onState: run => (status = run.status),
		},
	);
	assert.equal(status, "succeeded");
	assert.deepEqual(result, { stopped: false, unconfirmed: false });
});

it("does not treat a closed observer stream as proof the run finished", async t => {
	Object.defineProperty(globalThis, "window", {
		configurable: true,
		value: { location: { origin: "http://lambda.test" } },
	});
	t.after(() => Reflect.deleteProperty(globalThis, "window"));
	const fetcher = mock.method(
		globalThis,
		"fetch",
		async () =>
			new Response(
				'event: agent.state.v1\ndata: {"version":1,"run":{"id":"run-1","chatId":"chat-1","status":"running"}}\n\nevent: agent.done.v1\ndata: [DONE]\n\n',
				{ headers: { "content-type": "text/event-stream" } },
			),
	);
	t.after(() => fetcher.mock.restore());
	assert.deepEqual(
		await streamAgentRun("run-1", "request-1", { task: "test", scenario: "zero" }, {}),
		{
			stopped: false,
			unconfirmed: true,
		},
	);
});

it("requires a v1 terminal state for DONE and rejects malformed or foreign events as unconfirmed", async t => {
	Object.defineProperty(globalThis, "window", {
		configurable: true,
		value: { location: { origin: "http://lambda.test" } },
	});
	t.after(() => Reflect.deleteProperty(globalThis, "window"));
	const frames = [
		"event: agent.done.v1\ndata: [DONE]\n\n",
		"event: agent.state.v1\ndata: not-json\n\n",
		'event: agent.state.v1\ndata: {"version":2,"run":{"id":"run-1","chatId":"chat-1","status":"succeeded"}}\n\n',
		'event: agent.state.v1\ndata: {"version":1,"run":{"id":"other","chatId":"chat-1","status":"succeeded"}}\n\n',
		'event: agent.state.v1\ndata: {"version":1,"run":{"id":"run-1","chatId":"chat-1","status":"unknown"}}\n\n',
		'event: agent.state.v1\ndata: {"version":1,"run":{"id":"run-1","chatId":"chat-1","status":"succeeded"},"extra":true}\n\n',
		'event: agent.unknown.v1\ndata: {"version":1}\n\n',
	];
	for (const frame of frames) {
		const fetcher = mock.method(globalThis, "fetch", async () => new Response(frame));
		t.after(() => fetcher.mock.restore());
		const result = await streamAgentRun(
			"run-1",
			"request-1",
			{ task: "test", scenario: "zero" },
			{},
		);
		assert.equal(result.unconfirmed, true, frame);
		fetcher.mock.restore();
	}
});

it("preserves a known terminal result when the transport closes after state", async t => {
	Object.defineProperty(globalThis, "window", {
		configurable: true,
		value: { location: { origin: "http://lambda.test" } },
	});
	t.after(() => Reflect.deleteProperty(globalThis, "window"));
	const fetcher = mock.method(
		globalThis,
		"fetch",
		async () =>
			new Response(
				'event: agent.state.v1\ndata: {"version":1,"run":{"id":"run-1","chatId":"chat-1","status":"succeeded"}}\n\n',
			),
	);
	t.after(() => fetcher.mock.restore());
	assert.deepEqual(
		await streamAgentRun("run-1", "request-1", { task: "test", scenario: "zero" }, {}),
		{ stopped: false, unconfirmed: false },
	);
});

it("keeps persistence_unconfirmed uncertain even when DONE follows", async t => {
	Object.defineProperty(globalThis, "window", {
		configurable: true,
		value: { location: { origin: "http://lambda.test" } },
	});
	t.after(() => Reflect.deleteProperty(globalThis, "window"));
	const fetcher = mock.method(
		globalThis,
		"fetch",
		async () =>
			new Response(
				'event: agent.error.v1\ndata: {"version":1,"code":"persistence_unconfirmed"}\n\nevent: agent.done.v1\ndata: [DONE]\n\n',
			),
	);
	t.after(() => fetcher.mock.restore());
	assert.deepEqual(
		await streamAgentRun("run-1", "request-1", { task: "test", scenario: "zero" }, {}),
		{ stopped: false, unconfirmed: true },
	);
});

it("returns a stopped but unconfirmed result when abort happens before terminal state", async t => {
	Object.defineProperty(globalThis, "window", {
		configurable: true,
		value: { location: { origin: "http://lambda.test" } },
	});
	t.after(() => Reflect.deleteProperty(globalThis, "window"));
	const abort = new AbortController();
	abort.abort();
	const fetcher = mock.method(globalThis, "fetch", async () => {
		throw new DOMException("Aborted", "AbortError");
	});
	t.after(() => fetcher.mock.restore());
	assert.deepEqual(
		await streamAgentRun(
			"run-1",
			"request-1",
			{ task: "test", scenario: "zero" },
			{},
			abort.signal,
		),
		{ stopped: true, unconfirmed: true },
	);
});
