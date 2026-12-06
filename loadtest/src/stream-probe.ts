/**
 * Measures chat streaming at increasing concurrency: time to first token (TTFT), gaps
 * between tokens, total stream time, failures, and whether each response was persisted.
 * Lambda's overhead is TTFT minus the mock LLM's configured TTFT.
 *
 * STREAM_LEVELS (default "1,10,50,100,200") — concurrent streams per step.
 */

import type { BenchUser } from "./bench-data.js";
import type { ServerMetrics } from "./server-metrics.js";
import { PrismaClient } from "@prisma/client";
import { apiUrl, benchHeaders, chatUrl, mockLlmUrl, percentile, readUsers, RESULTS_DIR, timestamp, writeJson, } from "./bench-data.js";
import { assertBenchEnvironment } from "./guard.js";

assertBenchEnvironment();

type Prepared = { user: BenchUser; projectId: string; messageId: string };
type StreamResult = {
	ok: boolean;
	status: number;
	ttfbMs: number;
	ttftMs: number | null;
	totalMs: number;
	tokens: number;
	gapsMs: number[];
	error?: string;
};

const levels = (process.env.STREAM_LEVELS ?? "1,10,50,100,200").split(",").map(Number);
const users = readUsers();
const prisma = new PrismaClient();

async function json<T>(response: Response): Promise<T> {
	if (!response.ok) throw new Error(`${response.status} ${await response.text()}`);
	return (await response.json()) as T;
}

async function prepare(user: BenchUser): Promise<Prepared> {
	const headers = benchHeaders(user);
	const project = await json<{ id: string }>(
		await fetch(`${apiUrl()}/api/projects`, {
			method: "POST",
			headers,
			body: JSON.stringify({ value: "Explain how Lambda compacts long chat history" }),
		}),
	);
	const messages = await json<Array<{ id: string; role: string }>>(
		await fetch(`${apiUrl()}/api/projects/${project.id}/messages`, { headers }),
	);
	return { user, projectId: project.id, messageId: messages.at(-1)!.id };
}

async function stream({ user, projectId, messageId }: Prepared): Promise<StreamResult> {
	const start = performance.now();
	const result: StreamResult = {
		ok: false,
		status: 0,
		ttfbMs: 0,
		ttftMs: null,
		totalMs: 0,
		tokens: 0,
		gapsMs: [],
	};
	try {
		const response = await fetch(`${chatUrl()}/api/chat`, {
			method: "POST",
			headers: benchHeaders(user),
			body: JSON.stringify({ projectId, messageId }),
		});
		result.status = response.status;
		result.ttfbMs = performance.now() - start;
		if (!response.ok || !response.body) throw new Error(`HTTP ${response.status}`);

		const decoder = new TextDecoder();
		let buffer = "";
		let lastToken = 0;
		const reader = response.body.getReader();
		for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
			buffer += decoder.decode(chunk.value, { stream: true });
			const frames = buffer.split("\n\n");
			buffer = frames.pop() ?? "";
			for (const frame of frames) {
				if (frame.startsWith("event: error")) result.error = frame;
				if (!frame.startsWith('data: {"token"')) continue;
				const now = performance.now();
				if (result.ttftMs === null) result.ttftMs = now - start;
				else result.gapsMs.push(now - lastToken);
				lastToken = now;
				result.tokens += 1;
			}
		}
		result.ok = !result.error && result.tokens > 0;
	} catch (error) {
		result.error = error instanceof Error ? error.message : String(error);
	}
	result.totalMs = performance.now() - start;
	return result;
}

async function inBatches<T, R>(items: T[], size: number, work: (item: T) => Promise<R>) {
	const results: R[] = [];
	for (let index = 0; index < items.length; index += size) {
		results.push(...(await Promise.all(items.slice(index, index + size).map(work))));
	}
	return results;
}

async function chatMetrics(action: "reset" | "read"): Promise<ServerMetrics | undefined> {
	const response = await fetch(
		`${chatUrl()}/__bench/metrics${action === "reset" ? "/reset" : ""}`,
		{ method: action === "reset" ? "POST" : "GET" },
	);
	return action === "read" ? ((await response.json()) as ServerMetrics) : undefined;
}

const mock = (await (await fetch(`${mockLlmUrl()}/__mock/stats`)).json()) as {
	config: { ttftMs: number; itlMs: number };
};
await prisma.$executeRawUnsafe('DELETE FROM "Usage"');

const summaries = [];
for (const concurrency of levels) {
	const selected = Array.from({ length: concurrency }, (_, index) => users[index % users.length]);
	const prepared = await inBatches(selected, 20, prepare);

	await chatMetrics("reset");
	const results = await Promise.all(prepared.map(stream));
	const server = await chatMetrics("read");

	await new Promise(resolve => setTimeout(resolve, 500));
	const persisted = await prisma.message.count({
		where: { projectId: { in: prepared.map(item => item.projectId) }, role: "ASSISTANT" },
	});

	const sorted = (values: number[]) => [...values].sort((a, b) => a - b);
	const ttft = sorted(results.flatMap(result => (result.ttftMs === null ? [] : [result.ttftMs])));
	const gaps = sorted(results.flatMap(result => result.gapsMs));
	const totals = sorted(results.map(result => result.totalMs));
	const failures = results.filter(result => !result.ok);

	const summary = {
		concurrency,
		mockTtftMs: mock.config.ttftMs,
		mockItlMs: mock.config.itlMs,
		ttftMs: { p50: percentile(ttft, 50), p95: percentile(ttft, 95), p99: percentile(ttft, 99) },
		ttftOverheadMsP50: Math.round((percentile(ttft, 50) - mock.config.ttftMs) * 100) / 100,
		interTokenMs: { p50: percentile(gaps, 50), p99: percentile(gaps, 99) },
		totalMs: { p50: percentile(totals, 50), p99: percentile(totals, 99) },
		failures: failures.length,
		failureSamples: failures.slice(0, 3).map(result => result.error ?? `HTTP ${result.status}`),
		persistedResponses: persisted,
		server,
	};
	summaries.push(summary);
	console.log(
		`${String(concurrency).padStart(4)} streams  TTFT p50 ${summary.ttftMs.p50}ms p99 ${summary.ttftMs.p99}ms ` +
			`(overhead p50 ${summary.ttftOverheadMsP50}ms)  ITL p50 ${summary.interTokenMs.p50}ms p99 ${summary.interTokenMs.p99}ms  ` +
			`failures ${summary.failures}  persisted ${persisted}/${concurrency}  ` +
			`cpu ${server?.cpuPercent}%  elu ${server?.eventLoopUtilization}`,
	);
}

await prisma.$disconnect();
const file = writeJson(new URL("raw/", RESULTS_DIR), `streams-${timestamp()}.json`, summaries);
console.log(`Saved ${file.pathname}`);
