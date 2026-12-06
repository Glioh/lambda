/**
 * Per-route throughput and latency with autocannon. Each request picks a random seeded
 * User (and one of their Project Workspaces), so reads hit realistic data and writes
 * spread Credit charges across Users.
 *
 * ROUTE_CONNECTIONS (default 50), ROUTE_DURATION_S (default 20), ROUTES (comma-separated
 * names to run a subset).
 */

import type { BenchUser } from "./bench-data.js";
import type { ServerMetrics } from "./server-metrics.js";
import { PrismaClient } from "@prisma/client";
import autocannon from "autocannon";
import { apiUrl, benchHeaders, pick, readUsers, RESULTS_DIR, timestamp, writeJson, } from "./bench-data.js";
import { assertBenchEnvironment } from "./guard.js";

assertBenchEnvironment();

type RouteRequest = { method: "GET" | "POST" | "PATCH"; path: string; body?: unknown };
type Route = {
	name: string;
	authenticated: boolean;
	writes: boolean;
	build: (user: BenchUser) => RouteRequest;
};

const project = (user: BenchUser) => pick(user.projectIds);

const ROUTES: Route[] = [
	{
		name: "GET /api/health",
		authenticated: false,
		writes: false,
		build: () => ({ method: "GET", path: "/api/health" }),
	},
	{
		name: "GET /api/projects",
		authenticated: true,
		writes: false,
		build: () => ({ method: "GET", path: "/api/projects" }),
	},
	{
		name: "GET /api/projects/:id",
		authenticated: true,
		writes: false,
		build: user => ({ method: "GET", path: `/api/projects/${project(user)}` }),
	},
	{
		name: "GET /api/projects/:id/messages",
		authenticated: true,
		writes: false,
		build: user => ({ method: "GET", path: `/api/projects/${project(user)}/messages` }),
	},
	{
		name: "GET /api/usage",
		authenticated: true,
		writes: false,
		build: () => ({ method: "GET", path: "/api/usage" }),
	},
	{
		name: "PATCH /api/projects/:id",
		authenticated: true,
		writes: true,
		build: user => ({
			method: "PATCH",
			path: `/api/projects/${project(user)}`,
			body: { name: `Renamed ${Math.floor(Math.random() * 1e6)}` },
		}),
	},
	{
		name: "POST /api/projects/:id/messages",
		authenticated: true,
		writes: true,
		build: user => ({
			method: "POST",
			path: `/api/projects/${project(user)}/messages`,
			body: { value: "Can you expand on the previous answer with an example?" },
		}),
	},
	{
		name: "POST /api/projects",
		authenticated: true,
		writes: true,
		build: () => ({
			method: "POST",
			path: "/api/projects",
			body: { value: "Explain how a context window is compacted in a long chat" },
		}),
	},
];

const connections = Number(process.env.ROUTE_CONNECTIONS ?? 50);
const duration = Number(process.env.ROUTE_DURATION_S ?? 20);
const only = process.env.ROUTES?.split(",").map(name => name.trim());
const users = readUsers();
const prisma = new PrismaClient();

async function serverMetrics(action: "reset" | "read"): Promise<ServerMetrics | undefined> {
	const response = await fetch(`${apiUrl()}/__bench/metrics${action === "reset" ? "/reset" : ""}`, {
		method: action === "reset" ? "POST" : "GET",
	});
	return action === "read" ? ((await response.json()) as ServerMetrics) : undefined;
}

function run(route: Route): Promise<autocannon.Result> {
	return autocannon({
		url: apiUrl(),
		connections,
		duration,
		requests: [
			{
				setupRequest: request => {
					const user = pick(users);
					const built = route.build(user);
					const headers = route.authenticated ? benchHeaders(user) : {};
					if (built.body === undefined) delete headers["content-type"];
					return {
						...request,
						method: built.method,
						path: built.path,
						headers,
						body: built.body === undefined ? undefined : JSON.stringify(built.body),
					};
				},
			},
		],
	});
}

const results = [];
for (const route of ROUTES.filter(route => !only || only.includes(route.name))) {
	if (route.writes) await prisma.$executeRawUnsafe('DELETE FROM "Usage"');
	await serverMetrics("reset");
	const result = await run(route);
	const server = await serverMetrics("read");

	const summary = {
		route: route.name,
		connections,
		durationS: duration,
		requests: result.requests.total,
		requestsPerSec: result.requests.average,
		latencyMs: {
			mean: result.latency.mean,
			p50: result.latency.p50,
			p90: result.latency.p90,
			p99: result.latency.p99,
			max: result.latency.max,
		},
		errors: result.errors,
		timeouts: result.timeouts,
		non2xx: result.non2xx,
		statusCodes: result.statusCodeStats,
		server,
	};
	results.push(summary);
	console.log(
		`${route.name.padEnd(34)} ${String(Math.round(summary.requestsPerSec)).padStart(6)} req/s  ` +
			`p50 ${summary.latencyMs.p50}ms  p99 ${summary.latencyMs.p99}ms  ` +
			`non2xx ${summary.non2xx}  errors ${summary.errors}  ` +
			`cpu ${server?.cpuPercent}%  elu ${server?.eventLoopUtilization}`,
	);
}

await prisma.$disconnect();
const file = writeJson(new URL("raw/", RESULTS_DIR), `routes-${timestamp()}.json`, results);
console.log(`Saved ${file.pathname}`);
