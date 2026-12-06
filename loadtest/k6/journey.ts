import type { RefinedResponse, ResponseType } from "k6/http";
import type { Options } from "k6/options";
import { check, sleep } from "k6";
import { SharedArray } from "k6/data";
import http from "k6/http";
import { Counter, Trend } from "k6/metrics";
import { setTimeout } from "k6/timers";

/**
 * Simulated User sessions mirroring the web app's request pattern:
 *
 * - New chat (70%): open app → create Project Workspace (10% with an image) → load it →
 *   stream the first answer while polling messages → generate the title → 1–4 follow-ups.
 * - Returning User (30%): open app → open an existing Project Workspace → 1–3 follow-ups.
 * - Occasionally retry (10%), edit-and-resend (5%), rename (5%), delete (3%).
 *
 * PROFILE: smoke | load | stress | spike | soak (default smoke). RATE: sessions per second
 * at steady state (default 1). THINK_SCALE multiplies think times (default 1; use 0.1 for
 * fast runs). API_URL / CHAT_URL: targets (default host.docker.internal:4000 / :4100).
 */

type BenchUser = { userId: string; plan: "free" | "pro"; projectIds: string[] };
type Message = { id: string; role: "USER" | "ASSISTANT"; type: string };

const API = __ENV.API_URL ?? "http://host.docker.internal:4000";
const CHAT = __ENV.CHAT_URL ?? "http://host.docker.internal:4100";
const PROFILE = __ENV.PROFILE ?? "smoke";
const RATE = Number(__ENV.RATE ?? 1);
const THINK_SCALE = Number(__ENV.THINK_SCALE ?? 1);
const POLL_MS = 1_500;

const users = new SharedArray(
	"users",
	() => JSON.parse(open("../.data/users.json")) as BenchUser[],
);
const images = new SharedArray("image", () => [
	JSON.parse(open("../.data/image.json")) as Record<string, unknown>,
]);

const streamDuration = new Trend("chat_stream_duration", true);
const streamTokens = new Trend("chat_stream_tokens");
const streamFailures = new Counter("chat_stream_failures");
const sessions = new Counter("sessions_completed");

const arrival = (stages: Array<{ target: number; duration: string }>) => ({
	executor: "ramping-arrival-rate" as const,
	startRate: 0,
	timeUnit: "1s",
	// Sessions last minutes, so allocate VUs up front (creating them mid-run drops
	// iterations) and let in-flight sessions finish instead of cutting streams off.
	preAllocatedVUs: Math.ceil(Math.max(...stages.map(stage => stage.target)) * 120),
	maxVUs: 5_000,
	gracefulStop: "3m",
	stages,
});

const scenarios: Record<string, NonNullable<Options["scenarios"]>[string]> = {
	smoke: { executor: "per-vu-iterations", vus: 2, iterations: 2, maxDuration: "5m" },
	load: arrival([
		{ target: RATE, duration: "1m" },
		{ target: RATE, duration: "5m" },
		{ target: 0, duration: "30s" },
	]),
	stress: arrival([
		{ target: RATE, duration: "1m" },
		{ target: RATE * 2, duration: "2m" },
		{ target: RATE * 4, duration: "2m" },
		{ target: RATE * 8, duration: "2m" },
		{ target: 0, duration: "30s" },
	]),
	spike: arrival([
		{ target: RATE, duration: "1m" },
		{ target: RATE * 10, duration: "10s" },
		{ target: RATE * 10, duration: "1m" },
		{ target: RATE, duration: "10s" },
		{ target: RATE, duration: "1m" },
	]),
	soak: arrival([
		{ target: RATE, duration: "2m" },
		{ target: RATE, duration: "30m" },
		{ target: 0, duration: "1m" },
	]),
};

export const options: Options = {
	scenarios: { [PROFILE]: scenarios[PROFILE] },
	thresholds: {
		"http_req_failed{kind:api}": ["rate<0.01"],
		"http_req_duration{kind:api}": ["p(95)<500"],
		checks: ["rate>0.99"],
	},
	summaryTrendStats: ["avg", "med", "p(90)", "p(95)", "p(99)", "max"],
};

const think = (minSeconds: number, maxSeconds: number) =>
	sleep((minSeconds + Math.random() * (maxSeconds - minSeconds)) * THINK_SCALE);
const chance = (probability: number) => Math.random() < probability;
const between = (min: number, max: number) => min + Math.floor(Math.random() * (max - min + 1));
const pickOne = <T>(values: readonly T[]) => values[Math.floor(Math.random() * values.length)];

function headers(user: BenchUser, json = true): Record<string, string> {
	return {
		"x-bench-user": user.userId,
		"x-bench-plan": user.plan,
		...(json ? { "content-type": "application/json" } : {}),
	};
}

function api(user: BenchUser, method: string, path: string, name: string, body?: unknown) {
	const response = http.request(
		method,
		`${API}${path}`,
		body === undefined ? null : JSON.stringify(body),
		{ headers: headers(user, body !== undefined), tags: { name, kind: "api" } },
	);
	check(response, { [`${name} succeeded`]: r => r.status >= 200 && r.status < 300 });
	return response;
}

function apiJson<T>(response: RefinedResponse<ResponseType | undefined>): T | null {
	try {
		return response.json() as T;
	} catch {
		return null;
	}
}

function openApp(user: BenchUser) {
	api(user, "GET", "/api/projects", "GET /api/projects");
	api(user, "GET", "/api/usage", "GET /api/usage");
}

function loadMessages(user: BenchUser, projectId: string): Message[] {
	const response = api(
		user,
		"GET",
		`/api/projects/${projectId}/messages`,
		"GET /api/projects/:id/messages",
	);
	return apiJson<Message[]>(response) ?? [];
}

