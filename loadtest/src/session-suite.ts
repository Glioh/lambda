import { spawn } from "node:child_process";
import { createWriteStream, mkdirSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { apiUrl, DATA_DIR, RESULTS_DIR, timestamp, writeJson } from "./bench-data.js";
import { serverMetrics } from "./server-metrics.js";

async function post(path: string) {
	const res = await fetch(`${apiUrl()}/__bench/${path}`, { method: "POST" });
	if (!res.ok) throw new Error(await res.text());
}
for (const profile of process.argv.slice(2).length ? process.argv.slice(2) : ["load", "stress"]) {
	await post("reset");
	mkdirSync(DATA_DIR, { recursive: true });
	writeFileSync(
		new URL("users.json", DATA_DIR),
		JSON.stringify(await (await fetch(`${apiUrl()}/__bench/fixture`)).json()),
	);
	const before = await (await fetch(`${apiUrl()}/__bench/stats`)).json();
	await serverMetrics("reset");
	const startedAt = new Date().toISOString();
	const log = createWriteStream(new URL(`session-${profile}.log`, DATA_DIR));
	const child = spawn(
		process.execPath,
		["--import", "tsx", fileURLToPath(new URL("./k6.ts", import.meta.url)), profile, "RATE=2"],
		{ stdio: ["ignore", "pipe", "pipe"] },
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
	console.log(`${profile} started ${startedAt}`);
	while (!exited) {
		await Promise.race([done, new Promise(resolve => setTimeout(resolve, 10000))]);
		samples.push({
			at: new Date().toISOString(),
			metrics: await serverMetrics("read"),
			app: await (await fetch(`${apiUrl()}/__bench/stats`)).json(),
		});
	}
	await done;
	log.end();
	const database = await (await fetch(`${apiUrl()}/__bench/db`)).json();
	const path = writeJson(new URL("raw/", RESULTS_DIR), `go-server-${profile}-${timestamp()}.json`, {
		profile,
		startedAt,
		endedAt: new Date().toISOString(),
		exitCode,
		before,
		samples,
		database,
	});
	console.log(`${profile} finished code=${exitCode} ${path.pathname}`);
}
