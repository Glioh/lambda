// Bounded read-only test from a disposable Fargate task. Never send credentials.

import { setTimeout as pause } from "node:timers/promises";

const origin = new URL(process.env.API_URL);
if (
	origin.protocol !== "http:" ||
	origin.port !== "4000" ||
	!/^internal-lambda-staging-trial-\d+\.us-east-2\.elb\.amazonaws\.com$/.test(origin.hostname)
)
	throw new Error("Expected private staging ALB");

const results = [];
let errors = 0;
const start = performance.now();
for (let batch = 0; batch < 48; batch++) {
	await pause(Math.max(0, start + batch * 5000 - performance.now()));
	await Promise.all(
		Array.from({ length: 50 }, async (_, i) => {
			const before = performance.now();
			const health = i % 2 === 0;
			try {
				const response = await fetch(new URL(health ? "/api/health" : "/api/projects", origin), {
					redirect: "error",
					signal: AbortSignal.timeout(4000),
				});
				await response.arrayBuffer();
				if (response.status !== (health ? 200 : 401)) errors++;
			} catch {
				errors++;
			}
			results.push(performance.now() - before);
		}),
	);
	if (batch % 6 === 0) console.log(JSON.stringify({ batch, errors, requests: results.length }));
}
results.sort((a, b) => a - b);
const percentile = fraction => results[Math.ceil(results.length * fraction) - 1];
console.log(
	JSON.stringify({
		requests: results.length,
		errors,
		p95ms: percentile(0.95),
		p99ms: percentile(0.99),
		elapsedMs: performance.now() - start,
	}),
);
if (errors) process.exitCode = 1;