function openProject(user: BenchUser, projectId: string): Message[] {
	api(user, "GET", `/api/projects/${projectId}`, "GET /api/projects/:id");
	return loadMessages(user, projectId);
}

/** Streams a response while polling the message list, as the web app does. */
async function streamChat(user: BenchUser, projectId: string, messages: Message[]) {
	const trigger = [...messages].reverse().find(message => message.role === "USER");
	if (!trigger) return;

	let finished = false;
	const pending = http
		.asyncRequest(
			"POST",
			`${CHAT}/api/chat`,
			JSON.stringify({ projectId, messageId: trigger.id }),
			{ headers: headers(user), timeout: "120s", tags: { name: "POST /api/chat", kind: "stream" } },
		)
		.then(response => {
			finished = true;
			return response;
		});

	while (!finished) {
		await new Promise(resolve => setTimeout(resolve, POLL_MS));
		if (!finished) {
			await http.asyncRequest("GET", `${API}/api/projects/${projectId}/messages`, null, {
				headers: headers(user, false),
				tags: { name: "GET /api/projects/:id/messages (poll)", kind: "api" },
			});
		}
	}

	const response = await pending;
	const body = typeof response.body === "string" ? response.body : "";
	const ok = check(response, {
		"chat stream completed": r => r.status === 200 && body.includes("[DONE]"),
		"chat stream has no error event": () => !body.includes("event: error"),
	});
	if (!ok) {
		streamFailures.add(1);
		console.warn(
			`chat stream failed: status=${response.status} error_code=${response.error_code} ` +
				`error=${response.error} done=${body.includes("[DONE]")}`,
		);
	}
	streamDuration.add(response.timings.duration);
	streamTokens.add((body.match(/data: \{"token"/g) ?? []).length);
}

async function afterAnswer(user: BenchUser, projectId: string) {
	loadMessages(user, projectId);
	api(user, "GET", "/api/usage", "GET /api/usage");
	api(user, "GET", "/api/projects", "GET /api/projects");
}

async function followUps(user: BenchUser, projectId: string, count: number) {
	for (let index = 0; index < count; index += 1) {
		think(8, 30);
		api(user, "POST", `/api/projects/${projectId}/messages`, "POST /api/projects/:id/messages", {
			value: "Thanks — can you go deeper on that last point with an example?",
		});
		api(user, "GET", "/api/usage", "GET /api/usage");
		await streamChat(user, projectId, loadMessages(user, projectId));
		await afterAnswer(user, projectId);
	}
}

async function occasionalActions(user: BenchUser, projectId: string) {
	if (chance(0.1)) {
		const lastAnswer = [...loadMessages(user, projectId)]
			.reverse()
			.find(message => message.role === "ASSISTANT");
		if (lastAnswer) {
			think(2, 6);
			api(
				user,
				"POST",
				`/api/projects/${projectId}/messages/${lastAnswer.id}/retry`,
				"POST /api/projects/:id/messages/:id/retry",
			);
			await streamChat(user, projectId, loadMessages(user, projectId));
			await afterAnswer(user, projectId);
		}
	}
	if (chance(0.05)) {
		const lastPrompt = [...loadMessages(user, projectId)]
			.reverse()
			.find(message => message.role === "USER");
		if (lastPrompt) {
			think(5, 15);
			api(
				user,
				"POST",
				`/api/projects/${projectId}/messages/${lastPrompt.id}/edit-and-resend`,
				"POST /api/projects/:id/messages/:id/edit-and-resend",
				{ value: "Let me rephrase: give me a shorter answer with one code sample." },
			);
			await streamChat(user, projectId, loadMessages(user, projectId));
			await afterAnswer(user, projectId);
		}
	}
	if (chance(0.05)) {
		think(2, 5);
		api(user, "PATCH", `/api/projects/${projectId}`, "PATCH /api/projects/:id", {
			name: `Renamed chat ${between(1, 1e6)}`,
		});
		api(user, "GET", "/api/projects", "GET /api/projects");
	}
	if (chance(0.03)) {
		think(2, 5);
		api(user, "DELETE", `/api/projects/${projectId}`, "DELETE /api/projects/:id");
		api(user, "GET", "/api/projects", "GET /api/projects");
	}
}

async function newChatSession(user: BenchUser) {
	openApp(user);
	think(3, 10);

	const body = {
		value: "How does a context window work, and when should a chat be summarized?",
		...(chance(0.1) ? { attachments: [images[0]] } : {}),
	};
	const created = apiJson<{ id: string }>(
		api(user, "POST", "/api/projects", "POST /api/projects", body),
	);
	if (!created) return;

	const messages = openProject(user, created.id);
	await streamChat(user, created.id, messages);
	await afterAnswer(user, created.id);
	api(
		user,
		"POST",
		`/api/projects/${created.id}/generate-title`,
		"POST /api/projects/:id/generate-title",
	);
	api(user, "GET", `/api/projects/${created.id}`, "GET /api/projects/:id");
	api(user, "GET", "/api/projects", "GET /api/projects");

	await followUps(user, created.id, between(1, 4));
	await occasionalActions(user, created.id);
}

async function returningSession(user: BenchUser) {
	openApp(user);
	think(2, 6);
	const projectId = pickOne(user.projectIds);
	openProject(user, projectId);
	await followUps(user, projectId, between(1, 3));
}

export default async function session() {
	const user = pickOne(users);
	if (chance(0.7)) await newChatSession(user);
	else await returningSession(user);
	sessions.add(1);
}
