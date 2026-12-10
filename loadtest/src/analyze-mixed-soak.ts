import assert from "node:assert/strict";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

type Operation = {
	phase: string;
	class: string;
	user_id: string;
	latency_ms: number;
	first_token_ms?: number;
	first_tool_reservation_ms?: number;
	error?: string;
	status?: string;
	activities?: { type: string; queue_ms: number; execution_ms: number; attempt: number }[];
};
type Resource = {
	at: string;
	pid: number;
	goroutines: number;
	live_heap_bytes: number;
	pool_connections: number;
};
type Sample = {
	phase: string;
	sample: {
		resource: Resource;
		db_connections: number;
		db_bytes: number;
		approximate_backlog: { activity: number; workflow: number };
	};
};
type HostSample = {
	at: string;
	processes: {
		pid: number;
		cpu_seconds: number;
		working_set_bytes: number;
		private_bytes: number;
	}[];
	containers: string[];
};

export function memoryBytes(value: string) {
	const match = /^(\d+(?:\.\d+)?)\s*(B|KiB|MiB|GiB)$/.exec(value.trim());
	assert(match, `unsupported memory size: ${value}`);
	return Number(match[1]) * { B: 1, KiB: 1024, MiB: 1024 ** 2, GiB: 1024 ** 3 }[match[2] as "B"];
}

function hostSummary(dir: string, phases: { phase: string; started: number; ended: number }[]) {
	const rows = readLines<HostSample>(dir, "host-resources.jsonl");
	const stable = readLines<Resource>(dir, "worker-stable.jsonl")[0].pid;
	const parent = readLines<Sample>(dir, "resources.jsonl")[0].sample.resource.pid;
	return phases.map(phase => {
		const selected = rows.filter(
			row => Date.parse(row.at) >= phase.started && Date.parse(row.at) < phase.ended,
		);
		const processRoles = ["parent", "continuous_worker", "restarting_worker"].map(role => {
			const matches = (pid: number) =>
				role === "parent"
					? pid === parent
					: role === "continuous_worker"
						? pid === stable
						: pid !== parent && pid !== stable;
			const cpu: number[] = [];
			for (let i = 1; i < selected.length; i++) {
				const elapsed = (Date.parse(selected[i].at) - Date.parse(selected[i - 1].at)) / 1000;
				for (const process of selected[i].processes.filter(p => matches(p.pid))) {
					const previous = selected[i - 1].processes.find(p => p.pid === process.pid);
					if (previous) cpu.push((100 * (process.cpu_seconds - previous.cpu_seconds)) / elapsed);
				}
			}
			const processes = selected.flatMap(row => row.processes.filter(p => matches(p.pid)));
			return {
				role,
				cpu_percent_one_core: distribution(cpu),
				working_set_bytes: distribution(processes.map(p => p.working_set_bytes)),
				private_bytes: distribution(processes.map(p => p.private_bytes)),
			};
		});
		const containers = selected.flatMap(row =>
			row.containers.map(
				raw => JSON.parse(raw) as { Name: string; CPUPerc: string; MemUsage: string },
			),
		);
		return {
			phase: phase.phase,
			processes: processRoles,
			shared_containers: [...new Set(containers.map(c => c.Name))].map(name => {
				const own = containers.filter(c => c.Name === name);
				return {
					name,
					cpu_percent_one_core: distribution(own.map(c => Number.parseFloat(c.CPUPerc))),
					memory_bytes: distribution(own.map(c => memoryBytes(c.MemUsage.split(" / ")[0]))),
				};
			}),
		};
	});
}

export function distribution(values: number[]) {
	const ordered = [...values].sort((a, b) => a - b);
	const rank = (p: number) => ordered[Math.ceil(p * ordered.length) - 1] ?? null;
	return {
		n: values.length,
		p50: rank(0.5),
		p95: rank(0.95),
		p99: rank(0.99),
		min: ordered[0] ?? null,
		max: ordered.at(-1) ?? null,
	};
}

