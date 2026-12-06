const LOCAL_HOSTS = new Set(["localhost", "127.0.0.1", "::1", "[::1]"]);

/**
 * Refuses to run benchmark tooling unless it targets a local database and a non-OpenAI
 * model endpoint. Benchmarks truncate tables and generate heavy traffic, so pointing them
 * at shared infrastructure or the paid OpenAI API must be an explicit opt-in.
 */
export function assertBenchEnvironment(env: NodeJS.ProcessEnv = process.env): void {
	const databaseUrl = parseUrl(env.DATABASE_URL, "DATABASE_URL");
	if (!LOCAL_HOSTS.has(databaseUrl.hostname) && env.BENCH_ALLOW_REMOTE_DB !== "1") {
		throw new Error(
			`Refusing to benchmark against non-local database host "${databaseUrl.hostname}". ` +
				"Set BENCH_ALLOW_REMOTE_DB=1 to override.",
		);
	}

	const openAiUrl = parseUrl(env.OPENAI_BASE_URL, "OPENAI_BASE_URL");
	if (openAiUrl.hostname === "api.openai.com" && env.BENCH_ALLOW_REAL_OPENAI !== "1") {
		throw new Error(
			"Refusing to benchmark against the real OpenAI API. Point OPENAI_BASE_URL at the mock " +
				"LLM or set BENCH_ALLOW_REAL_OPENAI=1 to override.",
		);
	}
}

function parseUrl(value: string | undefined, name: string): URL {
	if (!value) {
		throw new Error(`${name} must be set for benchmarks.`);
	}
	try {
		return new URL(value);
	} catch {
		throw new Error(`${name} is not a valid URL.`);
	}
}
