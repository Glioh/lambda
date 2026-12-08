import assert from "node:assert/strict";
import { it, mock } from "node:test";
import { streamChatCompletion } from "@lambda/api-client/go/stream";

it("streams the canonical Chat through the authenticated Go proxy and closes at DONE", async t => {
	let cancelled = false;
	const fetcher = mock.method(
		globalThis,
		"fetch",
		async (url: RequestInfo | URL, options?: RequestInit) => {
			assert.equal(url, "/api/chats/chat-123/completions");
			assert.equal(options?.method, "POST");
			assert.equal(options?.credentials, "same-origin");
			assert.equal(options?.body, undefined);
			return new Response(
				new ReadableStream({
					start(controller) {
						controller.enqueue(
							new TextEncoder().encode('data: {"token":"answer"}\n\ndata: [DONE]\n\n'),
						);
					},
					cancel() {
						cancelled = true;
					},
				}),
			);
		},
	);
	t.after(() => fetcher.mock.restore());
	let answer = "";
	const result = await streamChatCompletion(
		{ chatId: "chat-123" },
		{ onToken: token => (answer += token) },
	);
	assert.equal(answer, "answer");
	assert.equal(result.unconfirmed, false);
	assert.equal(cancelled, true);
});
it("reports a consumed generation 409 without resubmitting any request", async t => {
	const fetcher = mock.method(globalThis, "fetch", async () => new Response(null, { status: 409 }));
	t.after(() => fetcher.mock.restore());
	let code: string | undefined;
	const result = await streamChatCompletion(
		{ chatId: "chat" },
		{ onError: (_, value) => (code = value) },
	);
	assert.equal(result.conflict, true);
	assert.equal(code, "generation_claimed");
	assert.equal(fetcher.mock.callCount(), 1);
});
it("keeps delivered tokens when persistence cannot be confirmed", async t => {
	const fetcher = mock.method(
		globalThis,
		"fetch",
		async () =>
			new Response(
				'data: {"token":"keep me"}\n\nevent: error\ndata: {"error":"save failed","code":"persistence_unconfirmed"}\n\ndata: [DONE]\n\n'.replaceAll(
					"\\n",
					"\n",
				),
			),
	);
	t.after(() => fetcher.mock.restore());
	let text = "",
		code: string | undefined;
	const result = await streamChatCompletion(
		{ chatId: "chat" },
		{ onToken: value => (text += value), onError: (_, value) => (code = value) },
	);
	assert.equal(text, "keep me");
	assert.equal(code, "persistence_unconfirmed");
	assert.equal(result.unconfirmed, true);
});
it("treats premature EOF as unconfirmed and user abort as stopped", async t => {
	const abort = new AbortController();
	const fetcher = mock.method(
		globalThis,
		"fetch",
		async () => new Response('data: {"token":"partial"}\n\n'),
	);
	t.after(() => fetcher.mock.restore());
	assert.equal((await streamChatCompletion({ chatId: "chat" }, {})).unconfirmed, true);
	fetcher.mock.mockImplementation(async () => {
		abort.abort();
		throw new Error("aborted");
	});
	assert.deepEqual(await streamChatCompletion({ chatId: "chat" }, {}, { signal: abort.signal }), {
		stopped: true,
	});
});
