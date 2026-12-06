/**
 * Benchmark-only API entry point; production starts from src/server.ts.
 *
 * Simulated Users authenticate with the `x-bench-user` header (and `x-bench-plan: pro`)
 * instead of the auth provider, so load tests can drive thousands of Users. The guard
 * refuses to start against a non-local database or the real OpenAI API.
 */

import { assertBenchEnvironment } from "../../../loadtest/src/guard.js";
import { createServerMetrics } from "../../../loadtest/src/server-metrics.js";
import { buildApp } from "../src/app.js";

assertBenchEnvironment();

const metrics = createServerMetrics();
const app = buildApp({
	logger: { level: process.env.LOG_LEVEL ?? "warn" },
	principalResolver: request => {
		const userId = request.headers["x-bench-user"];
		return typeof userId === "string" && userId ? { userId, sessionId: null } : null;
	},
	proPlanResolver: request => request.headers["x-bench-plan"] === "pro",
});

app.get("/__bench/metrics", { schema: { hide: true } }, async () => metrics.read());
app.post("/__bench/metrics/reset", { schema: { hide: true } }, async () => {
	metrics.reset();
	return { ok: true };
});

const port = Number(process.env.BENCH_API_PORT ?? 4000);
await app.listen({ host: process.env.BENCH_HOST ?? "0.0.0.0", port });

for (const signal of ["SIGINT", "SIGTERM"] as const) {
	process.once(signal, () => void app.close().then(() => process.exit(0)));
}
