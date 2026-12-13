import { execFileSync } from "node:child_process";
import { apiUrl } from "./bench-data.js";

let baseline: { cpu: number; at: number } | undefined;
export function processSample(pid: number): { cpu: number; rssMb: number } {
	if (process.platform !== "win32")
		throw new Error("CPU sampler currently requires Windows, matching the baseline host");
	return JSON.parse(
		execFileSync(
			"powershell",
			[
				"-NoProfile",
				"-Command",
				`$p=Get-Process -Id ${pid}; @{cpu=$p.CPU;rssMb=$p.WorkingSet64/1MB}|ConvertTo-Json -Compress`,
			],
			{ encoding: "utf8" },
		),
	);
}
export async function serverMetrics(action: "reset" | "read") {
	const app = (await (await fetch(`${apiUrl()}/__bench/stats`)).json()) as {
		pid: number;
		heapMb: number;
		goroutines: number;
		gc: number;
	};
	const sample = processSample(app.pid);
	const at = performance.now();
	if (action === "reset") {
		baseline = { cpu: sample.cpu, at };
		return;
	}
	if (!baseline) throw new Error("metrics not reset");
	return {
		windowMs: at - baseline.at,
		cpuPercent: ((sample.cpu - baseline.cpu) / ((at - baseline.at) / 1000)) * 100,
		memoryMb: { rss: sample.rssMb, heapUsed: app.heapMb },
		goroutines: app.goroutines,
		gc: app.gc,
	};
}
