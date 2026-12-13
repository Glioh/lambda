import { spawn } from "node:child_process";
import { createWriteStream, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { apiUrl, DATA_DIR, RESULTS_DIR, timestamp, writeJson } from "./bench-data.js";
import { processSample, serverMetrics } from "./server-metrics.js";

const binary = process.env.K6_BINARY;
if (!binary || !existsSync(binary))
	throw new Error("K6_BINARY must point to the native k6 executable");
const levels = (process.env.CAPACITY_LEVELS ?? "100,250,500,1000,2000,4000").split(",").map(Number);
if (levels.some(v => !Number.isInteger(v) || v < 1 || v > 4000))
	throw new Error("capacity levels must be between 1 and 4000");
const profile = process.env.CAPACITY_PROFILE ?? "capacity-ramp";
for (const vus of levels) {
	const reset = await fetch(`${apiUrl()}/__bench/reset`, { method: "POST" });
	if (!reset.ok) throw new Error(await reset.text());
	mkdirSync(DATA_DIR, { recursive: true });
	writeFileSync(
		new URL("users.json", DATA_DIR),
		JSON.stringify(await (await fetch(`${apiUrl()}/__bench/fixture`)).json()),
	);
	const startedAt = new Date().toISOString();
	const stamp = timestamp();
	const summary = new URL(`raw/${profile}-${vus}-${stamp}.json`, RESULTS_DIR);
	const log = createWriteStream(new URL(`capacity-${vus}.log`, DATA_DIR));
	await serverMetrics("reset");
	const child = spawn(
		binary,
		[
			"run",
			"--summary-export",
			fileURLToPath(summary),
			"-e",
			`PROFILE=${profile}`,
			"-e",
			`VUS=${vus}`,
			"-e",
			`CAPACITY_DURATION=${process.env.CAPACITY_DURATION ?? "1m"}`,
			"-e",
			`API_URL=${apiUrl()}`,
			"-e",
			`CHAT_URL=${apiUrl()}`,
			"k6/journey.ts",
		],
		{ cwd: fileURLToPath(new URL("../", import.meta.url)), stdio: ["ignore", "pipe", "pipe"] },
	);
	child.stdout.pipe(log);
	child.stderr.pipe(log);
	let exited = false;
	let exitCode: number | null = null;
	const done = new Promise<void>((resolve, reject) => {
		child.once("error", reject);
		child.once("close", code => {
			exitCode = code;
			exited = true;
			resolve();
		});
	});
	const samples = [];
	console.log(`capacity ${vus} started ${startedAt}`);
	while (!exited) {
		await Promise.race([done, new Promise(resolve => setTimeout(resolve, 10000))]);
		let generator;
		try {
			if (!exited && child.pid) generator = processSample(child.pid);
		} catch {}
		samples.push({
			at: new Date().toISOString(),
			api: await serverMetrics("read"),
			generator,
			app: await (await fetch(`${apiUrl()}/__bench/stats`)).json(),
		});
	}
	await done;
	log.end();
	const raw = existsSync(summary) ? JSON.parse(readFileSync(summary, "utf8")) : null;
	const database = await (await fetch(`${apiUrl()}/__bench/db`)).json();
	writeJson(new URL("raw/", RESULTS_DIR), `${profile}-host-${vus}-${stamp}.json`, {
		vus,
		startedAt,
		endedAt: new Date().toISOString(),
		exitCode,
		summary: fileURLToPath(summary),
		samples,
		database,
	});
	const latency = raw?.metrics?.["http_req_duration{kind:api}"];
	console.log(
		`capacity ${vus} finished code=${exitCode} p95=${latency?.["p(95)"]} p99=${latency?.["p(99)"]}`,
	);
	if (exitCode !== 0) {
		console.log(
			"Stopped at the first failing stage; preserve its errors and generator measurements.",
		);
		break;
	}
}
