import assert from "node:assert/strict";
import { createServer } from "node:http";
import { describe, it } from "node:test";
import { createClient, parseEventStream, ResponseError } from "../src/generated/.kubb/client";

const errorBody = (status: number) => ({
	statusCode: status,
	error: status >= 500 ? "Internal Server Error" : "Error",
	message: `Handshake failed with ${status}.`,
});

async function startStreamServer() {
	const server = createServer((request, response) => {
		const path = request.url ?? "";
		if (path.startsWith("/stream/error/")) {
			const status = Number(path.split("/").at(-1));
			response.writeHead(status, { "content-type": "application/json" });
			response.end(JSON.stringify(errorBody(status)));
			return;
		}
		response.writeHead(200, { "content-type": "text/event-stream" });
		response.write(
			`event: token\ndata: ${JSON.stringify({ value: path === "/stream/disconnect" ? "partial" : "one" })}\n\n`,
		);
		if (path === "/stream/disconnect") {
			setImmediate(() => response.destroy());
			return;
		}
		response.end('event: token\ndata: {"value":"two"}\n\n');
	});
	await new Promise<void>(resolve => server.listen(0, "127.0.0.1", resolve));
	const address = server.address();
	assert.ok(address && typeof address !== "string");
	return {
		app: {
			close: () =>
				new Promise<void>((resolve, reject) =>
					server.close(err => (err ? reject(err) : resolve())),
				),
		},
		baseURL: `http://127.0.0.1:${address.port}`,
	};
}

async function readEvents(
	baseURL: string,
	path: string,
	seen: Array<{ data: { value: string }; event?: string }> = [],
) {
	const client = createClient({ baseURL });
	const result = await client({
		method: "GET",
		responseType: "stream",
		url: path,
	});
	const events = [];
	for await (const event of parseEventStream<{ value: string }>(
		result.data as ReadableStream<Uint8Array>,
	)) {
		events.push(event);
		seen.push(event);
	}
	return events;
}

describe("Kubb Fetch runtime SSE semantics against a live HTTP server", () => {
	it("preserves SSE event order on normal completion", async () => {
		const { app, baseURL } = await startStreamServer();
		try {
			const events = await readEvents(baseURL, "/stream/complete");
			assert.deepEqual(
				events.map(event => event.data),
				[{ value: "one" }, { value: "two" }],
			);
			assert.deepEqual(
				events.map(event => event.event),
				["token", "token"],
			);
		} finally {
			await app.close();
		}
	});

	it("surfaces mid-stream disconnect", async () => {
		const { app, baseURL } = await startStreamServer();
		try {
			const seen: Array<{ data: { value: string }; event?: string }> = [];
			await assert.rejects(readEvents(baseURL, "/stream/disconnect", seen));
			assert.deepEqual(
				seen.map(event => event.data),
				[{ value: "partial" }],
			);
		} finally {
			await app.close();
		}
	});

	for (const status of [400, 429, 500]) {
		it(`preserves JSON handshake error status ${status}`, async () => {
			const { app, baseURL } = await startStreamServer();
			try {
				const client = createClient({ baseURL });
				let caught: unknown;
				try {
					await client({
						method: "GET",
						responseType: "stream",
						url: `/stream/error/${status}`,
					});
				} catch (error) {
					caught = error;
				}
				assert.ok(caught instanceof ResponseError);
				assert.equal(caught.status, status);
				assert.equal(typeof (caught.data as ReadableStream).getReader, "function");
				assert.deepEqual(await caught.response.clone().json(), errorBody(status));
			} finally {
				await app.close();
			}
		});
	}
});