// Compare thirds after warm-up, and flag a sustained monotonic rise across six windows.
// Noise budgets are engineering gates for this local fixture, not production SLOs.
export function stability(values: number[], budget: number) {
	assert(values.length >= 18, "need at least 18 resource samples");
	const width = Math.floor(values.length / 3);
	const first = distribution(values.slice(0, width)).p50!;
	const last = distribution(values.slice(-width)).p50!;
	const windows = Array.from(
		{ length: 6 },
		(_, i) =>
			distribution(
				values.slice(
					Math.floor((i * values.length) / 6),
					Math.floor(((i + 1) * values.length) / 6),
				),
			).p50!,
	);
	const monotonic = windows.slice(1).every((x, i) => x > windows[i]);
	return {
		...distribution(values),
		first_third_median: first,
		last_third_median: last,
		delta: last - first,
		budget,
		window_medians: windows,
		strictly_increasing_windows: monotonic,
		pass: last - first <= budget && !(monotonic && last - first > budget / 4),
	};
}

function readJSON<T>(dir: string, name: string): T {
	return JSON.parse(readFileSync(join(dir, name), "utf8").replace(/^\uFEFF/, ""));
}
function readLines<T>(dir: string, name: string): T[] {
	return readFileSync(join(dir, name), "utf8")
		.trim()
		.split(/\r?\n/)
		.filter(Boolean)
		.map(line => JSON.parse(line.replace(/^\uFEFF/, "")));
}

