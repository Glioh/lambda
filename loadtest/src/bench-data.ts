import { mkdirSync, readFileSync, writeFileSync } from "node:fs";

/** Generated, git-ignored inputs shared by the seed script, Node runners, and k6. */
export const DATA_DIR = new URL("../.data/", import.meta.url);
/** Committed benchmark outputs. */
export const RESULTS_DIR = new URL("../results/", import.meta.url);

export type BenchUser = {
	userId: string;
	plan: "free" | "pro";
	projectIds: string[];
};

export const apiUrl = () =>
	process.env.BENCH_API_URL ?? `http://localhost:${process.env.BENCH_API_PORT ?? 4000}`;
export const chatUrl = () =>
	process.env.BENCH_CHAT_URL ?? `http://localhost:${process.env.BENCH_CHAT_PORT ?? 4100}`;
export const mockLlmUrl = () => `http://localhost:${process.env.MOCK_LLM_PORT ?? 4200}`;

export function benchHeaders(user: Pick<BenchUser, "userId" | "plan">): Record<string, string> {
	return {
		"content-type": "application/json",
		"x-bench-user": user.userId,
		"x-bench-plan": user.plan,
	};
}

export function writeJson(directory: URL, name: string, value: unknown): URL {
	mkdirSync(directory, { recursive: true });
	const file = new URL(name, directory);
	writeFileSync(file, `${JSON.stringify(value, null, 2)}\n`);
	return file;
}

export function readUsers(): BenchUser[] {
	try {
		return JSON.parse(readFileSync(new URL("users.json", DATA_DIR), "utf8")) as BenchUser[];
	} catch {
		throw new Error("Benchmark users not found. Run `npm run seed --workspace @lambda/loadtest`.");
	}
}

export function timestamp(): string {
	return new Date().toISOString().replace(/[:.]/g, "-");
}

export function pick<T>(values: readonly T[]): T {
	return values[Math.floor(Math.random() * values.length)];
}

export function percentile(sorted: number[], p: number): number {
	if (!sorted.length) return 0;
	const index = Math.min(sorted.length - 1, Math.ceil((p / 100) * sorted.length) - 1);
	return Math.round(sorted[Math.max(0, index)] * 100) / 100;
}
