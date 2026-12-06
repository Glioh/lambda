import { monitorEventLoopDelay, performance } from "node:perf_hooks";

export type ServerMetrics = {
	windowMs: number;
	cpuPercent: number;
	/** Share of wall time the event loop was busy (0–1); comparable across platforms. */
	eventLoopUtilization: number;
	/** Timer-based; on Windows the ~15.6 ms clock tick is the floor even when idle. */
	eventLoopDelayMs: { mean: number; p50: number; p99: number; max: number };
	memoryMb: { rss: number; heapUsed: number };
};

/**
 * Samples process CPU, event-loop delay, and memory between resets, so a benchmark run
 * can attribute server-side cost to one route or scenario.
 */
export function createServerMetrics() {
	const histogram = monitorEventLoopDelay({ resolution: 10 });
	histogram.enable();
	let startedAt = performance.now();
	let cpuAtStart = process.cpuUsage();
	let eluAtStart = performance.eventLoopUtilization();

	const toMs = (nanoseconds: number) => round(nanoseconds / 1e6);

	return {
		reset() {
			histogram.reset();
			startedAt = performance.now();
			cpuAtStart = process.cpuUsage();
			eluAtStart = performance.eventLoopUtilization();
		},

		read(): ServerMetrics {
			const windowMs = performance.now() - startedAt;
			const cpu = process.cpuUsage(cpuAtStart);
			const memory = process.memoryUsage();
			return {
				windowMs: round(windowMs),
				cpuPercent: round(((cpu.user + cpu.system) / 1000 / windowMs) * 100),
				eventLoopUtilization: round(performance.eventLoopUtilization(eluAtStart).utilization),
				eventLoopDelayMs: {
					mean: toMs(histogram.mean),
					p50: toMs(histogram.percentile(50)),
					p99: toMs(histogram.percentile(99)),
					max: toMs(histogram.max),
				},
				memoryMb: {
					rss: round(memory.rss / 1024 / 1024),
					heapUsed: round(memory.heapUsed / 1024 / 1024),
				},
			};
		},
	};
}

function round(value: number) {
	return Math.round(value * 100) / 100;
}