export function analyze(dir: string) {
	const operations = readLines<Operation>(dir, "operations.jsonl");
	const config = readJSON<{ results: { duration_seconds: number } }>(
		dir,
		"mixed-config.json",
	).results;
	const phases = ["before", "mixed", "after"].map(phase => {
		const elapsed =
			readJSON<{ results: { elapsed_ms: number } }>(dir, `phase-${phase}.json`).results.elapsed_ms /
			1000;
		return {
			phase,
			elapsed_seconds: elapsed,
			classes: ["chat", "request", "durable"].flatMap(kind => {
				const rows = operations.filter(r => r.phase === phase && r.class === kind);
				if (!rows.length) return [];
				const errors = rows.filter(r => r.error || (r.status && r.status !== "succeeded"));
				return [
					{
						class: kind,
						operations: rows.length,
						users: new Set(rows.map(r => r.user_id)).size,
						errors: errors.length,
						error_examples: errors.slice(0, 10),
						throughput_per_second: rows.length / elapsed,
						latency_ms: distribution(rows.map(r => r.latency_ms)),
						first_token_ms: distribution(
							rows.flatMap(r => (r.first_token_ms ? [r.first_token_ms] : [])),
						),
						first_tool_reservation_ms: distribution(
							rows.flatMap(r => (r.first_tool_reservation_ms ? [r.first_tool_reservation_ms] : [])),
						),
					},
				];
			}),
		};
	});
	const chat = phases.map(p => p.classes.find(c => c.class === "chat")!);
	const comparison = ["p50", "p95", "p99"].map(p => {
		const key = p as "p50" | "p95" | "p99";
		const control = (chat[0].latency_ms[key]! + chat[2].latency_ms[key]!) / 2;
		return {
			percentile: p,
			before_ms: chat[0].latency_ms[key],
			mixed_ms: chat[1].latency_ms[key],
			after_ms: chat[2].latency_ms[key],
			control_mean_ms: control,
			mixed_increase_percent: 100 * (chat[1].latency_ms[key]! / control - 1),
		};
	});
	const activities = operations.flatMap(r => r.activities ?? []);
	const queues = [...new Set(activities.map(a => a.type))].map(type => ({
		type,
		queue_ms: distribution(activities.filter(a => a.type === type).map(a => a.queue_ms)),
		execution_ms: distribution(activities.filter(a => a.type === type).map(a => a.execution_ms)),
		retries: activities.filter(a => a.type === type && a.attempt > 1).length,
	}));
	const samples = readLines<Sample>(dir, "resources.jsonl").filter(s => s.phase === "mixed");
	const start = Date.parse(samples[0].sample.resource.at);
	const warmed = samples.filter(s => Date.parse(s.sample.resource.at) - start >= 120_000);
	const parent = warmed.map(s => s.sample.resource);
	const stableWorker = readLines<Resource>(dir, "worker-stable.jsonl").filter(
		s =>
			Date.parse(s.at) - start >= 120_000 &&
			Date.parse(s.at) - start < config.duration_seconds * 1000,
	);
	const resourceChecks = (rows: Resource[], heapBudget: number) => ({
		goroutines: stability(
			rows.map(r => r.goroutines),
			40,
		),
		live_heap_bytes: stability(
			rows.map(r => r.live_heap_bytes),
			heapBudget,
		),
		pool_connections: stability(
			rows.map(r => r.pool_connections),
			8,
		),
	});
	const resources = {
		parent: resourceChecks(parent, 16 * 1024 * 1024),
		continuous_worker: resourceChecks(stableWorker, 32 * 1024 * 1024),
		db_connections: stability(
			warmed.map(s => s.sample.db_connections),
			8,
		),
		activity_backlog: stability(
			warmed.map(s => s.sample.approximate_backlog.activity),
			10,
		),
		workflow_backlog: stability(
			warmed.map(s => s.sample.approximate_backlog.workflow),
			10,
		),
		db_bytes_start: samples[0].sample.db_bytes,
		db_bytes_end: samples.at(-1)!.sample.db_bytes,
	};
	const restartFiles = readdirSync(dir).filter(n => /^worker-restart-\d+\.jsonl$/.test(n));
	const workerLifetimes = restartFiles.map(name => {
		const rows = readLines<Resource>(dir, name);
		return {
			name,
			samples: rows.length,
			pid: rows[0]?.pid,
			heap_bytes: distribution(rows.map(r => r.live_heap_bytes)),
			goroutines: distribution(rows.map(r => r.goroutines)),
			pool_connections: distribution(rows.map(r => r.pool_connections)),
		};
	});
	const verification = readJSON<{
		results: {
			checks: Record<string, number>;
			statuses: Record<string, number>;
			approvals: Record<string, number>;
			write_effects: number;
		};
	}>(dir, "verification.json").results;
	const ledger = readJSON<{ results: Record<string, number> }>(dir, "write-ledger.json").results;
	const host = hostSummary(
		dir,
		phases.map(phase => {
			const timing = readJSON<{ results: { started: string; elapsed_ms: number } }>(
				dir,
				`phase-${phase.phase}.json`,
			).results;
			return {
				phase: phase.phase,
				started: Date.parse(timing.started),
				ended: Date.parse(timing.started) + timing.elapsed_ms,
			};
		}),
	);
	const gates = {
		thirty_minute_mixed: config.duration_seconds >= 1800,
		fifty_users:
			new Set(operations.filter(r => r.phase === "mixed").map(r => r.user_id)).size >= 50,
		periodic_restarts: restartFiles.length >= 3,
		zero_errors: phases.every(p => p.classes.every(c => c.errors === 0)),
		terminal_publication_tools: Object.values(verification.checks).every(n => n === 0),
		approval_coverage: ["consumed", "denied", "expired"].every(s => verification.approvals[s] > 0),
		resource_stability:
			Object.values(resources.parent).every(s => s.pass) &&
			Object.values(resources.continuous_worker).every(s => s.pass) &&
			[resources.db_connections, resources.activity_backlog, resources.workflow_backlog].every(
				s => s.pass,
			),
		chat_tail_within_twenty_percent: comparison.slice(1).every(r => r.mixed_increase_percent <= 20),
	};
	return {
		phases,
		comparison,
		queues,
		resources,
		workerLifetimes,
		host,
		verification,
		backend_calls: Object.values(ledger).reduce((a, b) => a + b, 0),
		unique_backend_effects: Object.keys(ledger).length,
		repeated_backend_calls: Object.values(ledger).reduce((n, calls) => n + calls - 1, 0),
		gates,
	};
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
	const dir = resolve(process.argv[2]);
	const result = analyze(dir);
	writeFileSync(join(dir, "analysis.json"), JSON.stringify(result, null, 2) + "\n");
	console.log(
		JSON.stringify(
			{ phases: result.phases, comparison: result.comparison, gates: result.gates },
			null,
			2,
		),
	);
	assert(
		Object.values(result.gates).every(Boolean),
		"mixed-soak evidence gates failed; inspect analysis.json",
	);
}
