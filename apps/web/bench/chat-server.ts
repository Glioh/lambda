/**
 * Benchmark-only host for the Next.js chat route (`POST /api/chat`); production serves
 * it through Next.js.
 *
 * Runs the real route handler and completion pipeline in a plain Node HTTP server so
 * load tests can stream Chats without the auth provider: simulated Users authenticate
 * with the `x-bench-user` header. Deferred work (Next's `after`) runs when the response
 * closes, matching Next's semantics. Start with `--import ./bench/register.mjs`.
 */

import { AsyncLocalStorage } from "node:async_hooks";
import { createServer } from "node:http";
import { Readable } from "node:stream";
import type { ChatRouteDependencies } from "@/app/api/chat/route";
import type { IncomingMessage, ServerResponse } from "node:http";
import { createChatPostHandler } from "@/app/api/chat/route";
import { OpenAICompletionModel } from "@/modules/chats/server/completion/adapters/openai-completion-model";
import { PrismaChatStore } from "@/modules/chats/server/completion/adapters/prisma-chat-store";
import { createCompleteChat } from "@/modules/chats/server/completion/complete-chat";
import { DEFAULT_CONTEXT_CONFIG } from "@/modules/context";
import { PrismaClient } from "@prisma/client";
import { assertBenchEnvironment } from "../../../loadtest/src/guard";
import { createServerMetrics } from "../../../loadtest/src/server-metrics";

assertBenchEnvironment();

type DeferredTask = () => Promise<void>;

const envMs = (name: string, fallback: number): number => {
	const parsed = Number.parseInt(process.env[name] ?? "", 10);
	return Number.isFinite(parsed) && parsed > 0 ? parsed : fallback;
};

const deferredTasks = new AsyncLocalStorage<DeferredTask[]>();
const metrics = createServerMetrics();
const completeChat = createCompleteChat({
	store: new PrismaChatStore(new PrismaClient()),
	model: new OpenAICompletionModel(),
	contextConfig: DEFAULT_CONTEXT_CONFIG,
	timeoutMs: envMs("CHAT_TIMEOUT_MS", 45_000),
	visionTimeoutMs: envMs("CHAT_VISION_TIMEOUT_MS", 90_000),
	scheduleDeferred: task => {
		const tasks = deferredTasks.getStore();
		if (tasks) tasks.push(task);
		else void task();
	},
});

async function readBody(request: IncomingMessage): Promise<Buffer> {
	const chunks: Buffer[] = [];
	for await (const chunk of request) chunks.push(chunk as Buffer);
	return Buffer.concat(chunks);
}

function sendJson(response: ServerResponse, status: number, body: unknown) {
	response.writeHead(status, { "content-type": "application/json" });
	response.end(JSON.stringify(body));
}

async function handleChat(request: IncomingMessage, response: ServerResponse) {
	const userId = request.headers["x-bench-user"];
	const tasks: DeferredTask[] = [];
	const abort = new AbortController();
	response.once("close", () => {
		if (!response.writableFinished) abort.abort();
		for (const task of tasks) void task().catch(() => undefined);
	});

	const POST = createChatPostHandler({
		auth: (async () => ({
			userId: typeof userId === "string" && userId ? userId : null,
		})) as unknown as ChatRouteDependencies["auth"],
		completeChat,
	});

	const result = await deferredTasks.run(tasks, async () =>
		POST(
			new Request(`http://localhost${request.url}`, {
				method: "POST",
				headers: { "content-type": request.headers["content-type"] ?? "application/json" },
				body: new Uint8Array(await readBody(request)),
				signal: abort.signal,
			}),
		),
	);

	response.writeHead(result.status, Object.fromEntries(result.headers));
	if (!result.body) {
		response.end();
		return;
	}
	Readable.fromWeb(result.body as import("node:stream/web").ReadableStream)
		.on("error", () => response.destroy())
		.pipe(response);
}

const server = createServer((request, response) => {
	const path = request.url?.split("?")[0];
	if (request.method === "POST" && path === "/api/chat") {
		handleChat(request, response).catch(error => {
			console.error("Bench chat request failed.", error);
			if (!response.headersSent) sendJson(response, 500, { error: "Internal error" });
			else response.destroy();
		});
	} else if (request.method === "GET" && path === "/__bench/metrics") {
		sendJson(response, 200, metrics.read());
	} else if (request.method === "POST" && path === "/__bench/metrics/reset") {
		metrics.reset();
		sendJson(response, 200, { ok: true });
	} else if (request.method === "GET" && path === "/api/health") {
		sendJson(response, 200, { status: "ok" });
	} else {
		sendJson(response, 404, { error: "Not found" });
	}
});

const port = Number(process.env.BENCH_CHAT_PORT ?? 4100);
server.listen(port, process.env.BENCH_HOST ?? "0.0.0.0", () => {
	console.log(`Bench chat server listening on :${port}`);
});

for (const signal of ["SIGINT", "SIGTERM"] as const) {
	process.once(signal, () => server.close(() => process.exit(0)));
}
