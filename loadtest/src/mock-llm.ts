import { createServer } from "node:http";
import { setTimeout as sleep } from "node:timers/promises";
import type { IncomingMessage, ServerResponse } from "node:http";

/**
 * OpenAI-compatible mock for `POST /v1/chat/completions`, streaming and non-streaming.
 *
 * Latency is configurable so benchmarks measure Lambda's overhead rather than a real
 * provider's: MOCK_TTFT_MS / MOCK_TTFT_JITTER_MS (time to first token),
 * MOCK_ITL_MS / MOCK_ITL_JITTER_MS (gap between tokens), MOCK_TOKENS_MIN / MOCK_TOKENS_MAX
 * (response length, capped by the request's max_tokens), and MOCK_ERROR_RATE (0–1).
 */

const config = {
	port: Number(process.env.MOCK_LLM_PORT ?? 4200),
	ttftMs: Number(process.env.MOCK_TTFT_MS ?? 300),
	ttftJitterMs: Number(process.env.MOCK_TTFT_JITTER_MS ?? 100),
	itlMs: Number(process.env.MOCK_ITL_MS ?? 20),
	itlJitterMs: Number(process.env.MOCK_ITL_JITTER_MS ?? 8),
	tokensMin: Number(process.env.MOCK_TOKENS_MIN ?? 80),
	tokensMax: Number(process.env.MOCK_TOKENS_MAX ?? 320),
	errorRate: Number(process.env.MOCK_ERROR_RATE ?? 0),
};

const WORDS =
	"the a model response streams tokens while lambda persists chats context window summary request latency user message project workspace answer explains detail example code function value result".split(
		" ",
	);

const stats = { requests: 0, streaming: 0, activeStreams: 0, errors: 0, aborted: 0 };

const jitter = (base: number, spread: number) =>
	Math.max(0, base + (Math.random() * 2 - 1) * spread);

const tokenCount = (maxTokens?: number) => {
	const count =
		config.tokensMin + Math.floor(Math.random() * (config.tokensMax - config.tokensMin + 1));
	return maxTokens ? Math.min(count, maxTokens) : count;
};

const word = (index: number) => `${index === 0 ? "" : " "}${WORDS[index % WORDS.length]}`;

async function readJson(request: IncomingMessage): Promise<Record<string, unknown>> {
	const chunks: Buffer[] = [];
	for await (const chunk of request) chunks.push(chunk as Buffer);
	return JSON.parse(Buffer.concat(chunks).toString("utf8") || "{}") as Record<string, unknown>;
}

async function streamCompletion(
	request: IncomingMessage,
	response: ServerResponse,
	maxTokens?: number,
) {
	let closed = false;
	request.once("close", () => {
		if (!response.writableFinished) {
			closed = true;
			stats.aborted += 1;
		}
	});

	stats.activeStreams += 1;
	try {
		response.writeHead(200, {
			"content-type": "text/event-stream",
			"cache-control": "no-cache",
			connection: "keep-alive",
		});
		await sleep(jitter(config.ttftMs, config.ttftJitterMs));

		const total = tokenCount(maxTokens);
		for (let index = 0; index < total && !closed; index += 1) {
			if (index > 0) await sleep(jitter(config.itlMs, config.itlJitterMs));
			const chunk = {
				object: "chat.completion.chunk",
				choices: [{ delta: { content: word(index) } }],
			};
			response.write(`data: ${JSON.stringify(chunk)}\n\n`);
		}
		if (!closed) response.end("data: [DONE]\n\n");
	} finally {
		stats.activeStreams -= 1;
	}
}

async function completion(response: ServerResponse, maxTokens?: number) {
	await sleep(jitter(config.ttftMs, config.ttftJitterMs));
	const content = Array.from({ length: Math.min(tokenCount(maxTokens), 6) }, (_, index) =>
		word(index),
	).join("");
	response.writeHead(200, { "content-type": "application/json" });
	response.end(JSON.stringify({ choices: [{ message: { role: "assistant", content } }] }));
}

async function handle(request: IncomingMessage, response: ServerResponse) {
	const path = request.url?.split("?")[0];

	if (request.method === "GET" && path === "/__mock/stats") {
		response.writeHead(200, { "content-type": "application/json" });
		response.end(JSON.stringify({ ...stats, config }));
		return;
	}
	if (request.method !== "POST" || path !== "/v1/chat/completions") {
		response.writeHead(404).end();
		return;
	}

	stats.requests += 1;
	const body = await readJson(request);
	const maxTokens = typeof body.max_tokens === "number" ? body.max_tokens : undefined;

	if (Math.random() < config.errorRate) {
		stats.errors += 1;
		await sleep(jitter(config.ttftMs, config.ttftJitterMs));
		response.writeHead(500, { "content-type": "application/json" });
		response.end(JSON.stringify({ error: { message: "Injected mock failure" } }));
		return;
	}

	if (body.stream === true) {
		stats.streaming += 1;
		await streamCompletion(request, response, maxTokens);
	} else {
		await completion(response, maxTokens);
	}
}

const server = createServer((request, response) => {
	handle(request, response).catch(error => {
		console.error("Mock LLM request failed.", error);
		if (!response.headersSent) response.writeHead(500).end();
		else response.destroy();
	});
});

server.keepAliveTimeout = 60_000;
server.listen(config.port, () => {
	console.log(`Mock LLM listening on :${config.port} ${JSON.stringify(config)}`);
});

for (const signal of ["SIGINT", "SIGTERM"] as const) {
	process.once(signal, () => server.close(() => process.exit(0)));
}
