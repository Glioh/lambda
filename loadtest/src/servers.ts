import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";
import type { ChildProcess } from "node:child_process";
import { apiUrl, chatUrl, mockLlmUrl } from "./bench-data.js";
import { assertBenchEnvironment } from "./guard.js";

/**
 * Starts the mock LLM, the benchmark API server, and the benchmark chat server, waits
 * until all three answer, and stops them together on Ctrl+C or when any one exits.
 */

assertBenchEnvironment();

const path = (relative: string) => fileURLToPath(new URL(relative, import.meta.url));

const services = [
	{
		name: "mock-llm",
		cwd: path("../"),
		args: ["--import", "tsx", "src/mock-llm.ts"],
		ready: `${mockLlmUrl()}/__mock/stats`,
	},
	{
		name: "api",
		cwd: path("../../apps/api-legacy"),
		args: ["--import", "tsx", "bench/server.ts"],
		ready: `${apiUrl()}/api/health`,
	},
	{
		name: "chat",
		cwd: path("../../apps/web"),
		args: ["--import", "./bench/register.mjs", "--import", "tsx", "bench/chat-server.ts"],
		ready: `${chatUrl()}/api/health`,
	},
];

const children: ChildProcess[] = [];
let stopping = false;

function stopAll(code: number) {
	if (stopping) return;
	stopping = true;
	for (const child of children) child.kill();
	setTimeout(() => process.exit(code), 500);
}

for (const service of services) {
	const child = spawn(process.execPath, service.args, {
		cwd: service.cwd,
		env: process.env,
		stdio: ["ignore", "pipe", "pipe"],
	});
	const prefix = (chunk: Buffer) =>
		chunk
			.toString()
			.split(/\r?\n/)
			.filter(Boolean)
			.map(line => `[${service.name}] ${line}`)
			.join("\n");
	child.stdout?.on("data", chunk => console.log(prefix(chunk)));
	child.stderr?.on("data", chunk => console.error(prefix(chunk)));
	child.once("exit", code => {
		if (!stopping) {
			console.error(`[${service.name}] exited with code ${code}; stopping all services.`);
			stopAll(code ?? 1);
		}
	});
	children.push(child);
}

process.once("SIGINT", () => stopAll(0));
process.once("SIGTERM", () => stopAll(0));

async function waitFor(url: string, timeoutMs = 60_000) {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		try {
			if ((await fetch(url)).ok) return;
		} catch {
			// Not listening yet.
		}
		await new Promise(resolve => setTimeout(resolve, 250));
	}
	throw new Error(`Timed out waiting for ${url}`);
}

try {
	await Promise.all(services.map(service => waitFor(service.ready)));
	console.log(
		`All benchmark services ready: mock LLM ${mockLlmUrl()}, API ${apiUrl()}, chat ${chatUrl()}.`,
	);
} catch (error) {
	console.error(error);
	stopAll(1);
}
